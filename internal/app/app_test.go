package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rcarmo/vibes/internal/agent"
	"github.com/rcarmo/vibes/internal/config"

	"github.com/go-chi/chi/v5"
)

func TestHealthReportsFirstRunPolicy(t *testing.T) {
	for _, tc := range []struct {
		value    string
		required bool
	}{{"", true}, {"1", false}, {"true", false}, {"0", true}} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("VIBES_SKIP_FIRST_RUN", tc.value)
			r := chi.NewRouter()
			r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "first_run_required": firstRunRequired()})
			})
			request := httptest.NewRequest(http.MethodGet, "/health", nil)
			response := httptest.NewRecorder()
			r.ServeHTTP(response, request)
			var body map[string]any
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["first_run_required"] != tc.required {
				t.Fatalf("first_run_required=%v", body["first_run_required"])
			}
		})
	}
}

func TestPersistTurnEventCommitsDurableSequence(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBPath = t.TempDir() + "/events.db"
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.DB.Close()
	result, err := app.persistTurnEvent(agent.Event{Type: "draft", Data: map[string]any{"session_id": "default", "turn_id": "turn-7", "thread_id": int64(7), "backend_id": "codex", "thread_backend_generation": 3, "text": "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.ID <= 0 || result.Type != "agent_draft" {
		t.Fatalf("event=%#v", result)
	}
	rows, err := app.DB.ListTurnEventsAfter("default", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Sequence != result.ID || rows[0].TurnID != "turn-7" {
		t.Fatalf("rows=%#v", rows)
	}
}
