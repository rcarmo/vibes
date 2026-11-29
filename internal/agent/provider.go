package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// ErrCancelled is returned by providers when a turn is cancelled by the user.
var ErrCancelled = errors.New("agent turn cancelled")

// Event represents a streaming event from an agent.
type Event struct {
	Type string      // "draft", "thought", "plan", "status", "response", "permission", "error"
	Data interface{} // Event-specific payload
}

// Provider is the interface all agent backends implement.
type Provider interface {
	// ID returns the provider identifier (e.g., "copilot", "codex", "claude", "pi").
	ID() string

	// Initialize starts the agent subprocess and performs handshake.
	Initialize(ctx context.Context) error

	// Prompt sends a user message and returns when the turn is complete.
	// Streaming events are sent on the Events channel.
	Prompt(ctx context.Context, message string, threadID int64) error

	// Cancel aborts the current prompt.
	Cancel() error

	// Events returns the channel for streaming events.
	Events() <-chan Event

	// Status returns the current agent status.
	Status() ProviderStatus

	// Shutdown stops the agent subprocess.
	Shutdown(ctx context.Context) error
}

// ProviderStatus represents the agent's current state.
type ProviderStatus struct {
	State         string                 // "idle", "busy", "error", "stopped"
	Model         string                 // current model name
	ContextPct    float64                // fraction of the window in use; may exceed 1
	ContextTokens int64                  // reported input tokens, when known
	ContextWindow int64                  // model limit in tokens, when known
	ThreadID      int64                  `json:"thread_id,omitempty"`
	BackendID     string                 `json:"backend_id,omitempty"`
	Generation    int                    `json:"generation,omitempty"`
	Busy          bool                   `json:"busy,omitempty"`
	TurnID        string                 `json:"turn_id,omitempty"`
	SessionID     string                 `json:"session_id,omitempty"`
	LastStatus    map[string]interface{} `json:"last_status,omitempty"`
}

// ProviderCapabilities describes optional backend features. The frontend uses
// this to hide unsupported controls rather than assuming feature parity.
type ProviderCapabilities struct {
	StreamingDrafts    bool     `json:"streaming_drafts"`
	StreamingThoughts  bool     `json:"streaming_thoughts"`
	ToolEvents         bool     `json:"tool_events"`
	PermissionRequests bool     `json:"permission_requests"`
	ModelList          bool     `json:"model_list"`
	ModelSwitch        bool     `json:"model_switch"`
	ThinkingLevels     []string `json:"thinking_levels,omitempty"`
	SessionReset       bool     `json:"session_reset"`
	SessionCompact     bool     `json:"session_compact"`
	SessionRename      bool     `json:"session_rename"`
	SessionStats       bool     `json:"session_stats"`
	MessageHistory     bool     `json:"message_history"`
	CommandsList       bool     `json:"commands_list"`
	Steering           bool     `json:"steering"`
	FollowUpQueue      bool     `json:"follow_up_queue"`
	WorkingDirectory   bool     `json:"working_directory"`
	ToolsMode          []string `json:"tools_mode,omitempty"`
	PromptImages       bool     `json:"prompt_images"`
	PromptAudio        bool     `json:"prompt_audio"`
	EmbeddedContext    bool     `json:"embedded_context"`
	MCPServers         bool     `json:"mcp_servers"`
	MCPHTTP            bool     `json:"mcp_http"`
	MCPSSE             bool     `json:"mcp_sse"`
	SessionList        bool     `json:"session_list"`
	SessionResume      bool     `json:"session_resume"`
	SessionClose       bool     `json:"session_close"`
	FSReadTextFile     bool     `json:"fs_read_text_file"`
	FSWriteTextFile    bool     `json:"fs_write_text_file"`
	TerminalServices   bool     `json:"terminal_services"`
}

// CapabilityProvider can be implemented by providers that refine their
// capabilities after runtime protocol negotiation.
type CapabilityProvider interface {
	Capabilities() ProviderCapabilities
}

// ProviderSessionMetadata is display-only session metadata returned by a
// provider after session setup. Frontend controls must still check explicit
// capabilities before enabling actions.
type ProviderSessionMetadata struct {
	Modes         []string                 `json:"modes,omitempty"`
	ConfigOptions []map[string]interface{} `json:"config_options,omitempty"`
	Commands      []map[string]interface{} `json:"commands,omitempty"`
	CurrentMode   string                   `json:"current_mode,omitempty"`
}

// SessionMetadataProvider can be implemented by providers that expose safe
// session/new result metadata for frontend display/discovery.
type SessionMetadataProvider interface {
	SessionMetadata() ProviderSessionMetadata
}

