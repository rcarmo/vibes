package mcpadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var errInvalidToolArguments = errors.New("invalid tool arguments")

const protocolVersion = "2025-06-18"

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}
type response struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

type CallResult struct {
	Content           []map[string]any `json:"content"`
	StructuredContent any              `json:"structuredContent,omitempty"`
	IsError           bool             `json:"isError,omitempty"`
}

// HandleProtocol serves the MCP stdio protocol implemented here. It writes no
// diagnostics to stdout, so agents can use it directly from session setup.
func (s *Server) HandleProtocol(ctx context.Context) error {
	encoder := json.NewEncoder(s.Out)
	scanner := bufio.NewScanner(s.In)
	buf := make([]byte, 64<<10)
	scanner.Buffer(buf, 4<<20)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			if err := encodeResponse(encoder, response{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "Parse error"}}); err != nil {
				return err
			}
			continue
		}
		res, err := s.dispatch(ctx, req)
		if err != nil {
			return err
		}
		if res == nil {
			continue
		}
		if err := encodeResponse(encoder, *res); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (s *Server) dispatch(ctx context.Context, req request) (*response, error) {
	out := &response{JSONRPC: "2.0", ID: req.ID}
	if req.ID == nil { // Notification. No response is allowed.
		return nil, nil
	}
	switch req.Method {
	case "initialize":
		out.Result = map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "vibes", "version": AdapterVersion},
		}
	case "tools/list":
		out.Result = map[string]any{"tools": s.tools()}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" || params.Arguments == nil {
			out.Error = &rpcError{Code: -32602, Message: "name and arguments object are required"}
			break
		}
		if err := s.validateToolArguments(params.Name, params.Arguments); err != nil {
			out.Error = &rpcError{Code: -32602, Message: err.Error()}
			break
		}
		result, err := s.call(ctx, params.Name, params.Arguments)
		if err != nil {
			out.Error = &rpcError{Code: -32603, Message: err.Error()}
			break
		}
		out.Result = result
	default:
		out.Error = &rpcError{Code: -32601, Message: "Method not found"}
	}
	return out, nil
}

func (s *Server) tools() []Tool {
	tools := []Tool{}
	for _, d := range s.Registry.Discover(s.Env) {
		if !d.Enabled || !containsTool(s.callableToolNames(), d.Name) {
			continue
		}
		schema := map[string]any{"type": "object", "additionalProperties": false}
		if d.Name == "codemode" {
			schema["properties"] = map[string]any{"code": map[string]any{"type": "string", "description": "JavaScript async function body executed in the Vibes QuickJS sandbox"}}
			schema["required"] = []string{"code"}
		} else if d.Name == "web.search" {
			schema["properties"] = map[string]any{"query": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 10}}
			schema["required"] = []string{"query"}
		} else if d.Name == "vibes.read_skill" {
			schema["properties"] = map[string]any{"name": map[string]any{"type": "string"}, "path": map[string]any{"type": "string"}}
			schema["required"] = []string{"name"}
		}
		tools = append(tools, Tool{Name: d.Name, Description: d.Description,
			InputSchema: schema,
			Annotations: map[string]any{"readOnlyHint": d.ReadOnly, "destructiveHint": !d.ReadOnly}})
	}
	return tools
}

func containsTool(names []string, target string) bool {
	for _, name := range names {
		if name == target {
			return true
		}
	}
	return false
}

func (s *Server) call(ctx context.Context, name string, args map[string]any) (CallResult, error) {
	if name == "vibes.adapter_capabilities" {
		return CallResult{Content: []map[string]any{{"type": "text", "text": fmt.Sprint(s.Capabilities())}}, StructuredContent: s.Capabilities()}, nil
	}
	if name == "codemode" {
		return s.codeMode(ctx, args)
	}
	if name == "vibes_probe" {
		if s.Nonce == "" {
			return CallResult{}, fmt.Errorf("probe nonce is unavailable")
		}
		return CallResult{StructuredContent: map[string]any{"nonce": s.Nonce, "session": s.SessionLabel}, Content: []map[string]any{{"type": "text", "text": "vibes probe ready"}}}, nil
	}
	handler, ok := s.Registry.HandlerFor(name)
	if !ok {
		return CallResult{}, fmt.Errorf("tool not found: %s", name)
	}
	value, err := handler(ctx, args)
	if err != nil {
		return CallResult{}, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return CallResult{}, err
	}
	return CallResult{Content: []map[string]any{{"type": "text", "text": string(encoded)}}, StructuredContent: value}, nil
}

func encodeResponse(enc *json.Encoder, value response) error { return enc.Encode(value) }
