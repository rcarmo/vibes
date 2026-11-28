package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/rcarmo/vibes/internal/agent"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestACPSubprocessLifecycleAndRecovery(t *testing.T) {
	if os.Getenv("VIBES_FAKE_ACP_CHILD") == "1" {
		runFakeACPChild()
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{ID: "fake", Command: self, Args: []string{"-test.run=TestACPSubprocessLifecycleAndRecovery"}, Env: map[string]string{"VIBES_FAKE_ACP_CHILD": "1"}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if p.currentSessionID() != "fake-session-1" {
		t.Fatalf("session=%q", p.currentSessionID())
	}
	if err := p.PromptRequest(ctx, agentPrompt("hello", 11)); err != nil {
		t.Fatal(err)
	}
	if got := p.CollectedDraft(); got != "hello acknowledged" {
		t.Fatalf("draft=%q", got)
	}
	time.Sleep(30 * time.Millisecond)
	if got := p.CollectedDraft(); got != "hello acknowledged" {
		t.Fatalf("late update changed completed draft: %q", got)
	}
	select {
	case event := <-p.Events():
		if event.Type == "draft" {
			data, _ := event.Data.(map[string]string)
			if data["text"] == " late" {
				t.Fatal("late draft event was forwarded")
			}
		}
	default:
	}
	if p.Status().State != "idle" {
		t.Fatalf("status=%#v", p.Status())
	}
	if err := p.Cancel(); err != nil {
		t.Fatal(err)
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func agentPrompt(text string, threadID int64) agent.PromptRequest {
	return agent.PromptRequest{Text: text, ThreadID: threadID}
}

func runFakeACPChild() {
	s := bufio.NewScanner(os.Stdin)
	var next int64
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
			writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "fake", "version": "1"}, "agentCapabilities": map[string]any{"promptCapabilities": map[string]any{"embeddedContext": true}}}})
		case "session/new":
			writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "fake-session-1"}})
		case "session/prompt":
			next++
			writeFake(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "hello acknowledged"}}}})
			writeFake(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"stopReason": "end_turn"}})
			go func() {
				time.Sleep(15 * time.Millisecond)
				writeFake(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": " late"}}}})
			}()
		case "session/cancel":
			return
		}
	}
	fmt.Fprint(os.Stderr, strconv.FormatInt(next, 10))
}

var fakeWriteMu sync.Mutex

func writeFake(value any) {
	fakeWriteMu.Lock()
	defer fakeWriteMu.Unlock()
	enc := json.NewEncoder(os.Stdout)
	_ = enc.Encode(value)
}
