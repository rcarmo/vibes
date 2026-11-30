package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

var ErrThreadBusy = errors.New("thread has an active turn")

const providerInitTimeout = 30 * time.Second
const providerInitShutdownTimeout = 5 * time.Second

// ProviderFactory starts a fresh provider for one thread generation.
type ProviderFactory func(ctx context.Context) (Provider, error)

type ProviderConfigurer func(Provider)

type TurnScope struct {
	SessionID  string
	TurnID     string
	ThreadID   int64
	BackendID  string
	Generation int
}

type threadGeneration struct {
	backendID     string
	generation    int
	provider      Provider
	cancel        context.CancelFunc
	busy          bool
	env           map[string]string
	retired       atomic.Bool
	emitMu        sync.Mutex
	currentTurnMu sync.Mutex
	currentTurn   *TurnScope
}

// ThreadReservation protects admission and provider creation for one thread.
type ThreadReservation struct {
	manager    *ThreadManager
	thread     int64
	backendID  string
	generation int
	env        map[string]string
	once       sync.Once
}

func (r *ThreadReservation) Release() {
	r.once.Do(func() {
		r.manager.mu.Lock()
		if r.manager.reservations[r.thread] == r {
			delete(r.manager.reservations, r.thread)
		}
		r.manager.mu.Unlock()
	})
}

// ThreadLease owns a single admitted turn and releases the thread on completion.
type ThreadLease struct {
	manager *ThreadManager
	thread  int64
	entry   *threadGeneration
	once    sync.Once
}

func (l *ThreadLease) Release() {
	l.once.Do(func() {
		l.manager.mu.Lock()
		if current := l.manager.threads[l.thread]; current == l.entry {
			current.busy = false
		}
		l.manager.mu.Unlock()
	})
}

func (l *ThreadLease) Provider() Provider { return l.entry.provider }

func (l *ThreadLease) SetTurnScope(scope TurnScope) {
	l.entry.currentTurnMu.Lock()
	l.entry.currentTurn = &scope
	l.entry.currentTurnMu.Unlock()
}

func (l *ThreadLease) ClearTurnScope() {
	// Keep the last admitted scope until the next turn replaces it. Providers
	// can emit final cancellation/session events after Prompt returns; retiring
	// the scope here makes those events unrouteable and loses durable status.
}

// ThreadManager owns provider processes for ACP backends that need one session
// per thread generation. Legacy/global providers remain in Registry unchanged.
type ThreadManager struct {
	mu           sync.Mutex
	factories    map[string]ProviderFactory
	configurers  map[string]ProviderConfigurer
	threads      map[int64]*threadGeneration
	reservations map[int64]*ThreadReservation
	events       chan Event
}

func NewThreadManager() *ThreadManager {
	return &ThreadManager{
		factories:    make(map[string]ProviderFactory),
		configurers:  make(map[string]ProviderConfigurer),
		threads:      make(map[int64]*threadGeneration),
		reservations: make(map[int64]*ThreadReservation),
		events:       make(chan Event, 256),
	}
}

func (m *ThreadManager) Register(backendID string, factory ProviderFactory) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.factories[backendID] = factory
}

// ConfigureProvider applies host-owned callbacks to each thread process after
// creation and before initialization. ACP permission and audit mediators are
// intentionally attached through this hook instead of to the registry's
// descriptor-only provider placeholder.
func (m *ThreadManager) ConfigureProvider(backendID string, configure ProviderConfigurer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.configurers[backendID] = configure
}

func (m *ThreadManager) IsIsolated(backendID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.factories[backendID]
	return ok
}

func (m *ThreadManager) Busy(threadID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.threads[threadID]
	return m.reservations[threadID] != nil || (entry != nil && entry.busy)
}

// Reserve excludes a second admission while the request performs durable
// storage or provider initialization. Provider creation happens outside the
// manager lock so independent threads remain concurrent.
func (m *ThreadManager) Reserve(threadID int64, backendID string, generation int) (*ThreadReservation, bool, error) {
	return m.ReserveWithEnvironment(threadID, backendID, generation, nil)
}

