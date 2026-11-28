package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/rcarmo/vibes/internal/agent"
)

func TestACPSubprocessAbruptExitUnblocksPrompt(t *testing.T) {
	if os.Getenv("VIBES_FAKE_ACP_ABRUPT") == "1" {
		runAbruptACPChild()
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{ID: "abrupt", Command: self, Args: []string{"-test.run=TestACPSubprocessAbruptExitUnblocksPrompt"}, Env: map[string]string{"VIBES_FAKE_ACP_ABRUPT": "1"}})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	err = p.PromptRequest(ctx, agent.PromptRequest{Text: "exit", ThreadID: 9})
	if !errors.Is(err, ErrProcessExited) {
		t.Fatalf("err=%v", err)
	}
	if p.Status().State != "stopped" {
		t.Fatalf("status=%#v", p.Status())
	}
	if got := p.CollectedDraft(); got != "partial" {
		t.Fatalf("draft=%q", got)
	}
}

func runAbruptACPChild() {
	s := bufio.NewScanner(os.Stdin)
	for s.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(s.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "abrupt"}}})
		case "session/new":
			writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "abrupt-session"}})
		case "session/prompt":
			writeFake(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "partial"}}}})
			return
		}
	}
}
