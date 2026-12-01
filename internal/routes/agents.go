package routes

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/rcarmo/vibes/internal/agent"
	"github.com/rcarmo/vibes/internal/db"
	"github.com/rcarmo/vibes/internal/server/sse"
)

// Agents mounts agent-related routes.
var planSessionID = "default"
var planSessionMu sync.Mutex

func SetPlanSession(sessionID string) {
	planSessionMu.Lock()
	planSessionID = normalizeSessionID(sessionID)
	planSessionMu.Unlock()
}
func currentPlanSession() string {
	planSessionMu.Lock()
	defer planSessionMu.Unlock()
	return planSessionID
}

func Agents(registry *agent.Registry, threadAgents *agent.ThreadManager, database *db.DB, broker *sse.Broker, externalTurnMgr ...*TurnManager) func(r chi.Router) {
	permissionBroker := NewPermissionBroker(broker, 30*time.Second, database)
	wireACPPermissionHandlers(registry, threadAgents, permissionBroker)
	queue := NewFollowUpQueue()
	turnMgr := NewTurnManager()
	if len(externalTurnMgr) > 0 && externalTurnMgr[0] != nil {
		turnMgr = externalTurnMgr[0]
	}
	return func(r chi.Router) {
		r.Post("/side-prompt/stream", streamSidePrompt(registry, threadAgents, database, broker))
		r.Get("/", listAgents(registry))
		r.Get("/status", getAgentStatus(registry, threadAgents, database, queue))
		r.Get("/providers", getProviders(registry))
		r.Post("/providers/{id}/activate", activateProvider(registry))
		r.Post("/{id}/message", sendAgentMessage(registry, threadAgents, database, broker, queue))
		r.Post("/{id}/cancel", cancelAgentTurn(registry, threadAgents, database, broker))
		r.Get("/models", getAgentModels(registry))
		r.Get("/queue", getQueue(queue))
		r.Post("/queue-remove", removeQueueItem(queue, broker))
		r.Post("/queue-move-up", moveQueueItem(queue, broker))
		r.Post("/queue-steer", steerQueueItem(queue, broker))
		r.Get("/turn/{id}", getTurnPreviewHandler(turnMgr))
		r.Post("/turn/{id}/panel", setTurnPanelHandler(turnMgr))
		r.Get("/plan", func(w http.ResponseWriter, r *http.Request) {
			plan, err := database.GetSessionPlan(normalizeSessionID(r.URL.Query().Get("session_id")))
			if err != nil && r.URL.Query().Get("session_id") != "" {
				jsonError(w, err.Error(), 500)
				return
			}
			if r.URL.Query().Get("session_id") == "" {
				plan, err = database.GetSessionPlan(currentPlanSession())
			}
			if err != nil {
				jsonError(w, err.Error(), 500)
				return
			}
			jsonResp(w, plan)
		})
		r.Put("/plan", func(w http.ResponseWriter, r *http.Request) {
			var request struct {
				Markdown         string `json:"markdown"`
				ExpectedRevision *int64 `json:"expected_revision"`
				RequestID        string `json:"request_id"`
			}
			if err := decodeJSON(r, &request); err != nil {
				jsonError(w, "invalid plan", 400)
				return
			}
			sessionID := normalizeSessionID(r.URL.Query().Get("session_id"))
			if r.URL.Query().Get("session_id") == "" {
				sessionID = currentPlanSession()
			}
			var plan db.SessionPlan
			var err error
			if request.RequestID != "" {
				if request.ExpectedRevision == nil {
					jsonError(w, "expected_revision required with request_id", 400)
					return
				}
				plan, _, err = database.ApplySessionPlan(sessionID, request.RequestID, request.Markdown, *request.ExpectedRevision)
			} else if request.ExpectedRevision != nil {
				plan, err = database.SetSessionPlan(sessionID, request.Markdown, *request.ExpectedRevision)
			} else {
				plan, err = database.SetSessionPlan(sessionID, request.Markdown)
			}
			if errors.Is(err, db.ErrPlanRevisionConflict) {
				fresh, _ := database.GetSessionPlan(sessionID)
				jsonErrorData(w, "plan revision conflict", http.StatusConflict, map[string]any{"code": "revision_conflict", "plan": fresh})
				return
			}
			if errors.Is(err, db.ErrReceiptConflict) {
				jsonError(w, "request_id conflicts with prior content", http.StatusConflict)
				return
			}
			if err != nil {
				jsonError(w, err.Error(), 500)
				return
			}
			broker.Broadcast(sse.Event{Type: "plan_changed", Data: map[string]any{"session_id": sessionID, "plan": plan}})
			jsonResp(w, plan)
		})
		r.Post("/respond", permissionBroker.RespondHandler())
		r.Get("/whitelist", getWhitelist(database))
		r.Post("/whitelist", addWhitelist(database))
		r.Delete("/whitelist", removeWhitelist(database))
	}
}

