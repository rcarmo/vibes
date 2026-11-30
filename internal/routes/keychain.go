package routes

import (
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/rcarmo/vibes/internal/db"
)

func Keychain(database *db.DB) func(chi.Router) {
	return func(r chi.Router) {
		r.Get("/", func(w http.ResponseWriter, r *http.Request) {
			items, err := database.ListKeychainEntries()
			if err != nil {
				jsonError(w, err.Error(), 500)
				return
			}
			jsonResp(w, map[string]any{"entries": items})
		})
		r.Post("/", func(w http.ResponseWriter, r *http.Request) {
			var req db.KeychainEntry
			if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Name) == "" || req.Secret == "" {
				jsonError(w, "name and secret required", 400)
				return
			}
			if req.Type == "" {
				req.Type = "secret"
			}
			if req.Type != "token" && req.Type != "password" && req.Type != "basic" && req.Type != "secret" {
				jsonError(w, "invalid type", 400)
				return
			}
			if err := database.PutKeychainEntry(req); err != nil {
				jsonError(w, err.Error(), 500)
				return
			}
			w.WriteHeader(http.StatusCreated)
			jsonResp(w, map[string]any{"status": "created", "name": req.Name})
		})
		r.Post("/reveal", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Password string `json:"password"`
			}
			_ = decodeJSON(r, &req)
			expected := os.Getenv("VIBES_KEYCHAIN_MASTER_PASSWORD")
			if expected == "" || req.Password != expected {
				jsonError(w, "invalid master password", 403)
				return
			}
			name, _ := url.PathUnescape(r.URL.Query().Get("name"))
			item, err := database.RevealKeychainEntry(name)
			if err != nil {
				jsonError(w, "entry not found", 404)
				return
			}
			jsonResp(w, item)
		})
		r.Delete("/{name}", func(w http.ResponseWriter, r *http.Request) {
			name, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/api/keychain/"))
			if err := database.DeleteKeychainEntry(name); err != nil {
				jsonError(w, err.Error(), 500)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
}
