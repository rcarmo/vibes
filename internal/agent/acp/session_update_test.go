package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/rcarmo/vibes/internal/agent"
)

func TestApplySessionUpdateMetadata(t *testing.T) {
	p := New(Config{})
	p.setStatusProviderState("idle", "model", 0)
	p.applySessionUpdateMetadata(map[string]interface{}{
		"currentMode": "plan",
		"usage": map[string]interface{}{
			"used":  250.0,
			"total": 1000.0,
		},
		"availableCommands": []interface{}{map[string]interface{}{"id": "explain"}},
	})
	metadata := p.SessionMetadata()
	if metadata.CurrentMode != "plan" || len(metadata.Commands) != 1 || metadata.Commands[0]["id"] != "explain" {
		t.Fatalf("metadata not applied: %#v", metadata)
	}
	if got := p.Status().ContextPct; got != 0.25 {
		t.Fatalf("context pct = %v", got)
	}
}

func TestRouteSessionUpdateEmitsSessionUpdateAndTypedStatus(t *testing.T) {
	p := New(Config{})
	payload := map[string]interface{}{
		"update": map[string]interface{}{
			"sessionUpdate": "tool_call_update",
			"title":         "Read file",
			"status":        "Running",
			"toolCallId":    "call-7",
			"percent":       50.0,
		},
	}
	raw, _ := json.Marshal(payload)
	p.routeSessionUpdate(raw)

	first := <-p.Events()
	if first.Type != "session_update" {
		t.Fatalf("first event = %#v", first)
	}
	data, ok := first.Data.(map[string]interface{})
	if !ok || data["kind"] != "tool_call_update" || data["context_pct"] != 0.5 {
		t.Fatalf("session update data = %#v", first.Data)
	}
	second := <-p.Events()
	if second.Type != "status" {
		t.Fatalf("second event = %#v", second)
	}
	status, ok := second.Data.(map[string]interface{})
	if !ok || status["type"] != "tool_status" || status["title"] != "Read file" || status["status"] != "Running" || status["tool_call_id"] != "call-7" {
		t.Fatalf("status event data = %#v", second.Data)
	}
}

func (p *Provider) setStatusProviderState(state, model string, contextPct float64) {
	p.setStatus(agentStatus(state, model, contextPct))
}

func agentStatus(state, model string, contextPct float64) agent.ProviderStatus {
	return agent.ProviderStatus{State: state, Model: model, ContextPct: contextPct}
}

func TestPendingRequestCancelledWithoutProcessExitWait(t *testing.T) {
	p := New(Config{})
	ch := make(chan json.RawMessage, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.waitForRequest(ctx, 1, ch)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

func TestClientRequestHandlerDoesNotHoldReceiveLoop(t *testing.T) {
	p := New(Config{})
	started := make(chan struct{})
	done := make(chan struct{})
	old := p.permissionHandler
	p.permissionHandler = func(params PermissionRequest) (string, error) {
		close(started)
		<-done
		if len(params.Options) > 0 {
			return params.Options[0].ID, nil
		}
		return "", nil
	}
	defer func() { p.permissionHandler = old; close(done) }()
	go p.handleClientRequest(json.RawMessage(`1`), map[string]json.RawMessage{"method": json.RawMessage(`"session/request_permission"`), "params": json.RawMessage(`{"options":[{"id":"ok","name":"OK","kind":"allow_once"}]}`)})
	<-started
}

func TestClientRequestHandlerDoesNotBlockReaderDispatch(t *testing.T) {
	p := New(Config{})
	p.writer = &testBuffer{}
	p.done = make(chan struct{})
	finished := make(chan struct{})
	started := make(chan struct{})
	p.permissionHandler = func(PermissionRequest) (string, error) { close(started); <-finished; return "ok", nil }
	go p.handleClientRequest(json.RawMessage(`1`), map[string]json.RawMessage{"method": json.RawMessage(`"session/request_permission"`), "params": json.RawMessage(`{"options":[{"id":"ok","name":"OK","kind":"allow_once"}]}`)})
	<-started
	go p.handleClientRequest(json.RawMessage(`2`), map[string]json.RawMessage{"method": json.RawMessage(`"missing"`)})
	close(finished)
}

type testBuffer struct{ bytes.Buffer }

func TestPromptTurnRejectsOverlapAndCancellationFencesUpdates(t *testing.T) {
	p := New(Config{ID: "fake"})
	p.writer = &testBuffer{}
	entered, release := make(chan struct{}), make(chan struct{})
	p.pending.Store(int64(1), make(chan json.RawMessage, 1))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		turnCtx, turn, err := p.beginPromptTurn(ctx)
		if err != nil {
			return
		}
		close(entered)
		<-turnCtx.Done()
		p.endPromptTurn(turn.id)
		close(release)
	}()
	<-entered
	if _, _, err := p.beginPromptTurn(context.Background()); !errors.Is(err, agent.ErrThreadBusy) {
		t.Fatalf("overlap=%v", err)
	}
	p.Cancel()
	<-release
	payload, _ := json.Marshal(map[string]any{"update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "late"}}})
	p.routeSessionUpdate(payload)
	if got := p.CollectedDraft(); got != "" {
		t.Fatalf("late draft=%q", got)
	}
}

func TestPermissionReplyIsRejectedAfterTurnCompletion(t *testing.T) {
	p := New(Config{})
	var out bytes.Buffer
	p.writer = &out
	p.completedTurn = true
	p.handleClientRequest(json.RawMessage(`77`), map[string]json.RawMessage{"method": json.RawMessage(`"session/request_permission"`), "params": json.RawMessage(`{"options":[{"id":"ok","name":"OK","kind":"allow_once"}]}`)})
	var response struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Error == nil || response.Error.Code != -32001 {
		t.Fatalf("response=%s", out.String())
	}
}
