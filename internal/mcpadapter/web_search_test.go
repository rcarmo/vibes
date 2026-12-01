package mcpadapter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWebSearchUsesHostEndpointAndBoundsResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "vibes" || r.URL.Query().Get("format") != "json" {
			t.Fatalf("query=%s", r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer host-secret" {
			t.Fatalf("auth=%q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"One","url":"https://example.test/one","content":"first"},{"title":"Bad","url":"file:///secret","content":"skip"},{"title":"Two","url":"https://example.test/two","content":"second"}]}`))
	}))
	defer server.Close()
	t.Setenv("VIBES_WEB_SEARCH_URL", server.URL+"/search")
	t.Setenv("VIBES_WEB_SEARCH_TOKEN", "host-secret")
	value, err := newWebSearchHandler()(context.Background(), map[string]any{"query": "vibes", "limit": 2})
	if err != nil {
		t.Fatal(err)
	}
	result := value.(map[string]any)
	if result["count"] != 2 {
		t.Fatalf("result=%#v", result)
	}
}

func TestWebSearchDistinguishesUpstreamFailureAndEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") == "empty" {
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer server.Close()
	t.Setenv("VIBES_WEB_SEARCH_URL", server.URL)
	if value, err := newWebSearchHandler()(context.Background(), map[string]any{"query": "empty"}); err != nil || value.(map[string]any)["count"] != 0 {
		t.Fatalf("empty=%#v err=%v", value, err)
	}
	if _, err := newWebSearchHandler()(context.Background(), map[string]any{"query": "fail"}); err == nil {
		t.Fatal("upstream failure was not reported")
	}
}
