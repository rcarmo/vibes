package routes

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rcarmo/vibes/internal/agent"
	"github.com/rcarmo/vibes/internal/server/sse"
)

func TestCancelAgentTurnCallsProviderCancel(t *testing.T) {
	registry := agent.NewRegistry()
	stub := &providerRouteStub{id: "pi", status: agent.ProviderStatus{State: "busy", Model: "pi-model"}, events: make(chan agent.Event)}
	registry.RegisterWithDescriptor("pi", stub, agent.ProviderDescriptor{ID: "pi", Label: "Pi", Available: true})

	r := chi.NewRouter()
	r.Post("/agent/{id}/cancel", cancelAgentTurn(registry, nil, nil, sse.NewBroker()))

	req := httptest.NewRequest(http.MethodPost, "/agent/pi/cancel", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req.WithContext(context.Background()))

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if !stub.canceled {
		t.Fatal("provider Cancel was not called")
	}
}

func TestCancelAgentTurnUsesThreadManagedProvider(t *testing.T) {
	manager := agent.NewThreadManager()
	stub := &providerRouteStub{id: "codex", status: agent.ProviderStatus{State: "busy"}, events: make(chan agent.Event)}
	manager.Register("codex", func(context.Context) (agent.Provider, error) { return stub, nil })
	reservation, isolated, err := manager.Reserve(44, "codex", 1)
	if err != nil || !isolated {
		t.Fatal(err)
	}
	lease, _, err := manager.AcquireReserved(context.Background(), reservation)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	registry := agent.NewRegistry()
	registry.RegisterWithDescriptor("codex", stub, agent.ProviderDescriptor{ID: "codex", Available: true, Transport: "acp"})
	router := chi.NewRouter()
	router.Post("/agent/{id}/cancel", cancelAgentTurn(registry, manager, nil, sse.NewBroker()))
	body := bytes.NewBufferString(`{"thread_id":44}`)
	req := httptest.NewRequest(http.MethodPost, "/agent/codex/cancel", body)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !stub.canceled {
		t.Fatalf("status=%d body=%s canceled=%v", rr.Code, rr.Body.String(), stub.canceled)
	}
}