func (m *ThreadManager) ReserveWithEnvironment(threadID int64, backendID string, generation int, env map[string]string) (*ThreadReservation, bool, error) {
	if threadID <= 0 {
		return nil, false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.factories[backendID]; !ok {
		return nil, false, nil
	}
	if m.reservations[threadID] != nil || m.threads[threadID] != nil && m.threads[threadID].busy {
		return nil, true, ErrThreadBusy
	}
	reservation := &ThreadReservation{manager: m, thread: threadID, backendID: backendID, generation: generation, env: env}
	m.reservations[threadID] = reservation
	return reservation, true, nil
}

func (m *ThreadManager) Acquire(ctx context.Context, threadID int64, backendID string, generation int) (*ThreadLease, bool, error) {
	reservation, isolated, err := m.Reserve(threadID, backendID, generation)
	if err != nil || !isolated {
		return nil, isolated, err
	}
	return m.AcquireReserved(ctx, reservation)
}

func (m *ThreadManager) AcquireReserved(ctx context.Context, reservation *ThreadReservation) (*ThreadLease, bool, error) {
	if reservation == nil {
		return nil, false, fmt.Errorf("thread reservation is required")
	}
	threadID, backendID, generation := reservation.thread, reservation.backendID, reservation.generation
	m.mu.Lock()
	if m.reservations[threadID] != reservation {
		m.mu.Unlock()
		return nil, true, fmt.Errorf("thread reservation is stale")
	}
	factory := m.factories[backendID]
	configure := m.configurers[backendID]
	entry := m.threads[threadID]
	if entry != nil && entry.busy {
		m.mu.Unlock()
		return nil, true, ErrThreadBusy
	}
	if entry != nil && entry.backendID == backendID && entry.generation == generation && environmentsEqual(entry.env, reservation.env) {
		if setter, ok := entry.provider.(interface{ SetEnvironment(map[string]string) }); ok {
			setter.SetEnvironment(reservation.env)
		}
		entry.busy = true
		delete(m.reservations, threadID)
		lease := &ThreadLease{manager: m, thread: threadID, entry: entry}
		m.mu.Unlock()
		return lease, true, nil
	}
	m.mu.Unlock()

	provider, err := factory(ctx)
	if err != nil {
		reservation.Release()
		return nil, true, err
	}
	if configure != nil {
		configure(provider)
	}
	if setter, ok := provider.(interface{ SetEnvironment(map[string]string) }); ok {
		setter.SetEnvironment(reservation.env)
	}
	child, cancel := context.WithCancel(context.Background())
	if err := initializeProvider(ctx, provider); err != nil {
		cancel()
		reservation.Release()
		return nil, true, err
	}

	newEntry := &threadGeneration{backendID: backendID, generation: generation, provider: provider, cancel: cancel, busy: true, env: cloneEnvironment(reservation.env)}
	m.mu.Lock()
	if m.reservations[threadID] != reservation {
		m.mu.Unlock()
		cancel()
		_ = provider.Shutdown(context.Background())
		reservation.Release()
		return nil, true, fmt.Errorf("thread reservation is stale")
	}
	old := m.threads[threadID]
	if old != nil {
		old.emitMu.Lock()
		old.retired.Store(true)
		old.emitMu.Unlock()
	}
	m.threads[threadID] = newEntry
	delete(m.reservations, threadID)
	go m.forward(child, threadID, backendID, generation, provider)
	m.mu.Unlock()
	if old != nil {
		old.cancel()
		_ = old.provider.Shutdown(context.Background())
	}
	return &ThreadLease{manager: m, thread: threadID, entry: newEntry}, true, nil
}

func initializeProvider(ctx context.Context, provider Provider) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, providerInitTimeout)
		defer cancel()
	}
	result := make(chan error, 1)
	go func() { result <- provider.Initialize(ctx) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		shutdownDone := make(chan error, 1)
		go func() { shutdownDone <- provider.Shutdown(context.Background()) }()
		select {
		case <-result:
		case <-time.After(providerInitShutdownTimeout):
			return fmt.Errorf("provider initialization did not stop: %w", ctx.Err())
		}
		<-shutdownDone
		return ctx.Err()
	}
}

func (m *ThreadManager) Events() <-chan Event { return m.events }

