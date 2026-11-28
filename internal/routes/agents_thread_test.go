package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rcarmo/vibes/internal/agent"
	"github.com/rcarmo/vibes/internal/db"
	"github.com/rcarmo/vibes/internal/server/sse"
)

type blockingProvider struct {
	mu       sync.Mutex
	id       string
	started  chan struct{}
	release  chan struct{}
	canceled chan struct{}
	status   agent.ProviderStatus
	events   chan agent.Event
}

func (p *blockingProvider) ID() string { return p.id }
func (p *blockingProvider) Initialize(context.Context) error {
	p.mu.Lock()
	p.status.State = "idle"
	p.mu.Unlock()
	return nil
}
func (p *blockingProvider) Prompt(ctx context.Context, _ string, _ int64) error {
	close(p.started)
	p.mu.Lock()
	p.status.State = "busy"
	p.mu.Unlock()
	select {
	case <-p.release:
		return nil
	case <-ctx.Done():
		close(p.canceled)
		return ctx.Err()
	}
}
func (p *blockingProvider) Cancel() error {
	select {
	case <-p.canceled:
	default:
		close(p.canceled)
	}
	return nil
}
func (p *blockingProvider) Events() <-chan agent.Event { return p.events }
func (p *blockingProvider) Status() agent.ProviderStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}
func (p *blockingProvider) Shutdown(context.Context) error { return nil }

func isolatedRegistry(t *testing.T, database *db.DB) (*agent.Registry, *agent.ThreadManager, *blockingProvider) {
	t.Helper()
	registry := agent.NewRegistry()
	blocked := &blockingProvider{id: "codex", started: make(chan struct{}), release: make(chan struct{}), canceled: make(chan struct{}), events: make(chan agent.Event)}
	registry.RegisterWithDescriptor("codex", blocked, agent.ProviderDescriptor{ID: "codex", Label: "Codex", Family: "codex", Transport: "acp", Available: true})
	manager := agent.NewThreadManager()
	manager.Register("codex", func(context.Context) (agent.Provider, error) { return blocked, nil })
	return registry, manager, blocked
}

func sendJSON(t *testing.T, router http.Handler, payload map[string]any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/agent/codex/message", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	var out map[string]any
	if rr.Body.Len() > 0 {
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rr, out
}

func TestThreadScopedAdmissionRejectsDifferentTurnWhileRunning(t *testing.T) {
	database, err := db.Open(t.TempDir() + "/vibes.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	registry, manager, blocked := isolatedRegistry(t, database)
	defer manager.Shutdown(context.Background())
	router := chi.NewRouter()
	router.Post("/agent/{id}/message", sendAgentMessage(registry, manager, database, sse.NewBroker()))
	_, first := sendJSON(t, router, map[string]any{"content": "one", "thread_id": 7, "backend_id": "codex", "client_request_id": "req-1"})
	if first["turn_id"] == nil {
		t.Fatalf("missing turn id: %v", first)
	}
	if first["thread_id"] != float64(7) {
		t.Fatalf("thread=%v", first["thread_id"])
	}
	<-blocked.started
	if _, _, _, ok := manager.Get(7); !ok {
		t.Fatal("isolated provider missing after acquisition")
	}
	// Reusing the exact request is idempotent even while busy.
	rr, recovered := sendJSON(t, router, map[string]any{"content": "one", "thread_id": 7, "backend_id": "codex", "client_request_id": "req-1"})
	if rr.Code != http.StatusAccepted || recovered["turn_id"] != first["turn_id"] {
		t.Fatalf("recover=%d %v first=%v", rr.Code, recovered, first)
	}
	// A different operation cannot enter the same thread.
	rr, _ = sendJSON(t, router, map[string]any{"content": "two", "thread_id": 7, "backend_id": "codex", "client_request_id": "req-2"})
	if rr.Code != http.StatusConflict {
		t.Fatalf("busy=%d %s", rr.Code, rr.Body.String())
	}
	close(blocked.release)
}
