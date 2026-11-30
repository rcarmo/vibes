package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	vibes "github.com/rcarmo/vibes"
	"github.com/rcarmo/vibes/internal/agent"
	"github.com/rcarmo/vibes/internal/agent/acp"
	"github.com/rcarmo/vibes/internal/agent/pi"
	"github.com/rcarmo/vibes/internal/config"
	"github.com/rcarmo/vibes/internal/db"
	"github.com/rcarmo/vibes/internal/extensions"
	"github.com/rcarmo/vibes/internal/routes"
	"github.com/rcarmo/vibes/internal/server/sse"
)

// App is the top-level application container.
type App struct {
	Config       *config.Config
	Router       chi.Router
	DB           *db.DB
	Agents       *agent.Registry
	ThreadAgents *agent.ThreadManager
	Turns        *routes.TurnManager
	Extensions   *extensions.Registry
	SSE          *sse.Broker
}

// New creates and wires the application.
func New(cfg *config.Config) (*App, error) {
	// Open database
	database, err := db.Open(cfg.DBPath)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	// Create agent registry
	agentRegistry := agent.NewRegistry()
	threadAgents := agent.NewThreadManager()

	// Create SSE broker with disconnect handling (fixes #9)
	broker := sse.NewBroker()
	broker.SetReplay(func(sessionID string, after int64) ([]sse.Event, error) {
		events, err := database.ListTurnEventsAfter(sessionID, after, 500)
		if err != nil {
			return nil, err
		}
		out := make([]sse.Event, 0, len(events))
		for _, event := range events {
			var data interface{}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				return nil, err
			}
			out = append(out, sse.Event{ID: event.Sequence, Type: event.Type, Data: data})
		}
		return out, nil
	})
	var disconnectTimer *time.Timer
	var disconnectMu sync.Mutex

	broker.OnEmpty(func() {
		disconnectMu.Lock()
		defer disconnectMu.Unlock()
		timeout := time.Duration(cfg.DisconnectTimeout) * time.Second
		if timeout <= 0 {
			return
		}
		slog.Info("all SSE clients disconnected, starting disconnect timer", "timeout", timeout)
		disconnectTimer = time.AfterFunc(timeout, func() {
			slog.Info("disconnect timeout expired, shutting down agents")
			threadAgents.Shutdown(context.Background())
			for _, id := range agentRegistry.List() {
				if p, err := agentRegistry.Get(id); err == nil {
					p.Shutdown(context.Background())
				}
			}
		})
	})

	broker.OnReconnect(func() {
		disconnectMu.Lock()
		defer disconnectMu.Unlock()
		if disconnectTimer != nil {
			disconnectTimer.Stop()
			disconnectTimer = nil
			slog.Info("SSE client reconnected, cancelled disconnect timer")
		}
	})

	// Register supported backends. Product identity is separated from transport:
	// Pi uses native RPC, Copilot/Codex use ACP.
	agentEnv := agentEnvironment()
	mcpServers, err := acp.ParseMCPServersJSON(cfg.ACPMCPServersJSON)
	if err != nil {
		slog.Warn("invalid ACP MCP server configuration", "error", err)
	}
	mcpServers = appendVibesMCPServer(mcpServers, cfg)
	os.Setenv("VIBES_PI_TOOLS_URL", fmt.Sprintf("http://127.0.0.1:%d", cfg.Port))
	registerPiBackend(agentRegistry, threadAgents, cfg, workspaceDir())
	registerACPBackend(agentRegistry, threadAgents, "copilot", "GitHub Copilot", cfg.CopilotAgent, cfg.CopilotEnabled, workspaceDir(), agentEnv, cfg.ACPDebug, mcpServers, cfg.ACPFSReadTextEnabled, cfg.ACPFSReadTextMaxBytes, cfg.ACPFSWriteTextEnabled, cfg.ACPFSWriteRoot, cfg.ACPFSWriteTextMaxBytes, cfg.ACPFSWriteAllowOverwrite)
	registerACPBackend(agentRegistry, threadAgents, "codex", "Codex", cfg.CodexAgent, cfg.CodexEnabled, workspaceDir(), agentEnv, cfg.ACPDebug, mcpServers, cfg.ACPFSReadTextEnabled, cfg.ACPFSReadTextMaxBytes, cfg.ACPFSWriteTextEnabled, cfg.ACPFSWriteRoot, cfg.ACPFSWriteTextMaxBytes, cfg.ACPFSWriteAllowOverwrite)
	if cfg.DefaultAgent != "" {
		defaultBackend := cfg.DefaultAgent
		if defaultBackend == "acp" {
			defaultBackend = "copilot"
		}
		if err := agentRegistry.SetActive(defaultBackend); err != nil {
			slog.Warn("default backend unavailable", "id", defaultBackend, "error", err)
		}
	}

	app := &App{
		Config:       cfg,
		DB:           database,
		Agents:       agentRegistry,
		ThreadAgents: threadAgents,
		Turns:        routes.NewTurnManager(),
		Extensions:   extensions.NewRegistry(),
		SSE:          broker,
	}

	// Set up HTTP router
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(corsMiddleware)
	r.Use(optionalAPITokenMiddleware)

	// Health
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"status": "ok", "first_run_required": firstRunRequired()}); err != nil {
			slog.Debug("health response failed", "error", err)
		}
	})

	// API routes
	r.Route("/timeline", routes.Timeline(database))
	r.Route("/post", routes.Posts(database))
	r.Route("/thread", routes.Threads(database))
	r.Get("/thread/{id}/backend", routes.GetThreadBackend(database))
	r.Post("/thread/{id}/backend", routes.SetThreadBackend(database, agentRegistry, broker))
	r.Route("/search", routes.Search(database))
	r.Route("/hashtag", routes.Hashtags(database))
	r.Route("/media", routes.Media(database))
	r.Route("/workspace", routes.Workspace(workspaceDir(), database))
	r.Route("/agent", routes.Agents(agentRegistry, threadAgents, database, broker, app.Turns))
	r.Route("/api/sessions", routes.Sessions(database, broker, agentRegistry, threadAgents))
	r.Route("/api/keychain", routes.Keychain(database))
	r.Post("/agent/open-file", routes.OpenFileHandler(broker))

	// Custom action endpoints (fixes #3)
	actions, err := routes.LoadActions(cfg.ConfigPath)
	if err != nil {
		slog.Warn("failed to load custom actions", "path", cfg.ConfigPath, "error", err)
		actions = &routes.ActionsConfig{Endpoints: map[string]routes.ActionDef{}}
	}
	if len(actions.Endpoints) > 0 {
		// Mount action routes directly (not as subrouter) to avoid chi path conflict
		for actionID := range actions.Endpoints {
			_ = actionID // actions are dispatched by the handler
		}
		r.Post("/agent/{agent_id}/action/{action_id}", routes.TriggerAction(actions, agentRegistry, database, broker))
	}
	r.Get("/agent/commands", routes.GetCommands())

	// Link preview endpoint (fixes #10)
	r.Post("/link-preview", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.URL == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "url is required"})
			return
		}
		preview, err := routes.FetchLinkPreview(req.URL)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(preview)
	})
	r.Get("/agent/context", func(w http.ResponseWriter, r *http.Request) {
		sessionID := r.URL.Query().Get("session_id")
		if sessionID == "" {
			sessionID = "default"
		}
		var status agent.ProviderStatus
		if p, err := agentRegistry.Get("pi"); err == nil {
			if threadAgents.IsIsolated(p.ID()) {
				for _, thread := range threadAgents.Snapshot() {
					if thread.SessionID == sessionID && thread.BackendID == p.ID() && thread.ThreadID > 0 && (status.ThreadID == 0 || thread.ThreadID > status.ThreadID) {
						status = thread
					}
				}
			} else if sessionID == "default" {
				status = p.Status()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"used": status.ContextTokens, "total": status.ContextWindow, "pct": status.ContextPct})
	})
	r.Get("/agents", func(w http.ResponseWriter, r *http.Request) {
		// Alias for /agent/ list plus persisted user profile metadata.
		ids := agentRegistry.List()
		agents := make([]map[string]interface{}, 0, len(ids))

		// Expose configured custom actions so the frontend can render quick actions.
		actionDefs := make([]map[string]interface{}, 0, len(actions.Endpoints))
		for actionID, def := range actions.Endpoints {
			label := def.Description
			if label == "" {
				label = actionID
			}
			actionDefs = append(actionDefs, map[string]interface{}{
				"id":       actionID,
				"label":    label,
				"agent_id": def.AgentID,
			})
		}

		agentProfile, err := database.GetAgentProfile()
		if err != nil {
			slog.Warn("failed to load agent profile", "error", err)
		}
		for _, id := range ids {
			p, _ := agentRegistry.Get(id)
			s := p.Status()
			agentActions := make([]map[string]interface{}, 0, len(actionDefs))
			for _, a := range actionDefs {
				agentID, _ := a["agent_id"].(string)
				if agentID == "" || agentID == id {
					agentActions = append(agentActions, a)
				}
			}
			agents = append(agents, map[string]interface{}{
				"id":         id,
				"status":     s.State,
				"model":      s.Model,
				"active":     id == agentRegistry.Active(),
				"avatar_url": agentProfile.AvatarURL,
				"actions":    agentActions,
			})
		}

		userProfile, err := database.GetUserProfile()
		if err != nil {
			slog.Warn("failed to load user profile", "error", err)
			userProfile = db.UserProfile{Name: "You"}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"agents":    agents,
			"providers": agentRegistry.Descriptors(),
			"active":    agentRegistry.Active(),
			"user":      userProfile,
		})
	})

	// SSE stream
	r.Get("/sse/stream", broker.Handler())
	if os.Getenv("VIBES_ENABLE_TERMINAL") == "1" || os.Getenv("VIBES_ENABLE_TERMINAL") == "true" {
		r.Get("/terminal/ws", routes.TerminalHandler())
		slog.Info("terminal websocket enabled", "route", "/terminal/ws")
	} else {
		slog.Info("terminal websocket disabled (set VIBES_ENABLE_TERMINAL=1 to enable)")
	}

	if os.Getenv("VIBES_ENABLE_PPROF") == "1" || os.Getenv("VIBES_ENABLE_PPROF") == "true" {
		r.Mount("/debug/pprof", pprofAuthHandler(http.HandlerFunc(pprof.Index)))
		r.Get("/debug/pprof/cmdline", pprofAuthHandler(http.HandlerFunc(pprof.Cmdline)).ServeHTTP)
		r.Get("/debug/pprof/profile", pprofAuthHandler(http.HandlerFunc(pprof.Profile)).ServeHTTP)
		r.Get("/debug/pprof/symbol", pprofAuthHandler(http.HandlerFunc(pprof.Symbol)).ServeHTTP)
		r.Get("/debug/pprof/trace", pprofAuthHandler(http.HandlerFunc(pprof.Trace)).ServeHTTP)
		slog.Info("pprof endpoints enabled", "prefix", "/debug/pprof")
	}

	// Extension routes
	for _, route := range app.Extensions.AllRoutes() {
		slog.Debug("mounting extension route", "method", route.Method, "pattern", route.Pattern)
		r.Method(route.Method, route.Pattern, route.Handler)
	}

	// Serve embedded static frontend
	staticFS, err := vibes.StaticFS()
	if err != nil {
		return nil, fmt.Errorf("load embedded static FS: %w", err)
	}
	fileServer := http.FileServer(staticFS)
	r.Handle("/static/*", http.StripPrefix("/static/", fileServer))
	r.Get("/", serveStaticFile(staticFS, "index.html", "text/html; charset=utf-8"))
	r.Get("/index.html", serveStaticFile(staticFS, "index.html", "text/html; charset=utf-8"))
	r.Get("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		profile, err := database.GetAgentProfile()
		if err != nil || profile.AvatarURL == "" {
			serveStaticFile(staticFS, "manifest.json", "application/manifest+json")(w, r)
			return
		}
		version := strconv.FormatInt(profile.Version, 10)
		icons := []map[string]string{
			{"src": "/pwa/avatar/192.png?v=" + version, "sizes": "192x192", "type": "image/png", "purpose": "any maskable"},
			{"src": "/pwa/avatar/512.png?v=" + version, "sizes": "512x512", "type": "image/png", "purpose": "any maskable"},
		}
		w.Header().Set("Content-Type", "application/manifest+json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "Vibes", "short_name": "Vibes", "description": "Slack-like interface for coding agents", "start_url": "/", "display": "standalone", "display_override": []string{"window-controls-overlay"}, "background_color": "#000000", "theme_color": "#1d9bf0", "color_scheme": "dark light", "icons": icons})
	})
	r.Get("/pwa/avatar/{size}.png", func(w http.ResponseWriter, r *http.Request) {
		profile, err := database.GetAgentProfile()
		if err != nil || profile.AvatarURL == "" {
			http.NotFound(w, r)
			return
		}
		size := chi.URLParam(r, "size")
		if size != "192" && size != "512" {
			http.NotFound(w, r)
			return
		}
		pixels, err := decodePNGDataURL(profile.AvatarURL)
		if err != nil {
			http.Error(w, "invalid avatar", http.StatusUnprocessableEntity)
			return
		}
		data, err := resizePNG(pixels, size)
		if err != nil {
			http.Error(w, "invalid avatar image", http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(data)
	})
	r.Get("/icon-192.png", serveStaticFile(staticFS, "icon-192.png", "image/png"))
	r.Get("/icon-512.png", serveStaticFile(staticFS, "icon-512.png", "image/png"))
	r.Get("/apple-touch-icon-180x180.png", serveStaticFile(staticFS, "apple-touch-icon-180x180.png", "image/png"))
	r.Get("/apple-touch-icon-167x167.png", serveStaticFile(staticFS, "apple-touch-icon-167x167.png", "image/png"))
	r.Get("/apple-touch-icon-152x152.png", serveStaticFile(staticFS, "apple-touch-icon-152x152.png", "image/png"))
	r.Get("/apple-touch-icon.png", serveStaticFile(staticFS, "apple-touch-icon.png", "image/png"))
	r.Get("/favicon.ico", serveStaticFile(staticFS, "favicon.ico", "image/x-icon"))

	// Avatars
	r.Get("/avatar/{kind}", func(w http.ResponseWriter, r *http.Request) {
		kind := chi.URLParam(r, "kind")
		if kind == "agent" {
			serveStaticFile(staticFS, "icon-192.png", "image/png")(w, r)
		} else {
			http.NotFound(w, r)
		}
	})

	app.Router = r
	return app, nil
}

// Run starts the HTTP server and blocks until the context is cancelled.
func (app *App) Run(ctx context.Context) error {
	if err := app.DB.MarkActiveTurnsInterrupted(); err != nil {
		return fmt.Errorf("mark interrupted turns: %w", err)
	}
	if err := app.initializeAgents(ctx); err != nil {
		return err
	}
	defer app.shutdownAgents()
	app.forwardAgentEvents(ctx, app.Turns)

	// Initialize extensions
	if err := app.Extensions.InitAll(ctx); err != nil {
		return fmt.Errorf("init extensions: %w", err)
	}
	defer app.Extensions.ShutdownAll(context.Background())
	defer app.DB.Close()

	addr := fmt.Sprintf("%s:%d", app.Config.Host, app.Config.Port)
	server := &http.Server{
		Addr:    addr,
		Handler: app.Router,
	}

	// Graceful shutdown
	go func() {
		<-ctx.Done()
		slog.Info("shutting down server")
		server.Shutdown(context.Background())
	}()

	slog.Info("listening", "addr", addr)
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (app *App) initializeAgents(ctx context.Context) error {
	for _, id := range app.Agents.List() {
		p, err := app.Agents.Get(id)
		if err != nil {
			slog.Warn("agent not found in registry", "id", id, "error", err)
			continue
		}
		// Isolated backends may have a separate control provider for model discovery.
		if app.ThreadAgents.IsIsolated(id) && id != "pi" {
			continue
		}
		initCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = p.Initialize(initCtx)
		cancel()
		if err != nil {
			// Log but don't fail - server should start even if agent init fails.
			// This allows API/UI tests to run in CI without a working agent.
			app.Agents.MarkProviderError(id, "initialization_failed", err.Error())
			slog.Warn("agent initialization failed (server will start without it)",
				"id", id, "error", err)
			continue
		}
	}
	return nil
}

func (app *App) shutdownAgents() {
	app.ThreadAgents.Shutdown(context.Background())
	for _, id := range app.Agents.List() {
		p, err := app.Agents.Get(id)
		if err != nil {
			continue
		}
		if err := p.Shutdown(context.Background()); err != nil {
			slog.Warn("agent shutdown error", "id", id, "error", err)
		}
	}
}

func (app *App) persistTurnEvent(event agent.Event) (sse.Event, error) {
	data, ok := event.Data.(map[string]interface{})
	if !ok {
		return sse.Event{}, fmt.Errorf("turn event data is not an object")
	}
	sessionID, _ := data["session_id"].(string)
	turnID, _ := data["turn_id"].(string)
	backendID, _ := data["backend_id"].(string)
	threadID, _ := data["thread_id"].(int64)
	generation, _ := data["thread_backend_generation"].(int)
	if sessionID == "" || turnID == "" || backendID == "" || threadID <= 0 || generation <= 0 {
		return sse.Event{}, fmt.Errorf("turn event scope is incomplete")
	}
	stored, err := app.DB.StoreTurnEvent(sessionID, threadID, turnID, backendID, generation, "agent_"+event.Type, data)
	if err != nil {
		return sse.Event{}, err
	}
	return sse.Event{ID: stored.Sequence, Type: stored.Type, Data: data}, nil
}

func (app *App) forwardAgentEvents(ctx context.Context, turnMgr *routes.TurnManager) {
	go func() {
		for {
			select {
			case event, ok := <-app.ThreadAgents.Events():
				if !ok {
					return
				}
				if data, ok := event.Data.(map[string]interface{}); ok {
					turnID, _ := data["turn_id"].(string)
					if turnID != "" {
						text, _ := data["text"].(string)
						mode, _ := data["mode"].(string)
						switch value := data["value"].(type) {
						case map[string]interface{}:
							if nested, ok := value["text"].(string); ok {
								text = nested
							}
							if nested, ok := value["mode"].(string); ok {
								mode = nested
							}
						case map[string]string:
							if nested := value["text"]; nested != "" {
								text = nested
							}
							if nested := value["mode"]; nested != "" {
								mode = nested
							}
						}
						turnMgr.Update(turnID, strings.TrimPrefix(event.Type, "agent_"), text, mode)
					}
				}
				persisted, err := app.persistTurnEvent(event)
				if err != nil {
					slog.Error("persist turn event", "error", err, "type", event.Type)
					continue
				}
				app.SSE.Broadcast(persisted)
			case <-ctx.Done():
				return
			}
		}
	}()
	for _, id := range app.Agents.List() {
		p, err := app.Agents.Get(id)
		if err != nil {
			continue
		}
		controlOnly := app.ThreadAgents.IsIsolated(id)
		go func(provider agent.Provider) {
			for {
				select {
				case event, ok := <-provider.Events():
					if !ok {
						return
					}
					if controlOnly {
						continue // Registry metadata must not overwrite session UI state.
					}
					app.SSE.Broadcast(sse.Event{
						Type: "agent_" + event.Type,
						Data: event.Data,
					})
				case <-ctx.Done():
					return
				}
			}
		}(p)
	}
}

func decodePNGDataURL(value string) ([]byte, error) {
	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(value, prefix) {
		return nil, fmt.Errorf("avatar is not a PNG data URL")
	}
	return base64.StdEncoding.DecodeString(strings.TrimPrefix(value, prefix))
}

func resizePNG(data []byte, size string) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	width, err := strconv.Atoi(size)
	if err != nil {
		return nil, err
	}
	out := image.NewRGBA(image.Rect(0, 0, width, width))
	bounds := src.Bounds()
	for y := 0; y < width; y++ {
		sy := bounds.Min.Y + y*bounds.Dy()/width
		for x := 0; x < width; x++ {
			sx := bounds.Min.X + x*bounds.Dx()/width
			out.Set(x, y, src.At(sx, sy))
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, out); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

func corsMiddleware(next http.Handler) http.Handler {
	allowOrigin := os.Getenv("VIBES_CORS_ALLOW_ORIGIN")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowOrigin != "" {
			origin := r.Header.Get("Origin")
			if allowOrigin == "*" || origin == allowOrigin {
				if origin != "" {
					w.Header().Set("Access-Control-Allow-Origin", origin)
				} else {
					w.Header().Set("Access-Control-Allow-Origin", allowOrigin)
				}
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Token")
			}
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// optionalAPITokenMiddleware protects mutating and sensitive endpoints when
// VIBES_API_TOKEN is configured. Default remains open for local development.
func optionalAPITokenMiddleware(next http.Handler) http.Handler {
	requiredToken := os.Getenv("VIBES_API_TOKEN")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requiredToken == "" {
			next.ServeHTTP(w, r)
			return
		}

		path := r.URL.Path
		mutatingMethod := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch || r.Method == http.MethodDelete

		// Protect all mutating routes, plus selected sensitive read routes.
		// Keep read-only media/timeline endpoints public so UI asset rendering doesn't break
		// when API token auth is enabled.
		sensitiveReadPath := strings.HasPrefix(path, "/workspace") ||
			strings.HasPrefix(path, "/terminal/ws") ||
			strings.HasPrefix(path, "/debug/pprof")

		if !mutatingMethod && !sensitiveReadPath {
			next.ServeHTTP(w, r)
			return
		}

		token := r.Header.Get("X-API-Token")
		if token == "" {
			auth := r.Header.Get("Authorization")
			if strings.HasPrefix(auth, "Bearer ") {
				token = strings.TrimPrefix(auth, "Bearer ")
			}
		}
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if token != requiredToken {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}

		next.ServeHTTP(w, r)
	})
}

func firstRunRequired() bool {
	value := os.Getenv("VIBES_SKIP_FIRST_RUN")
	return value != "1" && value != "true"
}

func pprofAuthHandler(h http.Handler) http.Handler {
	return optionalAPITokenMiddleware(h)
}

// serveStaticFile returns a handler that serves a single file from the embedded FS.
func serveStaticFile(fs http.FileSystem, name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f, err := fs.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()

		stat, err := f.Stat()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		http.ServeContent(w, r, name, stat.ModTime(), f)
	}
}

func agentEnvironment() map[string]string {
	agentEnv := map[string]string{}
	for _, key := range []string{
		"GITHUB_TOKEN", "GH_COPILOT_TOKEN", "GITHUB_COPILOT_TOKEN",
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CODEX_API_KEY",
		"XDG_DATA_HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR",
		"NODE_OPTIONS", "npm_config_prefix",
	} {
		if v := os.Getenv(key); v != "" {
			agentEnv[key] = v
		}
	}
	return agentEnv
}

func appendVibesMCPServer(servers []acp.MCPServer, cfg *config.Config) []acp.MCPServer {
	if cfg == nil || !cfg.VibesMCPEnabled || !cfg.VibesMCPAutoInjectACP {
		return servers
	}
	command := strings.TrimSpace(cfg.VibesMCPCommand)
	args := []string{"mcp", "--stdio"}
	if command == "" {
		if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
			command = exe
		} else {
			command = "vibes"
		}
	} else {
		parts := splitCommand(command)
		if len(parts) > 0 {
			command = parts[0]
			args = parts[1:]
		}
	}
	servers = append(servers, acp.MCPServer{
		Type:    "stdio",
		Name:    "vibes",
		Command: command,
		Args:    args,
	})
	return servers
}

func commandDetected(command string) (bool, string) {
	parts := splitCommand(command)
	if len(parts) == 0 {
		return false, "not configured"
	}
	if _, err := exec.LookPath(parts[0]); err != nil {
		return false, err.Error()
	}
	return true, ""
}

func registerACPBackend(registry *agent.Registry, threadAgents *agent.ThreadManager, id, label, command string, enabled bool, workDir string, env map[string]string, debug bool, mcpServers []acp.MCPServer, fsReadTextEnabled bool, fsReadTextMaxBytes int64, fsWriteTextEnabled bool, fsWriteRoot string, fsWriteTextMaxBytes int64, fsWriteAllowOverwrite bool) {
	detected, detectErr := commandDetected(command)
	descriptor := agent.ProviderDescriptor{
		ID:           id,
		Label:        label,
		Family:       id,
		Transport:    "acp",
		Command:      command,
		Configured:   enabled,
		Detected:     detected,
		Available:    enabled && detected,
		Status:       "unavailable",
		Error:        detectErr,
		Capabilities: agent.ACPCapabilities(),
	}
	if !enabled {
		descriptor.Status = "disabled"
		descriptor.Error = "disabled by config"
		registry.AddDescriptor(descriptor)
		return
	}
	if !detected {
		descriptor.Status = "missing_binary"
		registry.AddDescriptor(descriptor)
		return
	}
	parts := splitCommand(command)
	makeProvider := func() agent.Provider {
		return acp.New(acp.Config{
			ID:                    id,
			Command:               parts[0],
			Args:                  parts[1:],
			WorkDir:               workDir,
			Env:                   env,
			Debug:                 debug,
			MCPServers:            mcpServers,
			FSReadTextEnabled:     fsReadTextEnabled,
			FSRoot:                workDir,
			FSReadTextMaxBytes:    fsReadTextMaxBytes,
			FSWriteTextEnabled:    fsWriteTextEnabled,
			FSWriteRoot:           fsWriteRoot,
			FSWriteTextMaxBytes:   fsWriteTextMaxBytes,
			FSWriteAllowOverwrite: fsWriteAllowOverwrite,
		})
	}
	threadAgents.Register(id, func(context.Context) (agent.Provider, error) { return makeProvider(), nil })
	registry.RegisterWithDescriptor(id, makeProvider(), descriptor)
}

func registerPiBackend(registry *agent.Registry, threadAgents *agent.ThreadManager, cfg *config.Config, workDir string) {
	piCmd := cfg.PiAgent
	if piCmd == "" {
		piCmd = "pi"
	}
	enabled := cfg.PiEnabled
	detected, detectErr := commandDetected(piCmd)
	descriptor := agent.ProviderDescriptor{
		ID:           "pi",
		Label:        "Pi",
		Family:       "pi",
		Transport:    "pi-rpc",
		Command:      piCmd,
		Configured:   enabled,
		Detected:     detected,
		Available:    enabled && detected,
		Status:       "unavailable",
		Error:        detectErr,
		Capabilities: agent.PiCapabilities(),
	}
	if !enabled {
		descriptor.Status = "disabled"
		descriptor.Error = "disabled by config"
		registry.AddDescriptor(descriptor)
		return
	}
	if !detected {
		descriptor.Status = "missing_binary"
		registry.AddDescriptor(descriptor)
		return
	}
	parts := splitCommand(piCmd)
	makeProvider := func() agent.Provider {
		return pi.New(pi.Config{Command: parts[0], Args: parts[1:], WorkDir: workDir})
	}
	threadAgents.Register("pi", func(context.Context) (agent.Provider, error) { return makeProvider(), nil })
	registry.RegisterWithDescriptor("pi", makeProvider(), descriptor)
}

// splitCommand splits a command string by spaces (simple, no quotes).
func splitCommand(cmd string) []string {
	var parts []string
	var current string
	for _, c := range cmd {
		if c == ' ' {
			if current != "" {
				parts = append(parts, current)
				current = ""
			}
		} else {
			current += string(c)
		}
	}
	if current != "" {
		parts = append(parts, current)
	}
	return parts
}

// workspaceDir returns the workspace directory (cwd or VIBES_WORKSPACE).
func workspaceDir() string {
	if ws := os.Getenv("VIBES_WORKSPACE"); ws != "" {
		return ws
	}
	dir, _ := os.Getwd()
	return dir
}
