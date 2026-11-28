package mcpadapter

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rcarmo/vibes/internal/codemode"
)

const (
	defaultCodeModeMaxOutput = 10_000
	maxCodeModeTimeout       = 5 * time.Minute
	codeModeMemoryLimit      = 64 << 20
	maxCodeModeSourceBytes   = 256 << 10
	maxCodeModeCalls         = 100
)

var optionsLine = regexp.MustCompile(`^\s*// @options:\s*(.*)$`)

type codeModeSourceOptions struct {
	MaxOutputTokens *int `json:"max_output_tokens"`
	TimeoutMS       *int `json:"timeout_ms"`
}

func parseCodeMode(code string) (string, time.Duration, int, error) {
	if strings.TrimSpace(code) == "" {
		return "", 0, 0, fmt.Errorf("code is required")
	}
	firstEnd := strings.IndexByte(code, '\n')
	first := code
	if firstEnd >= 0 {
		first = code[:firstEnd]
	}
	first = strings.TrimSuffix(first, "\r")
	options := codeModeSourceOptions{}
	script := code
	if match := optionsLine.FindStringSubmatch(first); match != nil {
		if firstEnd < 0 || strings.TrimSpace(code[firstEnd+1:]) == "" {
			return "", 0, 0, fmt.Errorf("@options must be followed by JavaScript")
		}
		decoder := json.NewDecoder(strings.NewReader(match[1]))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&options); err != nil {
			return "", 0, 0, fmt.Errorf("invalid @options: %w", err)
		}
		script = code[firstEnd:] // Retain the newline so script line numbers stay aligned.
	} else if strings.Contains(code, "// @options:") {
		return "", 0, 0, fmt.Errorf("@options must be the first line")
	}
	maxOutputTokens := defaultCodeModeMaxOutput
	if options.MaxOutputTokens != nil {
		maxOutputTokens = *options.MaxOutputTokens
		if maxOutputTokens < 0 || maxOutputTokens > 1_000_000 {
			return "", 0, 0, fmt.Errorf("max_output_tokens is outside the allowed range")
		}
	}
	timeout := maxCodeModeTimeout
	if options.TimeoutMS != nil {
		if *options.TimeoutMS <= 0 {
			return "", 0, 0, fmt.Errorf("timeout_ms must be positive")
		}
		timeout = time.Duration(*options.TimeoutMS) * time.Millisecond
		if timeout > maxCodeModeTimeout {
			return "", 0, 0, fmt.Errorf("timeout_ms must be no greater than %d", maxCodeModeTimeout.Milliseconds())
		}
	}
	return script, timeout, maxOutputTokens, nil
}

func (s *Server) codeMode(ctx context.Context, args map[string]any) (CallResult, error) {
	code, ok := args["code"].(string)
	if !ok || strings.TrimSpace(code) == "" {
		return CallResult{}, fmt.Errorf("code is required")
	}
	if len(args) != 1 {
		return CallResult{}, fmt.Errorf("codemode accepts only code")
	}
	if len(code) > maxCodeModeSourceBytes {
		return CallResult{}, fmt.Errorf("code exceeds %d bytes", maxCodeModeSourceBytes)
	}
	script, timeout, maxOutputTokens, err := parseCodeMode(code)
	if err != nil {
		return CallResult{}, err
	}
	engine, err := codemode.Default()
	if err != nil {
		return CallResult{}, fmt.Errorf("code mode engine: %w", err)
	}

	tools := make([]codemode.Tool, 0, 2)
	var callCount atomic.Int32
	for _, name := range s.callableToolNames() {
		if name == "codemode" {
			continue
		}
		descriptor, found := s.descriptor(name)
		if !found {
			continue
		}
		tools = append(tools, codemode.Tool{
			Name:        descriptor.Name,
			Description: descriptor.Description,
			Execute: func(callCtx context.Context, raw json.RawMessage) (json.RawMessage, error) {
				if callCount.Add(1) > maxCodeModeCalls {
					return nil, fmt.Errorf("codemode tool call limit of %d exceeded", maxCodeModeCalls)
				}
				arguments := map[string]any{}
				if len(raw) > 0 && string(raw) != "null" {
					if err := json.Unmarshal(raw, &arguments); err != nil {
						return nil, err
					}
				}
				if err := s.validateToolArguments(descriptor.Name, arguments); err != nil {
					return nil, err
				}
				value, err := s.call(callCtx, descriptor.Name, arguments)
				if err != nil {
					return nil, err
				}
				if value.StructuredContent != nil {
					return json.Marshal(value.StructuredContent)
				}
				return json.Marshal(value.Content)
			},
		})
	}

	result := engine.Execute(ctx, script, codemode.Options{
		Tools: tools, Timeout: timeout, MemoryLimitBytes: codeModeMemoryLimit,
	})
	text := formatCodeModeResult(result, maxOutputTokens)
	return CallResult{
		Content: []map[string]any{{"type": "text", "text": text}},
		IsError: !result.OK,
		StructuredContent: map[string]any{
			"ok": result.OK, "calls": result.Calls, "error": result.Error,
		},
	}, nil
}

func formatCodeModeResult(result codemode.Result, maxTokens int) string {
	limit := maxTokens * 4
	var b strings.Builder
	writeString := func(value string) {
		remaining := limit - b.Len()
		if remaining <= 0 {
			return
		}
		if len(value) > remaining {
			value = value[:remaining]
		}
		b.WriteString(value)
	}
	writef := func(format string, args ...any) { writeString(fmt.Sprintf(format, args...)) }
	if result.OK {
		writeString("Script completed\n")
	} else {
		writeString("Script failed\n")
	}
	for i, item := range result.Output {
		if item.Type == "text" {
			writef("text %d: ", i+1)
			writeString(item.Text)
			writeString("\n")
		} else {
			writef("image %d: %s data chars=%d\n", i+1, item.MimeType, len(item.Data))
		}
	}
	if result.Value != nil {
		writeString("return: ")
		writeString(string(result.Value))
		writeString("\n")
	}
	if result.Error != nil {
		writef("Script error: %s: ", result.Error.Kind)
		writeString(result.Error.Message)
		writeString("\n")
	}
	for _, call := range result.Calls {
		writef("call: %s %s %dms\n", call.Name, call.Status, call.DurationMS)
	}
	if b.Len() >= limit {
		return strings.TrimSpace(b.String()) + "\n[output truncated]\n"
	}
	return b.String()
}
