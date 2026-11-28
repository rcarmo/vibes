package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/rcarmo/vibes/internal/agent"
	"github.com/rcarmo/vibes/internal/mcpadapter"
)

func TestACPInjectedMCPRoundTrip(t *testing.T) {
	if os.Getenv("VIBES_FAKE_MCP_SERVER") == "1" {
		server := mcpadapter.NewServer(os.Stdin, os.Stdout, os.Stderr)
		if err := server.ServeStdio(context.Background()); err != nil {
			panic(err)
		}
		return
	}
	if os.Getenv("VIBES_FAKE_ACP_MCP") == "1" {
		runACPWithMCPChild()
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{
		ID: "fake-mcp", Command: self,
		Args: []string{"-test.run=TestACPInjectedMCPRoundTrip"},
		Env:  map[string]string{"VIBES_FAKE_ACP_MCP": "1"},
		MCPServers: []MCPServer{{
			Name: "vibes", Command: self, Args: []string{"-test.run=TestACPInjectedMCPRoundTrip"},
			Env: map[string]string{"VIBES_FAKE_MCP_SERVER": "1", "VIBES_MCP_SESSION_LABEL": "acp-harness"},
		}},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	defer p.Shutdown(context.Background())
	if err := p.PromptRequest(ctx, agent.PromptRequest{Text: "exercise injected MCP", ThreadID: 31}); err != nil {
		t.Fatal(err)
	}
	draft := p.CollectedDraft()
	match := regexp.MustCompile(`ACP MCP acp-harness ([0-9a-f]{32})`).FindStringSubmatch(draft)
	if len(match) != 2 {
		t.Fatalf("MCP round trip draft=%q", draft)
	}
}

func runACPWithMCPChild() {
	s := bufio.NewScanner(os.Stdin)
	var mcpProcess *exec.Cmd
	var mcpIn io.WriteCloser
	var mcpOut *json.Decoder
	for s.Scan() {
		var req struct {
			ID     int64                      `json:"id"`
			Method string                     `json:"method"`
			Params map[string]json.RawMessage `json:"params"`
		}
		if json.Unmarshal(s.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "fake-mcp"}, "agentCapabilities": map[string]any{"mcp": map[string]any{"stdio": true}}}})
		case "session/new":
			var params struct {
				MCPServers []struct {
					Name    string   `json:"name"`
					Command string   `json:"command"`
					Args    []string `json:"args"`
					Env     []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"env"`
				} `json:"mcpServers"`
			}
			if raw := req.Params["mcpServers"]; len(raw) > 0 {
				var servers json.RawMessage = raw
				_ = json.Unmarshal([]byte(`{"mcpServers":`+string(servers)+`}`), &params)
			}
			if len(params.MCPServers) != 1 {
				writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "missing injected MCP server"}})
				continue
			}
			mcp := params.MCPServers[0]
			mcpProcess = exec.Command(mcp.Command, mcp.Args...)
			mcpProcess.Env = os.Environ()
			for _, item := range mcp.Env {
				mcpProcess.Env = append(mcpProcess.Env, item.Name+"="+item.Value)
			}
			var err error
			mcpIn, err = mcpProcess.StdinPipe()
			if err != nil {
				writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": err.Error()}})
				continue
			}
			stdout, err := mcpProcess.StdoutPipe()
			if err != nil {
				writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": err.Error()}})
				continue
			}
			mcpProcess.Stderr = io.Discard
			if err := mcpProcess.Start(); err != nil {
				writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": err.Error()}})
				continue
			}
			mcpOut = json.NewDecoder(bufio.NewReader(stdout))
			writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "mcp-session"}})
		case "session/prompt":
			text, err := exerciseInjectedMCP(mcpIn, mcpOut)
			if err == nil {
				writeFake(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}}}})
				writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
			} else {
				writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": err.Error()}})
			}
			if mcpIn != nil {
				_ = mcpIn.Close()
			}
			if mcpProcess != nil {
				_ = mcpProcess.Wait()
			}
		}
	}
}

func exerciseInjectedMCP(in io.WriteCloser, out *json.Decoder) (string, error) {
	requests := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{"name": "codemode", "arguments": map[string]any{"code": `const p = await tools.vibes_probe({}); return {nonce: p.nonce, session: p.session};`}}},
	}
	var result bytes.Buffer
	for _, request := range requests {
		encoder := json.NewEncoder(in)
		if err := encoder.Encode(request); err != nil {
			return "", err
		}
		var response map[string]any
		if err := out.Decode(&response); err != nil {
			return "", err
		}
		if _, ok := response["error"]; ok {
			raw, _ := json.Marshal(response["error"])
			return "", &mcpHarnessError{raw: raw}
		}
		result.Reset()
		_ = json.NewEncoder(&result).Encode(response)
	}
	return extractACPProbe(result.Bytes()), nil
}

type mcpHarnessError struct{ raw []byte }

func (e *mcpHarnessError) Error() string { return string(e.raw) }

func extractACPProbe(raw []byte) string {
	var response struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &response) != nil || len(response.Result.Content) != 1 {
		return ""
	}
	match := regexp.MustCompile(`(?s)"nonce":"([0-9a-f]{32})","session":"([^"]+)"`).FindStringSubmatch(response.Result.Content[0].Text)
	if len(match) != 3 {
		return ""
	}
	return "ACP MCP " + match[2] + " " + match[1]
}
