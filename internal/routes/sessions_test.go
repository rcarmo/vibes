package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rcarmo/vibes/internal/db"
	"github.com/rcarmo/vibes/internal/server/sse"
)

func sessionRouter(t *testing.T) (http.Handler, *db.DB) {
	database, err := db.Open(t.TempDir() + "/sessions.db")
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Route("/api/sessions", Sessions(database, sse.NewBroker(), nil))
	return r, database
}
func callSession(t *testing.T, router http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	var in bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&in).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &in)
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	router.ServeHTTP(out, req)
	return out
}

func TestSessionHTTPCompatibility(t *testing.T) {
	router, database := sessionRouter(t)
	defer database.Close()
	created := callSession(t, router, "POST", "/api/sessions", map[string]any{"title": "Session one", "agent_id": "web"})
	if created.Code != 201 {
		t.Fatalf("create=%d %s", created.Code, created.Body.String())
	}
	var payload struct {
		Session struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"session"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	id := payload.Session.ID
	cases := []struct {
		path string
		body any
		code int
	}{{"/api/sessions/" + id, map[string]any{"action": "rename", "title": "Renamed"}, 200}, {"/api/sessions/" + id, map[string]any{"action": "pin", "pinned": true}, 200}, {"/api/sessions/" + id, map[string]any{"action": "archive"}, 200}, {"/api/sessions/" + id, map[string]any{"action": "restore"}, 200}}
	for _, tc := range cases {
		out := callSession(t, router, "PATCH", tc.path, tc.body)
		if out.Code != tc.code {
			t.Fatalf("%s=%d %s", tc.path, out.Code, out.Body.String())
		}
	}
	list := callSession(t, router, "GET", "/api/sessions?include_archived=true", nil)
	if list.Code != 200 || !bytes.Contains(list.Body.Bytes(), []byte(`"runtime_isolation":false`)) || !bytes.Contains(list.Body.Bytes(), []byte(`"title":"Renamed"`)) {
		t.Fatalf("list=%d %s", list.Code, list.Body.String())
	}
	fork := callSession(t, router, "POST", "/api/sessions/"+id+"/fork", nil)
	if fork.Code != 501 {
		t.Fatalf("fork=%d %s", fork.Code, fork.Body.String())
	}
}

func TestSessionCompactionSnapshotAndReplay(t *testing.T) {
	router, database := sessionRouter(t)
	defer database.Close()
	created := callSession(t, router, "POST", "/api/sessions", map[string]any{"title": "Compact", "agent_id": "web"})
	var payload struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	path := "/api/sessions/" + payload.Session.ID + "/compaction"
	first := callSession(t, router, "GET", path, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("snapshot=%d %s", first.Code, first.Body.String())
	}
	var snapshot struct {
		Token     string `json:"token"`
		Available bool   `json:"available"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if !snapshot.Available || snapshot.Token == "" {
		t.Fatalf("snapshot=%s", first.Body.String())
	}
	started := callSession(t, router, "POST", path, map[string]any{"token": snapshot.Token})
	if started.Code != http.StatusConflict {
		t.Fatalf("no thread start=%d %s", started.Code, started.Body.String())
	}
	replay := callSession(t, router, "POST", path, map[string]any{"token": snapshot.Token})
	if replay.Code != http.StatusConflict {
		t.Fatalf("replay=%d %s", replay.Code, replay.Body.String())
	}
	if body := replay.Body.String(); !bytes.Contains([]byte(body), []byte("No compaction snapshot")) {
		t.Fatalf("replay body=%s", body)
	}
}

func TestSessionExecutionIsPagedScopedAndRedacted(t *testing.T) {
	router, database := sessionRouter(t)
	defer database.Close()
	other, err := database.CreateSession("Other", nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := database.StoreTurnEvent("default", 7, "turn-a", "codex", 3, "agent_status", map[string]any{"type": "tool_call", "title": "bash", "tool_call_id": "call-1", "raw_input": map[string]any{"command": "secret"}, "text": "private draft"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := database.StoreTurnEvent("default", 7, "turn-a", "codex", 3, "agent_status", map[string]any{"type": "tool_result", "title": "bash", "tool_call_id": "call-1", "duration_ms": 125.5, "result": "secret output"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.StoreTurnEvent(other.ID, 8, "turn-b", "pi", 1, "agent_status", map[string]any{"type": "thinking"}); err != nil {
		t.Fatal(err)
	}
	out := callSession(t, router, http.MethodGet, "/api/sessions/default/execution?limit=1", nil)
	if out.Code != http.StatusOK {
		t.Fatalf("page=%d %s", out.Code, out.Body.String())
	}
	var page struct {
		Events    []executionEvent `json:"events"`
		NextAfter int64            `json:"next_after"`
		HasMore   bool             `json:"has_more"`
	}
	if err := json.Unmarshal(out.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.NextAfter != first.Sequence || !page.HasMore {
		t.Fatalf("page=%#v", page)
	}
	if page.Events[0].At == "" || page.Events[0].Details["tool_call_id"] != "call-1" {
		t.Fatalf("event=%#v", page.Events[0])
	}
	if bytes.Contains(out.Body.Bytes(), []byte("private draft")) || bytes.Contains(out.Body.Bytes(), []byte("raw_input")) || bytes.Contains(out.Body.Bytes(), []byte("secret")) {
		t.Fatalf("unredacted=%s", out.Body.String())
	}
	out = callSession(t, router, http.MethodGet, fmt.Sprintf("/api/sessions/default/execution?after=%d&thread_id=7&turn_id=turn-a", first.Sequence), nil)
	if out.Code != http.StatusOK {
		t.Fatalf("second=%d %s", out.Code, out.Body.String())
	}
	if err := json.Unmarshal(out.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].Sequence != second.Sequence || page.HasMore {
		t.Fatalf("second page=%#v", page)
	}
	for _, path := range []string{"/api/sessions/default/execution?after=-1", "/api/sessions/default/execution?limit=0", "/api/sessions/default/execution?limit=501", "/api/sessions/default/execution?thread_id=nope", "/api/sessions/default/execution?extra=1"} {
		if got := callSession(t, router, http.MethodGet, path, nil).Code; got != http.StatusBadRequest {
			t.Fatalf("%s=%d", path, got)
		}
	}
	if got := callSession(t, router, http.MethodGet, "/api/sessions/missing/execution", nil).Code; got != http.StatusNotFound {
		t.Fatalf("missing=%d", got)
	}
}

func TestSessionHTTPRejectsUnsupportedShapes(t *testing.T) {
	router, database := sessionRouter(t)
	defer database.Close()
	for _, out := range []*httptest.ResponseRecorder{callSession(t, router, "POST", "/api/sessions", map[string]any{"title": "x", "parent_id": "bad"}), callSession(t, router, "PATCH", "/api/sessions/default", map[string]any{"action": "pin"}), callSession(t, router, "PATCH", "/api/sessions/default", map[string]any{"action": "archive", "extra": true}), callSession(t, router, "GET", "/api/sessions?bad=true", nil)} {
		if out.Code < 400 {
			t.Fatalf("response=%d %s", out.Code, out.Body.String())
		}
	}
}

func TestSessionModelRouteIsScoped(t *testing.T) {
	router, database := sessionRouter(t)
	defer database.Close()
	created, err := database.CreateSession("Model", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.RememberSessionModel(created.ID, "pi", "pi:"+created.ID, "fixture/fixture-2"); err != nil {
		t.Fatal(err)
	}
	response := callSession(t, router, http.MethodGet, "/api/sessions/"+created.ID+"/model", nil)
	if response.Code != 200 || !bytes.Contains(response.Body.Bytes(), []byte(`"model":"fixture/fixture-2"`)) {
		t.Fatalf("response=%d %s", response.Code, response.Body.String())
	}
	missing := callSession(t, router, http.MethodGet, "/api/sessions/missing/model", nil)
	if missing.Code != 404 {
		t.Fatalf("missing=%d %s", missing.Code, missing.Body.String())
	}
}
