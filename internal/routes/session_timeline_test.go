package routes

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/rcarmo/vibes/internal/db"
)

func TestTimelineFiltersByPersistedSession(t *testing.T) {
	database, err := db.Open(t.TempDir() + "/timeline.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	session, err := database.CreateSession("Other", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []db.InteractionData{{Type: "user_message", Content: "default", SessionID: "default"}, {Type: "user_message", Content: "other", SessionID: session.ID}} {
		raw, _ := db.MarshalInteraction(item)
		if _, err = database.InsertInteraction(raw); err != nil {
			t.Fatal(err)
		}
	}
	router := chi.NewRouter()
	router.Route("/timeline", Timeline(database))
	request := httptest.NewRequest(http.MethodGet, "/timeline?session_id="+session.ID, nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatalf("status=%d %s", response.Code, response.Body.String())
	}
	var payload struct {
		Posts []db.Interaction `json:"posts"`
	}
	if err = json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Posts) != 1 || !bytes.Contains(payload.Posts[0].Data, []byte(`"content":"other"`)) {
		t.Fatalf("posts=%s", response.Body.String())
	}
}

func TestPostRejectsUnknownSession(t *testing.T) {
	database, err := db.Open(t.TempDir() + "/timeline.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	router := chi.NewRouter()
	router.Route("/post", Posts(database))
	request := httptest.NewRequest(http.MethodPost, "/post/", bytes.NewBufferString(`{"content":"no","session_id":"missing"}`))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 404 {
		t.Fatalf("status=%d %s", response.Code, response.Body.String())
	}
}