func (m *ThreadManager) forward(ctx context.Context, threadID int64, backendID string, generation int, provider Provider) {
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-provider.Events():
			if !ok {
				return
			}
			data, ok := event.Data.(map[string]interface{})
			if !ok {
				data = map[string]interface{}{"value": event.Data}
			} else {
				copy := make(map[string]interface{}, len(data)+3)
				for k, v := range data {
					copy[k] = v
				}
				data = copy
			}
			data["thread_id"] = threadID
			data["backend_id"] = backendID
			data["thread_backend_generation"] = generation
			entry := m.entryForForward(threadID, provider, backendID, generation)
			if entry == nil || entry.retired.Load() {
				return
			}
			entry.emitMu.Lock()
			if entry.retired.Load() {
				entry.emitMu.Unlock()
				return
			}
			entry.currentTurnMu.Lock()
			turn := entry.currentTurn
			entry.currentTurnMu.Unlock()
			if turn != nil {
				data["session_id"], data["turn_id"] = turn.SessionID, turn.TurnID
			}
			select {
			case m.events <- Event{Type: event.Type, Data: data}:
			case <-ctx.Done():
				entry.emitMu.Unlock()
				return
			}
			entry.emitMu.Unlock()
		}
	}
}

func (m *ThreadManager) entryForForward(threadID int64, provider Provider, backendID string, generation int) *threadGeneration {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.threads[threadID]
	if entry == nil || entry.provider != provider || entry.backendID != backendID || entry.generation != generation {
		return nil
	}
	return entry
}

func (m *ThreadManager) Get(threadID int64) (Provider, string, int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.threads[threadID]
	if entry == nil {
		return nil, "", 0, false
	}
	return entry.provider, entry.backendID, entry.generation, true
}

// Compact runs a Pi-compatible compaction command while owning the idle thread.
func (m *ThreadManager) Compact(threadID int64, scope TurnScope, run func(Provider) error) error {
	m.mu.Lock()
	entry := m.threads[threadID]
	if entry == nil {
		m.mu.Unlock()
		return fmt.Errorf("thread %d not found", threadID)
	}
	if entry.busy {
		m.mu.Unlock()
		return ErrThreadBusy
	}
	entry.busy = true
	scope.BackendID = entry.backendID
	scope.Generation = entry.generation
	entry.currentTurnMu.Lock()
	entry.currentTurn = &scope
	entry.currentTurnMu.Unlock()
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.threads[threadID] == entry {
			entry.busy = false
		}
		m.mu.Unlock()
	}()
	return run(entry.provider)
}

func (m *ThreadManager) CancelCompaction(threadID int64) error {
	m.mu.Lock()
	entry := m.threads[threadID]
	m.mu.Unlock()
	if entry == nil {
		return nil
	}
	if provider, ok := entry.provider.(interface{ AbortCompaction() error }); ok {
		return provider.AbortCompaction()
	}
	return entry.provider.Cancel()
}

func (m *ThreadManager) Cancel(threadID int64) error {
	provider, _, _, ok := m.Get(threadID)
	if !ok {
		m.mu.Lock()
		delete(m.reservations, threadID)
		m.mu.Unlock()
		return nil
	}
	return provider.Cancel()
}

func cloneEnvironment(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	result := make(map[string]string, len(env))
	for key, value := range env {
		result[key] = value
	}
	return result
}
func environmentsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func (m *ThreadManager) Snapshot() []ProviderStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]ProviderStatus, 0, len(m.threads))
	for threadID, entry := range m.threads {
		status := entry.provider.Status()
		if status.Model == "" {
			status.Model = entry.backendID
		}
		status.ThreadID = threadID
		status.Generation = entry.generation
		status.BackendID = entry.backendID
		status.Busy = entry.busy
		entry.currentTurnMu.Lock()
		if scope := entry.currentTurn; scope != nil {
			status.SessionID, status.TurnID = scope.SessionID, scope.TurnID
		}
		entry.currentTurnMu.Unlock()
		result = append(result, status)
	}
	return result
}

func (m *ThreadManager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	entries := m.threads
	m.threads = make(map[int64]*threadGeneration)
	m.reservations = make(map[int64]*ThreadReservation)
	m.mu.Unlock()
	for _, entry := range entries {
		entry.cancel()
		_ = entry.provider.Shutdown(ctx)
	}
}
