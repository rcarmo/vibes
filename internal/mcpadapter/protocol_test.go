package mcpadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rcarmo/vibes/internal/codemode"
)

func TestStdioInitializeListAndProbe(t *testing.T) {
	input := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/list\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":{\"name\":\"vibes_probe\",\"arguments\":{}}}\n"
	var output bytes.Buffer
	server := NewServer(bytes.NewBufferString(input), &output, io.Discard)
	server.Nonce = "nonce-1"
	server.SessionLabel = "thread-7"
	if err := server.ServeStdio(context.Background()); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	var init struct {
		Result map[string]any `json:"result"`
	}
	if err := decoder.Decode(&init); err != nil {
		t.Fatal(err)
	}
	if init.Result["protocolVersion"] != protocolVersion {
		t.Fatalf("init=%#v", init.Result)
	}
	var list struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := decoder.Decode(&list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Result.Tools {
		names = append(names, tool.Name)
	}
	if !contains(names, "vibes_probe") || !contains(names, "codemode") {
		t.Fatalf("tools=%v", names)
	}
	var call struct {
		Result CallResult `json:"result"`
	}
	if err := decoder.Decode(&call); err != nil {
		t.Fatal(err)
	}
	structured := call.Result.StructuredContent.(map[string]any)
	if structured["nonce"] != "nonce-1" || structured["session"] != "thread-7" {
		t.Fatalf("result=%#v", call.Result)
	}
}

func TestProtocolReadsInstalledSkill(t *testing.T) {
	root := t.TempDir()
	t.Setenv("VIBES_MCP_SKILLS_ROOT", root)
	if err := os.MkdirAll(filepath.Join(root, "demo"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "demo", "SKILL.md"), []byte("# Demo\nUse safely."), 0o600); err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"vibes.read_skill","arguments":{"name":"demo"}}}` + "\n"
	var output bytes.Buffer
	if err := NewServer(bytes.NewBufferString(input), &output, io.Discard).ServeStdio(context.Background()); err != nil {
		t.Fatal(err)
	}
	var response struct {
		Result CallResult `json:"result"`
		Error  *rpcError  `json:"error"`
	}
	if err := json.Unmarshal(output.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Error != nil || response.Result.StructuredContent.(map[string]any)["content"] != "# Demo\nUse safely." {
		t.Fatalf("response=%#v output=%s", response, output.String())
	}
}

func TestProtocolRejectsInvalidParamsAndUnknownTool(t *testing.T) {
	input := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"missing\",\"arguments\":{}}}\n"
	var output bytes.Buffer
	if err := NewServer(bytes.NewBufferString(input), &output, io.Discard).ServeStdio(context.Background()); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	for i := 0; i < 2; i++ {
		var r response
		if err := decoder.Decode(&r); err != nil {
			t.Fatal(err)
		}
		if r.Error == nil {
			t.Fatalf("response=%#v", r)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestCodeModeExecutesScopedProbe(t *testing.T) {
	var output bytes.Buffer
	server := NewServer(bytes.NewReader(nil), &output, io.Discard)
	server.Nonce = "nonce-codemode"
	server.SessionLabel = "thread-codemode"
	result, err := server.codeMode(context.Background(), map[string]any{"code": "const probe = await tools.vibes_probe({}); return {nonce: probe.nonce, session: probe.session};"})
	if err != nil {
		t.Fatal(err)
	}
	structured := result.StructuredContent.(map[string]any)
	if structured["ok"] != true || !strings.Contains(result.Content[0]["text"].(string), "nonce-codemode") {
		t.Fatalf("result=%#v", structured)
	}
}

func TestCodeModeRejectsOptionsOutsideFirstLineAndUnknownTool(t *testing.T) {
	server := NewServer(bytes.NewReader(nil), io.Discard, io.Discard)
	if _, err := server.codeMode(context.Background(), map[string]any{"code": "const x=1;\n// @options: {\"timeout_ms\":1}\nreturn x"}); err == nil {
		t.Fatal("misplaced options accepted")
	}
	result, err := server.codeMode(context.Background(), map[string]any{"code": "return await tools.not_real({});"})
	if err != nil {
		t.Fatal(err)
	}
	if result.StructuredContent.(map[string]any)["ok"] != false {
		t.Fatalf("unknown tool result=%#v", result.StructuredContent)
	}
}

func TestCodeModeBoundaries(t *testing.T) {
	server := NewServer(bytes.NewReader(nil), io.Discard, io.Discard)
	server.Nonce = "bounded"

	for _, test := range []struct {
		name string
		code string
		kind string
	}{
		{"unknown timeout option", "// @options: {\"timeout_ms\":1,\"unknown\":true}\nreturn 1", "invalid"},
		{"excess timeout", "// @options: {\"timeout_ms\":300001}\nreturn 1", "invalid"},
		{"no node or network", "return [typeof require, typeof process, typeof fetch, typeof setTimeout]", "ok"},
		{"deadline", "// @options: {\"timeout_ms\":5}\nwhile (true) {}", "timeout"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := server.codeMode(context.Background(), map[string]any{"code": test.code})
			if test.kind == "invalid" {
				if err == nil {
					t.Fatalf("invalid source accepted: %#v", result)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			structured := result.StructuredContent.(map[string]any)
			if test.kind == "timeout" {
				errValue, ok := structured["error"].(*codemode.Error)
				if !ok || errValue.Kind != codemode.ErrorTimeout {
					t.Fatalf("error=%#v", structured["error"])
				}
				return
			}
			if structured["ok"] != true || !strings.Contains(result.Content[0]["text"].(string), `return: ["undefined","undefined","undefined","undefined"]`) {
				t.Fatalf("result=%#v", result)
			}
		})
	}
}

func TestCodeModeOutputBoundAndCancellation(t *testing.T) {
	server := NewServer(bytes.NewReader(nil), io.Discard, io.Discard)
	result, err := server.codeMode(context.Background(), map[string]any{"code": "// @options: {\"max_output_tokens\":8}\nreturn '0123456789'.repeat(100)"})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0]["text"].(string)
	if !strings.HasSuffix(text, "\n[output truncated]\n") {
		t.Fatalf("truncation marker missing: %q", text)
	}
	if len(text) > 64 {
		t.Fatalf("bounded output=%d", len(text))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err = server.codeMode(ctx, map[string]any{"code": "while (true) {}"})
	if err != nil {
		t.Fatal(err)
	}
	errValue, ok := result.StructuredContent.(map[string]any)["error"].(*codemode.Error)
	if !ok || errValue.Kind != codemode.ErrorAborted {
		t.Fatalf("cancel result=%#v", result)
	}
}

func TestProtocolRejectsCodemodeArgumentShape(t *testing.T) {
	input := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"vibes_probe\",\"arguments\":{\"extra\":true}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"codemode\",\"arguments\":{\"code\":\"return 1\",\"extra\":true}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":{\"name\":\"vibes_probe\"}}\n"
	var output bytes.Buffer
	if err := NewServer(bytes.NewBufferString(input), &output, io.Discard).ServeStdio(context.Background()); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	for i := 0; i < 3; i++ {
		var r response
		if err := decoder.Decode(&r); err != nil {
			t.Fatal(err)
		}
		if r.Error == nil || r.Error.Code != -32602 {
			t.Fatalf("response %d=%#v", i, r)
		}
	}
}

func TestCodeModeToolCallLimit(t *testing.T) {
	server := NewServer(bytes.NewReader(nil), io.Discard, io.Discard)
	server.Nonce = "limit"
	code := "for (let i = 0; i < 101; i++) await tools.vibes_probe({}); return 'unreachable';"
	result, err := server.codeMode(context.Background(), map[string]any{"code": code})
	if err != nil {
		t.Fatal(err)
	}
	structured := result.StructuredContent.(map[string]any)
	if structured["ok"] != false || !strings.Contains(result.Content[0]["text"].(string), "limit of 100 exceeded") {
		t.Fatalf("result=%#v", result)
	}
}
