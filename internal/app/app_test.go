package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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
