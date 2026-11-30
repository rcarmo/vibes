package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rcarmo/vibes/internal/agent"
	"github.com/rcarmo/vibes/internal/db"
	"github.com/rcarmo/vibes/internal/server/sse"
)

func Sessions(database *db.DB, broker *sse.Broker, registry *agent.Registry, threadAgents ...*agent.ThreadManager) func(chi.Router) {
	var threads *agent.ThreadManager
	if len(threadAgents) != 0 {
		threads = threadAgents[0]
	}
	return func(r chi.Router) {
		r.Get("/", listClassicSessions(database))
		r.Post("/", mutateClassicSession(database, broker, registry))
		r.Get("/{id}", getClassicSession(database))
		r.Get("/{id}/model", getSessionModel(database))
		r.Get("/{id}/execution", getSessionExecution(database))
		r.Get("/{id}/compaction", getSessionCompaction(database))
		r.Post("/{id}/compaction", startSessionCompaction(database, broker, threads))
		r.Patch("/{id}", mutateClassicSession(database, broker, registry))
		r.Post("/{id}/fork", func(w http.ResponseWriter, r *http.Request) {
			if _, err := database.GetSession(chi.URLParam(r, "id")); err != nil {
				sessionError(w, err)
				return
			}
			jsonError(w, "Transcript and backend-state forking are not supported", http.StatusNotImplemented)
		})
	}
}

type compactor interface {
	Compact(context.Context) error
}

func getSessionCompaction(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := chi.URLParam(r, "id")
		if _, err := database.GetSession(sessionID); err != nil {
			sessionError(w, err)
			return
		}
		token := fmt.Sprintf("compact-%d", time.Now().UnixNano())
		if err := database.SaveCompactionToken(sessionID, token); err != nil {
			jsonError(w, err.Error(), 500)
			return
		}
		jsonResp(w, map[string]any{"available": true, "token": token, "context_window": int64(128000)})
	}
}

func startSessionCompaction(database *db.DB, broker *sse.Broker, threads *agent.ThreadManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := chi.URLParam(r, "id")
		var req struct {
			Token string `json:"token"`
		}
		if err := decodeJSON(r, &req); err != nil || req.Token == "" {
			jsonError(w, "token required", http.StatusBadRequest)
			return
		}
		ok, err := database.ConsumeCompactionToken(sessionID, req.Token)
		if err != nil || !ok {
			jsonError(w, "No compaction snapshot", http.StatusConflict)
			return
		}
		threadID, err := database.LatestThreadForSession(sessionID)
		if err != nil || threads == nil {
			_ = database.FinishCompaction(sessionID, req.Token, "failed", "No compactable thread")
			jsonError(w, "No compactable thread", http.StatusConflict)
			return
		}
		turnID := "compaction-" + req.Token
		broker.Broadcast(sse.Event{Type: "agent_status", Data: map[string]any{"type": "thinking", "title": "Compacting context", "turn_id": turnID, "thread_id": threadID, "session_id": sessionID}})
		go func() {
			err := threads.Compact(threadID, agent.TurnScope{SessionID: sessionID, TurnID: turnID, ThreadID: threadID, BackendID: "default"}, func(provider agent.Provider) error {
				c, ok := provider.(compactor)
				if !ok {
					return errors.New("Backend does not support compaction")
				}
				return c.Compact(context.Background())
			})
			state, detail := "completed", "Compaction complete"
			if err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "cancel") {
					state, detail = "uncertain", "Compaction cancelled"
				} else {
					state, detail = "failed", "Compaction failed: "+err.Error()
				}
			}
			_ = database.FinishCompaction(sessionID, req.Token, state, detail)
			broker.Broadcast(sse.Event{Type: "agent_status", Data: map[string]any{"type": "done", "turn_id": turnID, "thread_id": threadID, "session_id": sessionID}})
			data, _ := db.MarshalInteraction(db.InteractionData{Type: "agent_response", SessionID: sessionID, TurnID: turnID, ThreadID: &threadID, Content: detail})
			if id, err := database.InsertInteraction(data); err == nil {
				if post, err := database.GetInteraction(id); err == nil {
					broker.Broadcast(sse.Event{Type: "agent_response", Data: post})
				}
			}
		}()
		jsonResp(w, map[string]any{"token": req.Token, "turn_id": turnID, "status": "running"})
	}
}

