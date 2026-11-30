// Package pi implements the Pi native RPC provider for Vibes.
//
// Pi's `--mode rpc` protocol uses newline-delimited JSON over stdio.
// This provides richer features than ACP: streaming drafts, thinking traces,
// tool execution events, live model/thinking control, and mid-turn steering.
package pi

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rcarmo/vibes/internal/agent"
)

//go:embed open_file_extension.ts
var openFileExtension []byte

//go:embed plan_extension.ts
var planExtension []byte

// Config configures a Pi RPC provider.
type Config struct {
	Command string   // pi binary path
	Args    []string // arguments (e.g., ["--mode", "rpc", "--no-session"])
	WorkDir string   // working directory
	Env     map[string]string
}

// Provider implements agent.Provider for Pi's native RPC protocol.
type Provider struct {
	cfg          Config
	cmd          *exec.Cmd
	extensionDir string
	stdin        io.WriteCloser
	stdout       io.Reader
	events       chan agent.Event

	mu     sync.RWMutex
	status agent.ProviderStatus
	cancel context.CancelFunc
	nextID atomic.Int64

	draftMu   sync.Mutex
	draftText strings.Builder

	turnMu        sync.Mutex
	turnDone      chan error
	turnCancelled bool
	turnError     error

	pendingMu sync.Mutex
	pending   map[string]chan map[string]interface{}
}

// New creates a new Pi RPC provider.
func New(cfg Config) *Provider {
	return &Provider{
		cfg:     cfg,
		events:  make(chan agent.Event, 256),
		status:  agent.ProviderStatus{State: "stopped"},
		pending: make(map[string]chan map[string]interface{}),
	}
}

func (p *Provider) SetEnvironment(env map[string]string) {
	if p.cfg.Env == nil {
		p.cfg.Env = map[string]string{}
	}
	for key, value := range env {
		p.cfg.Env[key] = value
	}
}

func (p *Provider) ID() string                 { return "pi" }
func (p *Provider) Events() <-chan agent.Event { return p.events }

func (p *Provider) Status() agent.ProviderStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.status
}

func (p *Provider) setStatus(s agent.ProviderStatus) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status = s
}

func (p *Provider) updateStatus(mut func(*agent.ProviderStatus)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mut(&p.status)
}

func (p *Provider) requestID() string {
	return strconv.FormatInt(p.nextID.Add(1), 10)
}

func (p *Provider) completeTurn(err error) {
	p.turnMu.Lock()
	done := p.turnDone
	if err == nil && p.turnCancelled {
		err = agent.ErrCancelled
	}
	p.turnDone = nil
	p.turnCancelled = false
	p.turnError = nil
	p.turnMu.Unlock()
	if done == nil {
		return
	}
	select {
	case done <- err:
	default:
	}
}

