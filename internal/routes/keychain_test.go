package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rcarmo/vibes/internal/db"
)

func TestKeychainRouteLifecycle(t *testing.T) {
	database, err := db.Open(t.TempDir() + "/keychain.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	router := chi.NewRouter()
	router.Route("/api/keychain", Keychain(database))
	t.Setenv("VIBES_KEYCHAIN_MASTER_PASSWORD", "fixtures-vibes")
	post := callSession(t, router, http.MethodPost, "/api/keychain", db.KeychainEntry{Name: "fixtures/test.v1", Type: "basic", Username: "user", Secret: "secret"})
	if post.Code != http.StatusCreated {
		t.Fatalf("post=%d %s", post.Code, post.Body.String())
	}
	reveal := callSession(t, router, http.MethodPost, "/api/keychain/reveal?name=fixtures%2Ftest.v1", map[string]any{"password": "fixtures-vibes"})
	if reveal.Code != http.StatusOK || reveal.Body.Len() == 0 {
		t.Fatalf("reveal=%d %s", reveal.Code, reveal.Body.String())
	}
	bad := callSession(t, router, http.MethodPost, "/api/keychain/reveal?name=fixtures%2Ftest.v1", map[string]any{"password": "wrong"})
	if bad.Code != http.StatusForbidden {
		t.Fatalf("bad=%d", bad.Code)
	}
	deleteReq := httptest.NewRequest(http.MethodDelete, "/api/keychain/fixtures%2Ftest.v1", nil)
	deleteResp := httptest.NewRecorder()
	router.ServeHTTP(deleteResp, deleteReq)
	if deleteResp.Code != http.StatusNoContent {
		t.Fatalf("delete=%d %s", deleteResp.Code, deleteResp.Body.String())
	}
}
