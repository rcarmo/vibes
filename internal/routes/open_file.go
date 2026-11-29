package routes

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rcarmo/vibes/internal/server/sse"
)

type openFileRequest struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

var fileViewMu sync.Mutex
var fileViewSessionID = "default"

func SetOpenFileSession(sessionID string) { setFileViewSession(sessionID) }

func setFileViewSession(sessionID string) {
	fileViewMu.Lock()
	fileViewSessionID = sessionID
	fileViewMu.Unlock()
}
func currentFileViewSession() string {
	fileViewMu.Lock()
	defer fileViewMu.Unlock()
	return fileViewSessionID
}

func OpenFileHandler(broker *sse.Broker) http.HandlerFunc { return openFileHandler(broker) }

func openFileHandler(broker *sse.Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request openFileRequest
		if err := decodeJSON(r, &request); err != nil {
			jsonError(w, "invalid request", 400)
			return
		}
		request.Path = strings.TrimSpace(filepath.Clean(strings.ReplaceAll(request.Path, "\\", "/")))
		if request.Path == "" || request.Path == "." || strings.HasPrefix(request.Path, "../") || filepath.IsAbs(request.Path) {
			jsonError(w, "invalid workspace path", 400)
			return
		}
		sessionID := currentFileViewSession()
		requestID := "open-file-" + time.Now().UTC().Format("20060102T150405.000000000")
		payload := map[string]any{"kind": "custom", "request_id": requestID, "session_id": sessionID, "chat_jid": "gi:" + sessionID, "options": map[string]any{"action": "open_workspace_file", "path": request.Path, "target": "tab", "timeout": 15000}}
		broker.Broadcast(sse.Event{Type: "extension_ui_request", Data: payload})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "opened", "opened": true, "request_id": requestID, "session_id": sessionID})
	}
}