// Initialize spawns the Pi subprocess and waits for readiness.
func (p *Provider) Initialize(ctx context.Context) error {
	extensionPath, err := materializePiExtensions(openFileExtension, planExtension)
	if err != nil {
		return err
	}
	args := []string{"--mode", "rpc", "--no-session"}
	for _, path := range extensionPath {
		args = append(args, "-e", path)
	}
	args = append(args, p.cfg.Args...)

	slog.Info("spawning Pi RPC agent",
		"command", p.cfg.Command,
		"args", strings.Join(args, " "),
	)

	cmd := exec.Command(p.cfg.Command, args...)
	cmd.Env = append(os.Environ(), "VIBES_PI_TOOLS_URL="+os.Getenv("VIBES_PI_TOOLS_URL"))
	for key, value := range p.cfg.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if p.cfg.WorkDir != "" {
		cmd.Dir = p.cfg.WorkDir
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("pi stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pi stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("pi stderr: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("pi start: %w", err)
	}

	p.cmd = cmd
	if len(extensionPath) > 0 {
		p.extensionDir = filepath.Dir(extensionPath[0])
	}
	p.stdin = stdin
	p.stdout = stdout

	// Start stream readers
	go p.readEvents()
	go p.readStderr(stderr)

	p.setStatus(agent.ProviderStatus{State: "idle", Model: "pi"})
	ready, err := p.request(ctx, map[string]interface{}{"type": "get_state"})
	if err != nil {
		_ = p.Shutdown(context.Background())
		return fmt.Errorf("pi readiness: %w", err)
	}
	if success, ok := ready["success"].(bool); ok && !success {
		_ = p.Shutdown(context.Background())
		return fmt.Errorf("pi readiness failed: %v", ready["error"])
	}
	if data, ok := ready["data"]; ok {
		p.updateStatusFromState(data)
	}
	slog.Info("Pi RPC agent started", "pid", cmd.Process.Pid)
	return nil
}

// Prompt sends a user message via Pi RPC.
func materializePiExtensions(extensions ...[]byte) ([]string, error) {
	base := os.Getenv("PROJECT_TMP_ROOT")
	if base == "" {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "vibes-pi-extension-")
	if err != nil {
		return nil, fmt.Errorf("pi extension dir: %w", err)
	}
	paths := make([]string, 0, len(extensions))
	for i, extension := range extensions {
		path := filepath.Join(dir, fmt.Sprintf("extension-%d.ts", i))
		if err := os.WriteFile(path, extension, 0600); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("pi extension: %w", err)
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func (p *Provider) Prompt(ctx context.Context, message string, threadID int64) error {
	if p.stdin == nil {
		return fmt.Errorf("Pi RPC agent is not initialized")
	}

	p.updateStatus(func(s *agent.ProviderStatus) {
		s.State = "busy"
	})
	p.draftMu.Lock()
	p.draftText.Reset()
	p.draftMu.Unlock()

	done := make(chan error, 1)
	p.turnMu.Lock()
	p.turnDone = done
	p.turnCancelled = false
	p.turnError = nil
	p.turnMu.Unlock()

	cmd := map[string]interface{}{
		"id":      p.requestID(),
		"type":    "prompt",
		"message": message,
	}
	if err := p.send(cmd); err != nil {
		p.completeTurn(err)
		return err
	}

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = p.Cancel()
		return ctx.Err()
	}
}

// Cancel aborts the current Pi request.
func (p *Provider) Cancel() error {
	// Keep the turn leased until Pi reports agent_end. Mark cancellation before
	// sending abort so a fast agent_end cannot be mistaken for a normal reply.
	p.turnMu.Lock()
	defer p.turnMu.Unlock()
	if p.turnDone == nil || p.turnCancelled {
		return nil
	}
	if err := p.send(map[string]string{"id": p.requestID(), "type": "abort"}); err != nil {
		return err
	}
	p.turnCancelled = true
	return nil
}

// Shutdown stops the Pi subprocess.
func (p *Provider) Shutdown(ctx context.Context) error {
	p.setStatus(agent.ProviderStatus{State: "stopped"})
	if p.stdin != nil {
		p.stdin.Close()
	}
	if p.cmd != nil && p.cmd.Process != nil {
		p.cmd.Process.Kill()
		p.cmd.Wait()
	}
	if p.extensionDir != "" {
		_ = os.RemoveAll(p.extensionDir)
		p.extensionDir = ""
	}
	return nil
}

// send writes a JSON command to Pi's stdin.
func (p *Provider) send(cmd interface{}) error {
	data, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = p.stdin.Write(data)
	return err
}

func (p *Provider) request(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	if p.stdin == nil {
		return nil, fmt.Errorf("Pi RPC agent is not initialized")
	}
	id, _ := payload["id"].(string)
	if id == "" {
		id = p.requestID()
		payload["id"] = id
	}
	ch := make(chan map[string]interface{}, 1)
	p.pendingMu.Lock()
	p.pending[id] = ch
	p.pendingMu.Unlock()
	defer func() {
		p.pendingMu.Lock()
		delete(p.pending, id)
		p.pendingMu.Unlock()
	}()
	if err := p.send(payload); err != nil {
		return nil, err
	}
	select {
	case resp := <-ch:
		if success, ok := resp["success"].(bool); ok && !success {
			return resp, fmt.Errorf("pi command failed: %v", resp["error"])
		}
		return resp, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// readEvents reads NDJSON events from Pi's stdout and routes them.
func (p *Provider) readEvents() {
	scanner := bufio.NewScanner(p.stdout)
	// Pi events can occasionally include large payloads (tool output / blocks),
	// so keep a larger scanner ceiling to avoid silent token-too-long exits.
	scanner.Buffer(make([]byte, 1<<20), 16<<20) // 16 MB max token

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var event map[string]interface{}
		if err := json.Unmarshal(line, &event); err != nil {
			slog.Debug("Pi event decode failed", "error", err)
			continue
		}

		p.routeEvent(event)
	}

	if err := scanner.Err(); err != nil {
		slog.Warn("Pi event stream terminated", "error", err)
		p.events <- agent.Event{Type: "status", Data: map[string]string{"state": "error", "error": err.Error()}}
	}
}

func (p *Provider) readStderr(stderr io.Reader) {
	scanner := bufio.NewScanner(stderr)
	scanner.Buffer(make([]byte, 64<<10), 1<<20) // 1 MB line limit
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		slog.Debug("Pi stderr", "line", line)
	}
	if err := scanner.Err(); err != nil {
		slog.Debug("Pi stderr stream terminated", "error", err)
	}
}

// routeEvent classifies a Pi event and sends it to the events channel.
func (p *Provider) routeEvent(event map[string]interface{}) {
	eventType, _ := event["type"].(string)

	switch eventType {
	case "response":
		p.routeResponse(event)
		if command, _ := event["command"].(string); command == "compact" {
			return
		}

	case "agent_start":
		p.updateStatus(func(s *agent.ProviderStatus) { s.State = "busy" })
		p.events <- agent.Event{Type: "status", Data: map[string]string{"state": "active"}}

	case "agent_end":
		p.updateStatus(func(s *agent.ProviderStatus) { s.State = "idle" })
		p.turnMu.Lock()
		turnErr := p.turnError
		p.turnMu.Unlock()
		// Do not emit a raw provider "response" or premature "done" status here.
		// The route persists the accumulated draft and broadcasts the stored
		// interaction as agent_response after Prompt returns. Keeping the frontend
		// draft pane alive until that DB-backed response arrives avoids flicker and
		// duplicate/unpersisted reply artifacts.
		p.completeTurn(turnErr)

	case "message_start", "message_update", "message_end":
		p.routeMessageEvent(event)

	case "compaction_start":
		p.events <- agent.Event{Type: "status", Data: map[string]any{"type": "thinking", "title": "Compacting context"}}

	case "compaction_end":
		data := map[string]any{"type": "done", "title": "Compaction complete"}
		if aborted, _ := event["aborted"].(bool); aborted {
			data["type"], data["title"] = "cancelled", "Compaction cancelled"
		}
		if result, ok := event["result"].(map[string]interface{}); ok {
			if tokens, ok := numberAsFloat64(result["estimatedTokensAfter"]); ok {
				p.updateStatus(func(s *agent.ProviderStatus) {
					s.ContextTokens = int64(tokens)
					if s.ContextWindow > 0 {
						s.ContextPct = tokens / float64(s.ContextWindow)
					}
				})
				status := p.Status()
				data["context_pct"], data["context_tokens"], data["context_window"] = status.ContextPct, status.ContextTokens, status.ContextWindow
			}
		}
		p.events <- agent.Event{Type: "status", Data: data}

	case "tool_execution_start":
		toolName := firstString(event, "toolName", "tool_name")
		args, _ := event["args"].(map[string]interface{})
		command := firstString(args, "command", "cmd")
		title := toolName
		if command != "" {
			title += " " + command
		}
		p.events <- agent.Event{Type: "status", Data: map[string]any{"type": "tool_call", "title": title, "tool_call_id": event["toolCallId"], "raw_input": args}}
	case "tool_execution_update":
		toolName := firstString(event, "toolName", "tool_name")
		args, _ := event["args"].(map[string]interface{})
		if command := firstString(args, "command", "cmd"); command != "" {
			toolName += " " + command
		}
		p.events <- agent.Event{Type: "status", Data: map[string]any{"type": "tool_call_update", "title": toolName, "tool_call_id": event["toolCallId"], "partial_result": event["partialResult"]}}
	case "tool_execution_end":
		p.events <- agent.Event{Type: "status", Data: map[string]any{"type": "tool_result", "title": firstString(event, "toolName", "tool_name"), "tool_call_id": event["toolCallId"], "result": event["result"], "is_error": event["isError"], "duration_ms": event["durationMs"]}}
	case "turn_end":
		if message, ok := event["message"].(map[string]interface{}); ok && message["stopReason"] == "error" {
			messageErr := firstString(message, "errorMessage")
			if messageErr == "" {
				messageErr = "Agent request failed"
			}
			p.turnMu.Lock()
			p.turnError = fmt.Errorf("%s", messageErr)
			p.turnMu.Unlock()
			p.events <- agent.Event{Type: "error", Data: map[string]any{"error": messageErr}}
			return
		}
		p.events <- agent.Event{Type: "status", Data: event}
	case "turn_start":
		p.events <- agent.Event{Type: "status", Data: event}
	case "tool_call", "tool_result", "queue_update", "auto_retry_start", "auto_retry_end", "session":
		p.events <- agent.Event{Type: "status", Data: event}

	case "extension_ui_request":
		p.events <- agent.Event{Type: "permission", Data: event}

	case "error", "backend_exited":
		p.updateStatus(func(s *agent.ProviderStatus) { s.State = "error" })
		err := fmt.Errorf("pi error: %v", event)
		p.events <- agent.Event{Type: "error", Data: event}
		p.completeTurn(err)

	default:
		// Unknown events are still useful for diagnostics and future Pi protocol additions.
		p.events <- agent.Event{Type: "status", Data: event}
	}
}

func (p *Provider) routeMessageEvent(event map[string]interface{}) {
	outerType, _ := event["type"].(string)
	if outerType == "message_end" {
		if message, ok := event["message"].(map[string]interface{}); ok {
			if usage, ok := message["usage"].(map[string]interface{}); ok {
				p.recordContextUsage(usage)
			}
		}
	}
	payload, _ := event["assistantMessageEvent"].(map[string]interface{})
	if payload == nil {
		payload, _ = event["message"].(map[string]interface{})
	}
	if payload == nil {
		payload = event
	}

	deltaType := firstString(payload, "type", "kind", "event")
	text := firstString(payload, "delta", "content", "text")
	if text == "" {
		text = firstNestedString(payload, []string{"text", "value"}, []string{"content", "text"}, []string{"delta", "text"})
	}
	if text == "" {
		return
	}

	isThought := strings.Contains(deltaType, "thinking") || strings.Contains(deltaType, "thought")
	_, hasDelta := payload["delta"]
	isDelta := hasDelta || strings.Contains(deltaType, "delta")
	isFinalSnapshot := outerType == "message_end" || strings.Contains(deltaType, "message_end")

	if isThought {
		mode := "append"
		if !isDelta {
			mode = "replace"
		}
		p.events <- agent.Event{Type: "thought", Data: map[string]string{"text": text, "mode": mode}}
		return
	}
	if !(strings.Contains(deltaType, "text") || strings.Contains(deltaType, "message") || deltaType == "") {
		return
	}

	p.draftMu.Lock()
	current := p.draftText.String()
	mode := "append"
	shouldEmit := true
	if isDelta {
		p.draftText.WriteString(text)
	} else if current == "" {
		p.draftText.WriteString(text)
		mode = "replace"
	} else if isFinalSnapshot {
		// Pi may send the complete assistant message at message_end after
		// already streaming text_delta chunks. Do not append that snapshot.
		if text != current {
			p.draftText.Reset()
			p.draftText.WriteString(text)
			mode = "replace"
		} else {
			shouldEmit = false
		}
	} else {
		// Treat non-delta content/text updates as snapshots, not chunks.
		p.draftText.Reset()
		p.draftText.WriteString(text)
		mode = "replace"
	}
	p.draftMu.Unlock()

	if shouldEmit {
		p.events <- agent.Event{Type: "draft", Data: map[string]string{"text": text, "mode": mode}}
	}
}

func (p *Provider) notifyPendingResponse(event map[string]interface{}) {
	id := responseID(event["id"])
	if id == "" {
		return
	}
	p.pendingMu.Lock()
	ch := p.pending[id]
	p.pendingMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- event:
	default:
	}
}

func responseID(value interface{}) string {
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

func (p *Provider) routeResponse(event map[string]interface{}) {
	defer p.notifyPendingResponse(event)
	if success, ok := event["success"].(bool); ok && !success {
		p.updateStatus(func(s *agent.ProviderStatus) { s.State = "error" })
		err := fmt.Errorf("pi command failed: %v", event["error"])
		p.events <- agent.Event{Type: "error", Data: event}
		p.completeTurn(err)
		return
	}

	command, _ := event["command"].(string)
	switch command {
	case "set_model":
		model := modelLabelFromState(event["data"])
		if model != "" {
			p.updateStatusFromState(event["data"])
			event["model"] = model
		}
	case "set_thinking_level":
		if level := thinkingLevelFromState(event["data"]); level != "" {
			event["thinking_level"] = level
			event["supports_thinking"] = true
		}
	case "get_state":
		p.updateStatusFromState(event["data"])
		if model := modelLabelFromState(event["data"]); model != "" {
			event["model"] = model
		}
		if level := thinkingLevelFromState(event["data"]); level != "" {
			event["thinking_level"] = level
			event["supports_thinking"] = true
		}
		if pct, ok := contextPctFromState(event["data"]); ok {
			event["context_pct"] = pct
		}
	}

	p.events <- agent.Event{Type: "status", Data: event}
}

func (p *Provider) updateStatusFromState(data interface{}) {
	state, ok := data.(map[string]interface{})
	if !ok {
		return
	}
	p.updateStatus(func(s *agent.ProviderStatus) {
		if label := modelLabelFromState(state); label != "" {
			if label != s.Model {
				s.ContextTokens, s.ContextWindow, s.ContextPct = 0, 0, 0
			}
			s.Model = label
			model := state
			if nested, ok := state["model"].(map[string]interface{}); ok {
				model = nested
			}
			if window, ok := numberAsFloat64(model["contextWindow"]); ok && window >= 1 && window < 1<<53 {
				s.ContextWindow = int64(window)
			}
		}
		if pct, ok := numericContextPct(state); ok {
			s.ContextPct = pct
			if s.ContextWindow > 0 {
				s.ContextTokens = int64(pct * float64(s.ContextWindow))
			}
		}
	})
}

func modelLabelFromState(data interface{}) string {
	state, ok := data.(map[string]interface{})
	if !ok {
		return ""
	}
	if label := firstString(state, "model_label", "modelLabel"); label != "" {
		return label
	}
	provider := firstString(state, "provider", "providerId", "provider_id")
	modelID := firstString(state, "id", "modelId", "model_id", "name")
	if provider != "" || modelID != "" {
		return strings.Trim(strings.Trim(provider+"/"+modelID, "/"), " ")
	}
	if label := firstString(state, "model"); label != "" {
		return label
	}
	if model, ok := state["model"].(map[string]interface{}); ok {
		provider := firstString(model, "provider", "providerId", "provider_id")
		modelID := firstString(model, "id", "modelId", "model_id", "name")
		return strings.Trim(strings.Trim(provider+"/"+modelID, "/"), " ")
	}
	return ""
}

func thinkingLevelFromState(data interface{}) string {
	state, ok := data.(map[string]interface{})
	if !ok {
		return ""
	}
	if level := firstString(state, "thinking_level", "thinkingLevel", "level", "thinking", "reasoning_effort"); level != "" {
		return level
	}
	if thinking, ok := state["thinking"].(map[string]interface{}); ok {
		return firstString(thinking, "level", "effort", "id", "name")
	}
	return ""
}

func contextPctFromState(data interface{}) (float64, bool) {
	state, ok := data.(map[string]interface{})
	if !ok {
		return 0, false
	}
	return numericContextPct(state)
}

func firstString(m map[string]interface{}, keys ...string) string {
	for _, key := range keys {
		if value, ok := m[key].(string); ok {
			return value
		}
	}
	return ""
}

func firstNestedString(m map[string]interface{}, paths ...[]string) string {
	for _, path := range paths {
		var current interface{} = m
		for _, key := range path {
			next, ok := current.(map[string]interface{})
			if !ok {
				current = nil
				break
			}
			current = next[key]
		}
		if value, ok := current.(string); ok && value != "" {
			return value
		}
	}
	return ""
}

// CollectedDraft returns streamed assistant text accumulated during the last turn.
func (p *Provider) CollectedDraft() string {
	p.draftMu.Lock()
	defer p.draftMu.Unlock()
	return p.draftText.String()
}

func (p *Provider) recordContextUsage(usage map[string]interface{}) {
	used, ok := numberAsFloat64(usage["input"])
	if !ok {
		used, ok = numberAsFloat64(usage["prompt_tokens"])
	}
	if !ok {
		used, ok = numberAsFloat64(usage["tokens"])
	}
	if !ok || !(used >= 0 && used < 1<<53) {
		return
	}
	var snapshot agent.ProviderStatus
	p.updateStatus(func(s *agent.ProviderStatus) {
		if s.ContextWindow > 0 {
			s.ContextTokens = int64(used)
			s.ContextPct = used / float64(s.ContextWindow)
		}
		snapshot = *s
	})
	if snapshot.ContextWindow > 0 {
		p.events <- agent.Event{Type: "session_update", Data: map[string]any{
			"context_pct": snapshot.ContextPct, "context_tokens": snapshot.ContextTokens, "context_window": snapshot.ContextWindow,
		}}
	}
}

func numberAsFloat64(value interface{}) (float64, bool) {
	switch n := value.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		v, err := n.Float64()
		return v, err == nil
	}
	return 0, false
}

func numericContextPct(state map[string]interface{}) (float64, bool) {
	for _, key := range []string{"contextPct", "contextPercent", "contextPercentage"} {
		if value, ok := state[key].(float64); ok {
			if value > 1 {
				value /= 100
			}
			return value, true
		}
	}
	if context, ok := state["context"].(map[string]interface{}); ok {
		if used, okUsed := numberAsFloat64(context["used"]); okUsed {
			if total, okTotal := numberAsFloat64(context["total"]); okTotal && total > 0 {
				return used / total, true
			}
		}
		for _, key := range []string{"pct", "percent", "percentage", "usage"} {
			if value, ok := context[key].(float64); ok {
				if value > 1 {
					value /= 100
				}
				return value, true
			}
		}
	}
	return 0, false
}

// Steer sends a mid-turn steering message.
func (p *Provider) Steer(message string) error {
	return p.send(map[string]string{"id": p.requestID(), "type": "steer", "message": message})
}

// AvailableModels returns Pi's current model catalog when the RPC backend supports it.
func (p *Provider) AvailableModels(ctx context.Context) ([]string, error) {
	resp, err := p.request(ctx, map[string]interface{}{"type": "get_available_models"})
	if err != nil {
		return nil, err
	}
	data, _ := resp["data"].(map[string]interface{})
	modelsRaw, _ := data["models"].([]interface{})
	models := make([]string, 0, len(modelsRaw))
	seen := map[string]bool{}
	for _, item := range modelsRaw {
		label := modelLabelFromState(item)
		if label == "" {
			if s, ok := item.(string); ok {
				label = strings.TrimSpace(s)
			}
		}
		if label == "" || seen[label] {
			continue
		}
		seen[label] = true
		models = append(models, label)
	}
	return models, nil
}

// SetModel changes the model live.
func (p *Provider) Compact(ctx context.Context) error {
	_, err := p.request(ctx, map[string]interface{}{"type": "compact"})
	return err
}

func (p *Provider) AbortCompaction() error {
	return p.send(map[string]interface{}{"id": p.requestID(), "type": "abort"})
}

func (p *Provider) SetModel(provider, modelID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := p.request(ctx, map[string]interface{}{
		"type":     "set_model",
		"provider": provider,
		"modelId":  modelID,
	})
	return err
}

// SetThinkingLevel changes the thinking level live.
func (p *Provider) SetThinkingLevel(level string) error {
	return p.send(map[string]interface{}{
		"id":    p.requestID(),
		"type":  "set_thinking_level",
		"level": level,
	})
}

// NewSession resets the Pi session.
func (p *Provider) NewSession() error {
	return p.send(map[string]string{"id": p.requestID(), "type": "new_session"})
}