func listAgents(registry *agent.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ids := registry.List()
		agents := make([]map[string]interface{}, 0, len(ids))
		for _, id := range ids {
			p, _ := registry.Get(id)
			status := p.Status()
			agents = append(agents, map[string]interface{}{
				"id":     id,
				"status": status.State,
				"model":  status.Model,
				"active": id == registry.Active(),
			})
		}
		jsonResp(w, agents)
	}
}

func getAgentStatus(registry *agent.Registry, threadAgents *agent.ThreadManager, database *db.DB, queues ...*FollowUpQueue) http.HandlerFunc {
	var followups *FollowUpQueue
	if len(queues) > 0 {
		followups = queues[0]
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := registry.Get("default")
		if err != nil {
			jsonResp(w, map[string]string{"status": "no_agent"})
			return
		}
		status := p.Status()
		turns := []agent.ProviderStatus{}
		durableTurns, turnErr := database.ActiveTurns()
		if threadAgents != nil {
			turns = threadAgents.Snapshot()
		}
		if turnErr == nil {
			turns = durableTurns
		}
		active := "idle"
		for _, turn := range turns {
			if turn.Busy {
				active = "busy"
				break
			}
		}
		queued := []QueueItem{}
		if followups != nil {
			queued = followups.listFor(normalizeSessionID(r.URL.Query().Get("session_id")))
		}
		jsonResp(w, map[string]interface{}{
			"status":           active,
			"model":            status.Model,
			"context_pct":      status.ContextPct,
			"agent_id":         p.ID(),
			"active_turns":     turns,
			"queued_followups": queued,
			"pending_steers":   []interface{}{},
		})
	}
}

func getProviders(registry *agent.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		jsonResp(w, map[string]interface{}{
			"providers": registry.Descriptors(),
			"active":    registry.Active(),
		})
	}
}

func streamSidePrompt(registry *agent.Registry, threadAgents *agent.ThreadManager, _ *db.DB, _ *sse.Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Prompt       string `json:"prompt"`
			SystemPrompt string `json:"system_prompt"`
			SessionID    string `json:"session_id"`
			ChatJID      string `json:"chat_jid"`
		}
		if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.Prompt) == "" {
			jsonError(w, "prompt required", http.StatusBadRequest)
			return
		}
		provider, err := registry.Get("pi")
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadGateway)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			jsonError(w, "streaming unsupported", http.StatusNotImplemented)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		fmt.Fprintf(w, "event: side_prompt_start\ndata: {}\n\n")
		flusher.Flush()
		prompt := strings.TrimSpace(req.Prompt)
		if req.SystemPrompt != "" {
			prompt = req.SystemPrompt + "\n\n" + prompt
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		threadID := int64(time.Now().UnixNano() & 0x7fffffffffffffff)
		lease, isolated, err := threadAgents.Acquire(ctx, threadID, provider.ID(), 1)
		if err != nil {
			fmt.Fprintf(w, "event: side_prompt_error\ndata: %s\n\n", mustJSON(map[string]any{"error": err.Error()}))
			flusher.Flush()
			return
		}
		activeProvider := provider
		if isolated && lease != nil {
			defer lease.Release()
			activeProvider = lease.Provider()
		}
		if err := activeProvider.Prompt(ctx, prompt, threadID); err != nil {
			fmt.Fprintf(w, "event: side_prompt_error\ndata: %s\n\n", mustJSON(map[string]any{"error": err.Error()}))
			flusher.Flush()
			return
		}
		result := ""
		if collector, ok := activeProvider.(interface{ CollectedDraft() string }); ok {
			result = collector.CollectedDraft()
		}
		fmt.Fprintf(w, "event: side_prompt_done\ndata: %s\n\n", mustJSON(map[string]any{"result": result, "model": activeProvider.Status().Model}))
		flusher.Flush()
	}
}

func mustJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return `{"error":"failed to encode event"}`
	}
	return string(data)
}