func listClassicSessions(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for key := range r.URL.Query() {
			if key != "include_archived" {
				jsonError(w, "Unknown session query fields", 400)
				return
			}
		}
		if r.URL.Query().Has("include_archived") && r.URL.Query().Get("include_archived") != "true" && r.URL.Query().Get("include_archived") != "false" {
			jsonError(w, "Invalid include_archived", 400)
			return
		}
		include := r.URL.Query().Get("include_archived")
		if include == "" {
			include = "true"
		}
		rows, err := database.ListSessions(include == "true")
		if err != nil {
			jsonError(w, err.Error(), 500)
			return
		}
		sessions := make([]map[string]any, 0, len(rows))
		for _, row := range rows {
			sessions = append(sessions, classicSession(row))
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResp(w, map[string]any{"sessions": sessions, "runtime_isolation": false})
	}
}

type executionEvent struct {
	Sequence          int64          `json:"sequence"`
	ThreadID          int64          `json:"thread_id"`
	TurnID            string         `json:"turn_id"`
	BackendID         string         `json:"backend_id"`
	BackendGeneration int            `json:"backend_generation"`
	Type              string         `json:"type"`
	At                string         `json:"at"`
	Details           map[string]any `json:"details,omitempty"`
}

func getSessionExecution(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := chi.URLParam(r, "id")
		if _, err := database.GetSession(sessionID); err != nil {
			sessionError(w, err)
			return
		}
		allowed := map[string]bool{"after": true, "limit": true, "thread_id": true, "turn_id": true}
		for key := range r.URL.Query() {
			if !allowed[key] {
				jsonError(w, "Unknown execution query fields", http.StatusBadRequest)
				return
			}
		}
		after, err := parseNonNegativeInt64(r.URL.Query().Get("after"), "after")
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		limit, err := parseOptionalLimit(r.URL.Query().Get("limit"), 100)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		threadID, err := parseNonNegativeInt64(r.URL.Query().Get("thread_id"), "thread_id")
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		turnID := strings.TrimSpace(r.URL.Query().Get("turn_id"))
		events, err := database.ListTurnEvents(sessionID, after, threadID, turnID, limit+1)
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		hasMore := len(events) > limit
		if hasMore {
			events = events[:limit]
		}
		out := make([]executionEvent, 0, len(events))
		for _, event := range events {
			out = append(out, projectExecutionEvent(event))
		}
		next := after
		if len(events) > 0 {
			next = events[len(events)-1].Sequence
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResp(w, map[string]any{"events": out, "next_after": next, "has_more": hasMore})
	}
}

func parseNonNegativeInt64(raw, name string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return value, nil
}

func parseOptionalLimit(raw string, fallback int) (int, error) {
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > 200 {
		return 0, errors.New("invalid limit")
	}
	return value, nil
}

func projectExecutionEvent(event db.TurnEvent) executionEvent {
	out := executionEvent{Sequence: event.Sequence, ThreadID: event.ThreadID, TurnID: event.TurnID, BackendID: event.BackendID, BackendGeneration: event.BackendGeneration, Type: event.Type, At: event.CreatedAt}
	var raw map[string]any
	if err := json.Unmarshal(event.Data, &raw); err != nil {
		return out
	}
	out.Details = make(map[string]any)
	copyText := func(key string) {
		if value, ok := raw[key].(string); ok && value != "" {
			out.Details[key] = value
		}
	}
	copyNumber := func(key string) {
		if value, ok := raw[key].(float64); ok {
			out.Details[key] = value
		}
	}
	for _, key := range []string{"type", "title", "status", "tool_call_id", "request_id", "id", "kind", "mode"} {
		copyText(key)
	}
	for _, key := range []string{"is_error"} {
		if value, ok := raw[key].(bool); ok {
			out.Details[key] = value
		}
	}
	for _, key := range []string{"duration_ms", "started_at", "finished_at"} {
		copyNumber(key)
	}
	if len(out.Details) == 0 {
		out.Details = nil
	}
	return out
}

func getSessionModel(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID := chi.URLParam(r, "id")
		if _, err := database.GetSession(sessionID); err != nil {
			sessionError(w, err)
			return
		}
		model, err := database.SessionModel(sessionID, "pi")
		if err != nil {
			jsonError(w, err.Error(), 500)
			return
		}
		jsonResp(w, map[string]any{"session_id": sessionID, "model": model})
	}
}