// ProviderDescriptor is the public identity, transport, availability and
// capability record for a backend.
type ProviderDescriptor struct {
	ID              string                  `json:"id"`
	Label           string                  `json:"label"`
	Family          string                  `json:"family"`
	Transport       string                  `json:"transport"`
	Command         string                  `json:"command,omitempty"`
	Configured      bool                    `json:"configured"`
	Detected        bool                    `json:"detected"`
	Available       bool                    `json:"available"`
	Ready           bool                    `json:"ready"`
	Active          bool                    `json:"active"`
	Status          string                  `json:"status"`
	Error           string                  `json:"error,omitempty"`
	Model           string                  `json:"model,omitempty"`
	Capabilities    ProviderCapabilities    `json:"capabilities"`
	SessionMetadata ProviderSessionMetadata `json:"session_metadata,omitempty"`
}

// Registry manages multiple agent providers and allows runtime switching.
type Registry struct {
	mu          sync.RWMutex
	providers   map[string]Provider
	descriptors map[string]ProviderDescriptor
	active      string
}

// NewRegistry creates an empty agent registry.
func NewRegistry() *Registry {
	return &Registry{
		providers:   make(map[string]Provider),
		descriptors: make(map[string]ProviderDescriptor),
	}
}

// Register adds a provider to the registry.
func (r *Registry) Register(id string, p Provider) {
	r.RegisterWithDescriptor(id, p, ProviderDescriptor{ID: id, Label: id, Family: id, Configured: true, Detected: true, Available: true})
}

// RegisterWithDescriptor adds a provider and its public descriptor.
func (r *Registry) RegisterWithDescriptor(id string, p Provider, descriptor ProviderDescriptor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	descriptor.ID = id
	descriptor.Available = true
	descriptor.Detected = true
	if descriptor.Label == "" {
		descriptor.Label = id
	}
	r.providers[id] = p
	r.descriptors[id] = descriptor
	if r.active == "" {
		r.active = id
	}
}

// AddDescriptor adds an unavailable/configured backend descriptor.
func (r *Registry) AddDescriptor(descriptor ProviderDescriptor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if descriptor.ID == "" {
		return
	}
	if descriptor.Label == "" {
		descriptor.Label = descriptor.ID
	}
	r.descriptors[descriptor.ID] = descriptor
}

// Get returns a provider by ID. Returns the active provider if id is "default".
func (r *Registry) Get(id string) (Provider, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if id == "default" {
		id = r.active
	}
	p, ok := r.providers[id]
	if !ok {
		return nil, fmt.Errorf("unknown agent provider: %s", id)
	}
	return p, nil
}

// SetActive changes the active (default) provider.
func (r *Registry) SetActive(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.providers[id]; !ok {
		return fmt.Errorf("unknown agent provider: %s", id)
	}
	if descriptor, ok := r.descriptors[id]; ok && !descriptor.Available {
		return fmt.Errorf("agent provider %s is not available", id)
	}
	r.active = id
	return nil
}

// MarkProviderError records a runtime provider failure in its descriptor.
func (r *Registry) MarkProviderError(id, status, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	descriptor, ok := r.descriptors[id]
	if !ok {
		descriptor = ProviderDescriptor{ID: id, Label: id}
	}
	if status == "" {
		status = "error"
	}
	descriptor.Status = status
	descriptor.Error = message
	descriptor.Ready = false
	descriptor.Available = false
	r.descriptors[id] = descriptor
}

// List returns all registered provider IDs.
func (r *Registry) List() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	ids := make([]string, 0, len(r.providers))
	for id := range r.providers {
		ids = append(ids, id)
	}
	return ids
}

// Descriptors returns all configured/detected backend descriptors, including
// unavailable backends.
func (r *Registry) Descriptors() []ProviderDescriptor {
	r.mu.RLock()
	defer r.mu.RUnlock()

	items := make([]ProviderDescriptor, 0, len(r.descriptors))
	for id, descriptor := range r.descriptors {
		items = append(items, r.refreshDescriptorLocked(id, descriptor))
	}
	return items
}

// Descriptor returns a single backend descriptor.
func (r *Registry) Descriptor(id string) (ProviderDescriptor, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	descriptor, ok := r.descriptors[id]
	if !ok {
		return ProviderDescriptor{}, false
	}
	return r.refreshDescriptorLocked(id, descriptor), true
}

func (r *Registry) refreshDescriptorLocked(id string, descriptor ProviderDescriptor) ProviderDescriptor {
	descriptor.Active = id == r.active
	if p, ok := r.providers[id]; ok && p != nil && descriptor.Available {
		status := p.Status()
		descriptor.Model = status.Model
		descriptor.Ready = status.State == "idle" || status.State == "busy"
		descriptor.Status = status.State
		if cp, ok := p.(CapabilityProvider); ok {
			descriptor.Capabilities = cp.Capabilities()
		}
		if smp, ok := p.(SessionMetadataProvider); ok {
			descriptor.SessionMetadata = smp.SessionMetadata()
		}
	} else if descriptor.Status == "" {
		descriptor.Status = "unavailable"
	}
	return descriptor
}

// Active returns the current active provider ID.
func (r *Registry) Active() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.active
}