func cancelAgentTurn(registry *agent.Registry, threadAgents *agent.ThreadManager, database *db.DB, broker *sse.Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		var req struct {
			ThreadID  *int64 `json:"thread_id"`
			SessionID string `json:"session_id"`
			TurnID    string `json:"turn_id"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&req)
		}
		if threadAgents != nil && req.ThreadID == nil && req.TurnID != "" {
			turns, err := database.ActiveTurns()
			if err == nil {
				for _, turn := range turns {
					if turn.TurnID == req.TurnID && (req.SessionID == "" || turn.SessionID == req.SessionID) {
						threadID := turn.ThreadID
						req.ThreadID = &threadID
						break
					}
				}
			}
		}
		if threadAgents != nil && req.ThreadID != nil {
			var err error
			if strings.HasPrefix(req.TurnID, "compaction-") {
				err = threadAgents.CancelCompaction(*req.ThreadID)
			} else {
				err = threadAgents.Cancel(*req.ThreadID)
			}
			if err != nil {
				jsonError(w, err.Error(), http.StatusInternalServerError)
				return
			}
			broker.Broadcast(sse.Event{Type: "agent_status", Data: map[string]interface{}{"type": "cancelled", "thread_id": *req.ThreadID, "turn_id": req.TurnID, "session_id": req.SessionID}})
			jsonResp(w, map[string]any{"status": "cancelled", "thread_id": *req.ThreadID})
			return
		}
		if id == "" {
			id = "default"
		}
		p, err := registry.Get(id)
		if err != nil {
			jsonError(w, "unknown agent: "+id, http.StatusBadRequest)
			return
		}
		if err := p.Cancel(); err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		broker.Broadcast(sse.Event{Type: "agent_status", Data: map[string]string{"type": "cancelled"}})
		jsonResp(w, map[string]string{"status": "cancelled", "agent_id": p.ID()})
	}
}

func activateProvider(registry *agent.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if id == "" {
			jsonError(w, "provider id is required", http.StatusBadRequest)
			return
		}
		if err := registry.SetActive(id); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonResp(w, map[string]interface{}{"status": "ok", "active": id})
	}
}

type agentMessageRequest struct {
	Content         string                     `json:"content"`
	ThreadID        *int64                     `json:"thread_id"`
	MediaIDs        []int64                    `json:"media_ids"`
	BackendID       string                     `json:"backend_id"`
	Context         []agent.PromptResourceLink `json:"context"`
	ClientRequestID string                     `json:"client_request_id"`
	SessionID       string                     `json:"session_id"`
}

// dispatchResponse records admission status without making an HTTP request.
type dispatchResponse struct {
	header http.Header
	status int
}

func (r *dispatchResponse) Header() http.Header { return r.header }
func (r *dispatchResponse) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}
func (r *dispatchResponse) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return len(p), nil
}

func sendAgentMessage(registry *agent.Registry, threadAgents *agent.ThreadManager, database *db.DB, broker *sse.Broker, queues ...*FollowUpQueue) http.HandlerFunc {
	var followups *FollowUpQueue
	if len(queues) > 0 {
		followups = queues[0]
	}
	var admit func(http.ResponseWriter, context.Context, string, agentMessageRequest, bool)
	admit = func(w http.ResponseWriter, ctx context.Context, agentID string, req agentMessageRequest, dispatching bool) {
		if req.Content == "" {
			jsonError(w, "content is required", http.StatusBadRequest)
			return
		}
		sessionID := normalizeSessionID(req.SessionID)
		SetOpenFileSession(sessionID)
		SetPlanSession(sessionID)
		if strings.HasPrefix(req.Content, "/skill:") {
			parts := strings.SplitN(strings.TrimSpace(req.Content), " ", 2)
			name := strings.TrimPrefix(parts[0], "/skill:")
			root := os.Getenv("PI_CODING_AGENT_DIR")
			if root == "" {
				root = filepath.Join(os.Getenv("VIBES_WORKSPACE"), ".pi")
			}
			content, err := os.ReadFile(filepath.Join(root, "skills", filepath.Base(name), "SKILL.md"))
			if err != nil {
				cmd := &SlashCommandResult{Message: "Unknown skill: " + name}
				jsonResp(w, map[string]any{"status": "command", "command": cmd, "error": cmd.Message})
				return
			}
			prompt := fmt.Sprintf("<skill name=\"%s\">\n%s\n</skill>", name, strings.TrimSpace(string(content)))
			if len(parts) == 2 {
				prompt += "\n\n" + parts[1]
			}
			req.Content = prompt
		}
		session, err := database.GetSession(sessionID)
		if err != nil {
			sessionError(w, err)
			return
		}
		if session.Archived {
			jsonError(w, "Session is archived", http.StatusConflict)
			return
		}
		requestID := strings.TrimSpace(req.ClientRequestID)
		if requestID == "" {
			requestID = "go-message-" + uuid.NewString()
		}

		selectedAgentID := strings.TrimSpace(req.BackendID)
		if selectedAgentID == "" {
			selectedAgentID = agentID
		}
		if selectedAgentID == "default" && req.ThreadID != nil {
			if tb, err := database.GetThreadBackend(*req.ThreadID); err == nil && tb != nil && tb.Backend.ID != "" {
				selectedAgentID = tb.Backend.ID
			}
		}

		// Handle built-in slash commands locally before touching the timeline/agent.
		slashEnv := SlashCommandEnv{Registry: registry, DB: database, BackendID: selectedAgentID, SessionID: sessionID, Context: ctx}
		if strings.HasPrefix(req.Content, "/") && threadAgents != nil {
			if candidate, err := registry.Get(selectedAgentID); err == nil {
				slashEnv.Isolated = threadAgents.IsIsolated(candidate.ID())
			}
		}
		if cmd, handled := HandleSlashCommand(req.Content, slashEnv); handled {
			if cmd.Action == "clear" {
				jsonResp(w, map[string]interface{}{
					"status":  "command",
					"command": cmd,
				})
				return
			}
			if strings.TrimSpace(cmd.Message) != "" {
				provider, _ := registry.Get(selectedAgentID)
				providerID := selectedAgentID
				model := ""
				if provider != nil {
					providerID = provider.ID()
					model = provider.Status().Model
				}
				postID, eventData, err := storeLocalAgentResponse(database, cmd, registry, providerID, model, sessionID)
				if cmd.ModelLabel != "" {
					backendID := providerID
					if provider != nil {
						backendID = provider.ID()
					}
					_ = database.RememberSessionModel(sessionID, backendID, backendID+":"+sessionID, cmd.ModelLabel)
				}
				if err != nil {
					jsonError(w, err.Error(), http.StatusInternalServerError)
					return
				}
				broker.Broadcast(sse.Event{Type: "agent_response", Data: eventData})
				if cmd.Payload != nil {
					broker.Broadcast(sse.Event{Type: "agents_changed", Data: cmd.Payload})
				}
				jsonResp(w, map[string]interface{}{
					"id":      postID,
					"status":  "command",
					"command": cmd,
					"ui_only": cmd.UIOnly,
				})
				return
			}
			jsonResp(w, map[string]interface{}{
				"status":  "command",
				"command": cmd,
			})
			return
		}

		// Validate the provider before storing the user message.
		provider, err := registry.Get(selectedAgentID)
		if err != nil {
			jsonError(w, "unknown agent: "+selectedAgentID, http.StatusBadRequest)
			return
		}
		backendMeta := backendMetadataFor(registry, selectedAgentID, provider.Status().Model, "prompt")
		backendMeta.ThreadBackendGeneration = 1
		if followups != nil {
			if turns, turnErr := database.ActiveTurns(); turnErr == nil {
				for _, turn := range turns {
					if turn.SessionID == sessionID {
						if dispatching {
							jsonError(w, "session already has an active turn", http.StatusConflict)
							return
						}
						item := followups.add(QueueItem{Content: req.Content, Mode: "queue", ThreadID: turn.ThreadID, AgentID: provider.ID(), SessionID: sessionID, TurnID: turn.TurnID, request: req})
						broker.Broadcast(sse.Event{Type: "agent_followup_queued", Data: item})
						w.WriteHeader(http.StatusCreated)
						jsonResp(w, map[string]any{"status": "queued", "queued": "followup", "item": item, "thread_id": turn.ThreadID})
						return
					}
				}
			}
		}
		if req.ThreadID == nil {
			if existingThreadID, lookupErr := database.LatestThreadForSession(sessionID); lookupErr == nil {
				req.ThreadID = &existingThreadID
			} else if !errors.Is(lookupErr, db.ErrCompactionMissing) {
				jsonError(w, lookupErr.Error(), http.StatusInternalServerError)
				return
			}
		}

		fingerprintBytes, err := json.Marshal(struct {
			Content   string                     `json:"content"`
			ThreadID  *int64                     `json:"thread_id"`
			MediaIDs  []int64                    `json:"media_ids"`
			BackendID string                     `json:"backend_id"`
			Context   []agent.PromptResourceLink `json:"context"`
		}{req.Content, req.ThreadID, req.MediaIDs, selectedAgentID, req.Context})
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fingerprint := fmt.Sprintf("%x", sha256.Sum256(fingerprintBytes))
		if recovered, err := database.RecoverPrompt(sessionID, requestID, fingerprint); err != nil {
			if errors.Is(err, db.ErrReceiptConflict) {
				jsonError(w, "client_request_id conflicts with prior content", http.StatusConflict)
				return
			}
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		} else if recovered != nil {
			status := recovered.ResponseStatus
			if status < 200 || status > 599 {
				status = http.StatusAccepted
			}
			if recovered.State == "uncertain" {
				status = http.StatusConflict
			}
			w.WriteHeader(status)
			_, _ = w.Write(recovered.Result)
			return
		}
		threadID := int64(0)
		if req.ThreadID != nil {
			threadID = *req.ThreadID
			threadBackend, changedBackend, previousBackend, err := switchThreadBackend(database, registry, threadID, backendMeta.ID)
			if err != nil {
				jsonError(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if threadBackend != nil {
				backendMeta.ThreadBackendGeneration = threadBackend.BackendGeneration
			}
			if changedBackend && previousBackend != "" && previousBackend != backendMeta.ID {
				_ = recordBackendSwitch(database, broker, threadID, previousBackend, backendMeta.ID, backendMeta.ThreadBackendGeneration)
			}
		}

		// Store the user message
		interaction := db.InteractionData{
			Type:      "user_message",
			Content:   req.Content,
			SessionID: sessionID,
			MediaIDs:  req.MediaIDs,
			Backend:   &backendMeta,
		}
		if req.ThreadID != nil {
			interaction.ThreadID = req.ThreadID
		}
		data, err := db.MarshalInteraction(interaction)
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var reservation *agent.ThreadReservation
		admitted, err := database.AdmitPrompt(sessionID, requestID, fingerprint, data, req.ThreadID, backendMeta)
		if err != nil {
			if errors.Is(err, db.ErrReceiptConflict) {
				jsonError(w, "client_request_id conflicts with prior content", http.StatusConflict)
				return
			}
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		postID, threadID := admitted.PostID, admitted.ThreadID

		if req.ThreadID == nil {
			threadID = postID
			threadBackend, _, _, err := switchThreadBackend(database, registry, threadID, backendMeta.ID)
			if err != nil {
				jsonError(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if threadBackend != nil {
				backendMeta.ThreadBackendGeneration = threadBackend.BackendGeneration
			}
		}

		if threadAgents != nil {
			var isolated bool
			resolvedContent, resolveErr := database.ResolveKeychainText(req.Content)
			if resolveErr != nil {
				_ = database.MarkPromptReceiptUncertain(sessionID, requestID)
				jsonError(w, resolveErr.Error(), http.StatusInternalServerError)
				return
			}
			keyEnv, envErr := database.KeychainEnvironment(req.Content)
			if envErr != nil {
				_ = database.MarkPromptReceiptUncertain(sessionID, requestID)
				jsonError(w, envErr.Error(), http.StatusInternalServerError)
				return
			}
			if resolvedContent != req.Content {
				req.Content = resolvedContent
			}
			reservation, isolated, err = threadAgents.ReserveWithEnvironment(threadID, selectedAgentID, backendMeta.ThreadBackendGeneration, keyEnv)
			if errors.Is(err, agent.ErrThreadBusy) && followups != nil && !dispatching {
				item := followups.add(QueueItem{
					Content: req.Content, Mode: "queue", ThreadID: threadID, AgentID: selectedAgentID,
					SessionID: sessionID, TurnID: admitted.TurnID, request: req,
				})
				_ = database.ConfirmPromptReceipt(sessionID, requestID, json.RawMessage(`{}`))
				broker.Broadcast(sse.Event{Type: "agent_followup_queued", Data: item})
				w.WriteHeader(http.StatusCreated)
				jsonResp(w, map[string]any{"status": "queued", "queued": "followup", "item": item, "thread_id": threadID})
				return
			}
			if err != nil {
				result, _ := json.Marshal(map[string]string{"error": err.Error()})
				_ = database.RejectPromptReceipt(sessionID, requestID, http.StatusConflict, result)
				_ = database.DeleteInteraction(postID, false)
				jsonError(w, err.Error(), http.StatusConflict)
				return
			}
			if !isolated {
				reservation = nil
			}
		}

		// Broadcast user message via SSE
		if post, err := database.GetInteraction(postID); err == nil {
			broker.Broadcast(sse.Event{Type: "new_post", Data: post})
		}

		// Launch agent prompt in background
		promptCtx := context.Background()
		go func() {
			promptReq := agent.PromptRequest{
				Text: req.Content, ThreadID: threadID, TurnID: admitted.TurnID,
				SessionID: sessionID, BackendGeneration: backendMeta.ThreadBackendGeneration,
				ResourceLinks: req.Context,
			}
			activeProvider := provider
			lease, isolated, acquireErr := (*agent.ThreadLease)(nil), false, error(nil)
			if threadAgents != nil {
				if reservation != nil {
					lease, isolated, acquireErr = threadAgents.AcquireReserved(promptCtx, reservation)
				} else {
					lease, isolated, acquireErr = threadAgents.Acquire(promptCtx, threadID, selectedAgentID, backendMeta.ThreadBackendGeneration)
				}
			}
			if acquireErr != nil {
				result, _ := json.Marshal(map[string]string{"error": acquireErr.Error()})
				_ = database.RejectPromptReceipt(sessionID, requestID, http.StatusConflict, result)
				broker.Broadcast(sse.Event{Type: "agent_error", Data: map[string]any{"error": acquireErr.Error(), "thread_id": threadID}})
				return
			}
			if isolated && lease != nil {
				defer lease.Release()
				activeProvider = lease.Provider()
				lease.SetTurnScope(agent.TurnScope{
					SessionID: sessionID, TurnID: admitted.TurnID, ThreadID: threadID,
					BackendID: selectedAgentID, Generation: backendMeta.ThreadBackendGeneration,
				})
				defer lease.ClearTurnScope()
			}
			dispatchNext := func() {
				if followups == nil {
					return
				}
				item, ok := followups.popFor(sessionID, threadID)
				if !ok {
					return
				}
				if lease != nil {
					lease.Release()
				}
				response := dispatchResponse{header: make(http.Header)}
				next := item.request
				next.ThreadID, next.BackendID, next.SessionID = &item.ThreadID, item.AgentID, item.SessionID
				admit(&response, promptCtx, item.AgentID, next, true)
				if response.status != http.StatusAccepted {
					followups.restore(item)
					broker.Broadcast(sse.Event{Type: "agent_error", Data: map[string]any{
						"error":     fmt.Sprintf("could not admit queued follow-up (status %d)", response.status),
						"thread_id": threadID, "session_id": sessionID,
					}})
					return
				}
				broker.Broadcast(sse.Event{Type: "agent_followup_consumed", Data: item})
			}
			err := restoreSessionModel(promptCtx, database, activeProvider, sessionID, activeProvider.ID())
			if err == nil {
				if richProvider, ok := activeProvider.(agent.RichPromptProvider); ok {
					err = richProvider.PromptRequest(promptCtx, promptReq)
				} else {
					err = activeProvider.Prompt(promptCtx, req.Content, threadID)
				}
			}
			if err != nil {
				if errors.Is(err, agent.ErrCancelled) || errors.Is(err, context.Canceled) {
					_ = database.MarkPromptReceiptUncertain(sessionID, requestID)
					cancelData := map[string]interface{}{"type": "cancelled", "turn_id": admitted.TurnID, "thread_id": threadID, "session_id": sessionID}
					if stored, storeErr := database.StoreTurnEvent(sessionID, threadID, admitted.TurnID, selectedAgentID, backendMeta.ThreadBackendGeneration, "agent_status", cancelData); storeErr == nil {
						broker.Broadcast(sse.Event{ID: stored.Sequence, Type: stored.Type, Data: cancelData})
					} else {
						broker.Broadcast(sse.Event{Type: "agent_status", Data: cancelData})
					}
					dispatchNext()
					return
				}
				result, _ := json.Marshal(map[string]string{"error": err.Error()})
				_ = database.RejectPromptReceipt(sessionID, requestID, http.StatusBadGateway, result)
				errorData, _ := db.MarshalInteraction(db.InteractionData{Type: "agent_response", SessionID: sessionID, TurnID: admitted.TurnID, Content: "Error: " + err.Error(), AgentID: selectedAgentID, ThreadID: &threadID})
				if errorID, insertErr := database.InsertInteraction(errorData); insertErr == nil {
					if post, getErr := database.GetInteraction(errorID); getErr == nil {
						broker.Broadcast(sse.Event{Type: "agent_response", Data: post})
					}
				}
				errData := map[string]interface{}{"type": "failed", "error": err.Error(), "thread_id": threadID, "turn_id": admitted.TurnID, "session_id": sessionID}
				if stored, storeErr := database.StoreTurnEvent(sessionID, threadID, admitted.TurnID, selectedAgentID, backendMeta.ThreadBackendGeneration, "agent_error", errData); storeErr == nil {
					broker.Broadcast(sse.Event{ID: stored.Sequence, Type: stored.Type, Data: errData})
				} else {
					broker.Broadcast(sse.Event{Type: "agent_error", Data: errData})
				}
				dispatchNext()
				return
			}

			// Collect final content from the provider's draft accumulator
			type draftCollector interface {
				CollectedDraft() string
			}
			finalContent := "(response delivered via streaming)"
			if dc, ok := activeProvider.(draftCollector); ok {
				if draft := dc.CollectedDraft(); draft != "" {
					finalContent = draft
				}
			}

			responseBackend := backendMetadataFor(registry, selectedAgentID, activeProvider.Status().Model, "response")
			responseBackend.ThreadBackendGeneration = backendMeta.ThreadBackendGeneration

			// Store agent response (content was streamed via SSE draft events)
			agentData := db.InteractionData{
				Type:      "agent_response",
				SessionID: sessionID,
				TurnID:    admitted.TurnID,
				Content:   finalContent,
				AgentID:   activeProvider.ID(),
				ThreadID:  &threadID,
				Model:     activeProvider.Status().Model,
				Backend:   &responseBackend,
			}
			respData, _ := db.MarshalInteraction(agentData)
			respID, err := database.InsertInteraction(respData)
			if err != nil {
				_ = database.MarkPromptReceiptUncertain(sessionID, requestID)
				broker.Broadcast(sse.Event{Type: "agent_error", Data: map[string]any{"error": err.Error(), "thread_id": threadID}})
				return
			}
			post, err := database.GetInteraction(respID)
			if err != nil {
				_ = database.MarkPromptReceiptUncertain(sessionID, requestID)
				return
			}
			completed, _ := json.Marshal(map[string]any{"id": postID, "thread_id": threadID, "turn_id": admitted.TurnID, "response_id": respID, "status": "completed", "client_request_id": requestID})
			if err := database.ConfirmPromptReceipt(sessionID, requestID, completed); err != nil {
				_ = database.MarkPromptReceiptUncertain(sessionID, requestID)
			}
			doneData := map[string]any{"type": "done", "turn_id": admitted.TurnID, "thread_id": threadID, "session_id": sessionID}
			if stored, storeErr := database.StoreTurnEvent(sessionID, threadID, admitted.TurnID, selectedAgentID, backendMeta.ThreadBackendGeneration, "agent_status", doneData); storeErr == nil {
				broker.Broadcast(sse.Event{ID: stored.Sequence, Type: stored.Type, Data: doneData})
			}
			broker.Broadcast(sse.Event{Type: "agent_response", Data: post})
			dispatchNext()
		}()

		// Return the admitted turn and no-replay receipt immediately.
		w.WriteHeader(http.StatusAccepted)
		result, err := json.Marshal(map[string]interface{}{
			"id": postID, "thread_id": threadID, "turn_id": admitted.TurnID, "agent_id": selectedAgentID,
			"backend": backendMeta, "status": "queued", "client_request_id": requestID,
		})
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(result)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		var req agentMessageRequest
		if err := decodeJSON(r, &req); err != nil {
			jsonError(w, "invalid body", http.StatusBadRequest)
			return
		}
		admit(w, r.Context(), chi.URLParam(r, "id"), req, false)
	}
}

func restoreSessionModel(_ context.Context, database *db.DB, provider agent.Provider, sessionID, backendID string) error {
	model, err := database.SessionModel(sessionID, backendID)
	if err != nil || model == "" || model == provider.Status().Model {
		return err
	}
	setter, ok := provider.(interface {
		SetModel(provider, modelID string) error
	})
	if !ok {
		return nil
	}
	parts := strings.SplitN(model, "/", 2)
	if len(parts) != 2 && model == "pi" {
		return nil
	}
	if len(parts) != 2 {
		return fmt.Errorf("invalid saved session model")
	}
	return setter.SetModel(parts[0], parts[1])
}

func backendMetadataFor(registry *agent.Registry, providerID, model, mode string) db.BackendMetadata {
	descriptor, ok := registry.Descriptor(providerID)
	if !ok && providerID == "default" {
		descriptor, ok = registry.Descriptor(registry.Active())
	}
	meta := db.BackendMetadata{ID: providerID, Model: model, Mode: mode}
	if ok {
		meta.ID = descriptor.ID
		meta.Family = descriptor.Family
		meta.Transport = descriptor.Transport
		meta.Label = descriptor.Label
		if meta.Model == "" {
			meta.Model = descriptor.Model
		}
	}
	return meta
}

func storeLocalAgentResponse(database *db.DB, cmd *SlashCommandResult, registry *agent.Registry, providerID, model, sessionID string) (int64, map[string]interface{}, error) {
	backend := backendMetadataFor(registry, providerID, model, "local_command")
	payload := db.InteractionData{
		Type:      "agent_response",
		SessionID: sessionID,
		Content:   cmd.Message,
		AgentID:   providerID,
		Model:     model,
		Backend:   &backend,
	}
	data, err := db.MarshalInteraction(payload)
	if err != nil {
		return 0, nil, err
	}
	id, err := database.InsertInteraction(data)
	if err != nil {
		return 0, nil, err
	}
	interaction, err := database.GetInteraction(id)
	if err != nil {
		return 0, nil, err
	}
	eventData := map[string]interface{}{
		"id":        interaction.ID,
		"timestamp": interaction.Timestamp,
		"data":      interaction.Data,
	}
	if cmd.Payload != nil {
		for key, value := range cmd.Payload {
			eventData[key] = value
		}
	}
	if cmd.UserName != "" {
		eventData["user_name"] = cmd.UserName
	}
	if cmd.UserAvatar != "" {
		eventData["user_avatar"] = cmd.UserAvatar
	}
	if cmd.UserAvatarBackground != "" {
		eventData["user_avatar_background"] = cmd.UserAvatarBackground
	}
	if cmd.ModelLabel != "" {
		eventData["model"] = cmd.ModelLabel
	}
	if cmd.ThinkingLevel != "" {
		eventData["thinking_level"] = cmd.ThinkingLevel
	}
	if cmd.SupportsThinking {
		eventData["supports_thinking"] = true
	}
	eventData["backend"] = backend
	return id, eventData, nil
}

func getAgentModels(registry *agent.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := registry.Get("default")
		if err != nil {
			jsonResp(w, map[string]interface{}{"current": "", "models": []string{}})
			return
		}
		status := p.Status()

		var models []string
		type modelLister interface {
			AvailableModels(context.Context) ([]string, error)
		}
		if ml, ok := p.(modelLister); ok {
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			if listed, err := ml.AvailableModels(ctx); err == nil {
				models = append(models, listed...)
			}
		}
		seen := map[string]bool{}
		for _, model := range models {
			seen[model] = true
		}
		// Fallback/include current models from registered agents so ACP/other
		// providers still have at least their active model in the picker.
		for _, id := range registry.List() {
			ap, _ := registry.Get(id)
			if model := strings.TrimSpace(ap.Status().Model); model != "" && !seen[model] {
				models = append(models, model)
				seen[model] = true
			}
		}
		if models == nil {
			models = []string{}
		}

		jsonResp(w, map[string]interface{}{
			"current": status.Model,
			"model":   status.Model,
			"models":  models,
		})
	}
}

func getQueue(queue *FollowUpQueue) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		items := queue.listFor(normalizeSessionID(r.URL.Query().Get("session_id")))
		jsonResp(w, map[string]any{"items": items, "queued_followups": items})
	}
}

type queueMutation struct {
	RowID     int64  `json:"row_id"`
	SessionID string `json:"session_id"`
}

func readQueueMutation(w http.ResponseWriter, r *http.Request) (queueMutation, bool) {
	var req queueMutation
	if err := decodeJSON(r, &req); err != nil || req.RowID <= 0 {
		jsonError(w, "row_id required", http.StatusBadRequest)
		return req, false
	}
	req.SessionID = normalizeSessionID(req.SessionID)
	return req, true
}

func removeQueueItem(queue *FollowUpQueue, broker *sse.Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, ok := readQueueMutation(w, r)
		if !ok {
			return
		}
		item, ok := queue.removeFor(req.RowID, req.SessionID)
		if !ok {
			jsonError(w, "queue item not found", http.StatusNotFound)
			return
		}
		broker.Broadcast(sse.Event{Type: "agent_followup_removed", Data: map[string]any{"row_id": item.RowID, "session_id": item.SessionID}})
		jsonResp(w, map[string]string{"status": "removed"})
	}
}

func moveQueueItem(queue *FollowUpQueue, broker *sse.Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, ok := readQueueMutation(w, r)
		if !ok {
			return
		}
		if !queue.moveUp(req.RowID, req.SessionID) {
			jsonError(w, "queue item not found", http.StatusNotFound)
			return
		}
		items := queue.listFor(req.SessionID)
		broker.Broadcast(sse.Event{Type: "agent_followups_reordered", Data: map[string]any{"session_id": req.SessionID, "items": items}})
		jsonResp(w, map[string]any{"status": "reordered", "items": items})
	}
}

func steerQueueItem(queue *FollowUpQueue, broker *sse.Broker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, ok := readQueueMutation(w, r)
		if !ok {
			return
		}
		item, ok := queue.promoteFor(req.RowID, req.SessionID)
		if !ok {
			jsonError(w, "queue item not found", http.StatusNotFound)
			return
		}
		broker.Broadcast(sse.Event{Type: "agent_followup_removed", Data: item})
		broker.Broadcast(sse.Event{Type: "agent_steer_queued", Data: item})
		jsonResp(w, map[string]string{"status": "steered"})
	}
}

func getWhitelist(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		patterns, err := database.GetWhitelist()
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if patterns == nil {
			patterns = []string{}
		}
		jsonResp(w, map[string]interface{}{"patterns": patterns})
	}
}

func addWhitelist(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Pattern     string `json:"pattern"`
			Description string `json:"description"`
		}
		if err := decodeJSON(r, &req); err != nil {
			jsonError(w, "invalid body", http.StatusBadRequest)
			return
		}
		if req.Pattern == "" {
			jsonError(w, "pattern is required", http.StatusBadRequest)
			return
		}
		if err := database.AddWhitelistPattern(req.Pattern, req.Description); err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
		jsonResp(w, map[string]string{"status": "added", "pattern": req.Pattern})
	}
}

func removeWhitelist(database *db.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Pattern string `json:"pattern"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Pattern == "" {
			jsonError(w, "pattern is required", http.StatusBadRequest)
			return
		}
		if err := database.RemoveWhitelistPattern(req.Pattern); err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