func getClassicSession(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Query()) != 0 {
			jsonError(w, "Unsupported session query", 400)
			return
		}
		session, err := database.GetSession(chi.URLParam(r, "id"))
		if err != nil {
			sessionError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResp(w, map[string]any{"session": classicSession(*session)})
	}
}

func mutateClassicSession(database *db.DB, broker *sse.Broker, registry *agent.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := decodeJSON(r, &body); err != nil {
			jsonError(w, "Expected an object", 400)
			return
		}
		var session *db.ChatSession
		var err error
		status := http.StatusOK
		if r.Method == http.MethodPost {
			if !onlyFields(body, "title", "agent_id") {
				jsonError(w, "Only a title and the configured web agent are supported", 400)
				return
			}
			if agentID, ok := body["agent_id"].(string); ok && agentID != "web" && agentID != "default" {
				jsonError(w, "Only a title and the configured web agent are supported", 400)
				return
			}
			title, ok := body["title"].(string)
			if !ok {
				jsonError(w, "Session name is required", 400)
				return
			}
			session, err = database.CreateSession(title, nil)
			if err == nil && registry != nil {
				if provider, getErr := registry.Get("pi"); getErr == nil {
					if model := provider.Status().Model; model != "" {
						_ = database.RememberSessionModel(session.ID, provider.ID(), provider.ID()+":"+session.ID, model)
					}
				}
			}
			status = http.StatusCreated
		} else {
			id := chi.URLParam(r, "id")
			action, _ := body["action"].(string)
			var name *string
			var pinned, archived *bool
			switch action {
			case "rename":
				if !onlyFields(body, "action", "title") {
					jsonError(w, "Unsupported session action or fields", 400)
					return
				}
				title, ok := body["title"].(string)
				if !ok {
					jsonError(w, "title is required", 400)
					return
				}
				name = &title
			case "pin":
				if !onlyFields(body, "action", "pinned") {
					jsonError(w, "Unsupported session action or fields", 400)
					return
				}
				value, ok := body["pinned"].(bool)
				if !ok {
					jsonError(w, "pinned must be boolean", 400)
					return
				}
				pinned = &value
			case "archive", "restore":
				if !onlyFields(body, "action") {
					jsonError(w, "Unsupported session action or fields", 400)
					return
				}
				value := action == "archive"
				archived = &value
			default:
				jsonError(w, "Unsupported session action or fields", 400)
				return
			}
			session, err = database.UpdateSession(id, name, pinned, archived)
		}
		if err != nil {
			sessionError(w, err)
			return
		}
		if broker != nil {
			broker.Broadcast(sse.Event{Type: "sessions_changed", Data: map[string]any{}})
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"session": classicSession(*session)})
	}
}

func classicSession(session db.ChatSession) map[string]any {
	state := "idle"
	if session.IsRunning {
		state = "running"
	} else if session.QueuedCount > 0 {
		state = "queued"
	}
	return map[string]any{"id": session.ID, "name": session.Name, "title": session.Name, "parent_id": session.ParentID, "parent_session_id": session.ParentID, "archived": session.Archived, "pinned": session.Pinned, "created_at": session.CreatedAt, "updated_at": session.UpdatedAt, "archived_at": session.ArchivedAt, "archived_at_source": session.ArchivedAtSource, "message_count": session.MessageCount, "last_message_at": session.LastMessageAt, "last_message_id": session.LastMessageID, "running": session.IsRunning, "scope": map[string]any{"agent_id": "web"}, "state": map[string]any{"status": state, "queue_count": session.QueuedCount, "pinned": session.Pinned, "archived_at": session.ArchivedAt, "archived_at_source": session.ArchivedAtSource}, "capabilities": map[string]any{"fork": false}}
}

func onlyFields(value map[string]any, fields ...string) bool {
	allowed := map[string]bool{}
	for _, field := range fields {
		allowed[field] = true
	}
	for field := range value {
		if !allowed[field] {
			return false
		}
	}
	return len(value) > 0
}
func sessionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrSessionNotFound):
		jsonError(w, "Session not found", 404)
	case errors.Is(err, db.ErrSessionConflict), strings.Contains(err.Error(), "Cannot archive"), strings.Contains(err.Error(), "Restore"):
		jsonError(w, err.Error(), 409)
	default:
		jsonError(w, err.Error(), 400)
	}
}

func normalizeSessionID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "default"
	}
	return value
}
