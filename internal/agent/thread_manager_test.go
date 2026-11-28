package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type generationStub struct {
	id     string
	status ProviderStatus
}

func (p *generationStub) ID() string                                  { return p.id }
func (p *generationStub) Initialize(context.Context) error            { p.status.State = "idle"; return nil }
func (p *generationStub) Prompt(context.Context, string, int64) error { return nil }
func (p *generationStub) Cancel() error                               { return nil }
func (p *generationStub) Events() <-chan Event                        { return make(chan Event) }
func (p *generationStub) Status() ProviderStatus                      { return p.status }
func (p *generationStub) Shutdown(context.Context) error              { p.status.State = "stopped"; return nil }

func TestThreadManagerIsolatesThreadsAndPreservesGeneration(t *testing.T) {
	manager := NewThreadManager()
	count := 0
	manager.Register("codex", func(context.Context) (Provider, error) {
		count++
		return &generationStub{id: fmt.Sprintf("codex-%d", count)}, nil
	})
	one, isolated, err := manager.Acquire(context.Background(), 41, "codex", 1)
	if err != nil || !isolated {
		t.Fatalf("acquire one: %v %v", one, err)
	}
	two, _, err := manager.Acquire(context.Background(), 42, "codex", 1)
	if err != nil {
		t.Fatal(err)
	}
	if one.Provider() == two.Provider() {
		t.Fatal("two threads share one provider/session")
	}
	one.Release()
	if again, _, err := manager.Acquire(context.Background(), 41, "codex", 1); err != nil || again.Provider() != one.Provider() {
		t.Fatalf("generation did not persist: %v", err)
	} else {
		again.Release()
	}
	two.Release()
	if count != 2 {
		t.Fatalf("created %d providers", count)
	}
	manager.Shutdown(context.Background())
}

func TestThreadManagerRejectsSecondTurnAndBusySwitch(t *testing.T) {
	manager := NewThreadManager()
	manager.Register("codex", func(context.Context) (Provider, error) { return &generationStub{id: "codex"}, nil })
	lease, _, err := manager.Acquire(context.Background(), 41, "codex", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.Acquire(context.Background(), 41, "codex", 1); !errors.Is(err, ErrThreadBusy) {
		t.Fatalf("second turn: %v", err)
	}
	if _, _, err := manager.Acquire(context.Background(), 41, "codex", 2); !errors.Is(err, ErrThreadBusy) {
		t.Fatalf("generation switch: %v", err)
	}
	lease.Release()
	next, _, err := manager.Acquire(context.Background(), 41, "codex", 2)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Release()
	if lease.Provider() == next.Provider() {
		t.Fatal("generation switch reused provider")
	}
}

func TestThreadManagerLeavesUnknownBackendsGlobal(t *testing.T) {
	manager := NewThreadManager()
	lease, isolated, err := manager.Acquire(context.Background(), 7, "pi", 1)
	if err != nil || lease != nil || isolated {
		t.Fatalf("global backend claimed: %v %v %v", lease, isolated, err)
	}
}

func TestThreadReservationRejectsConcurrentClaim(t *testing.T) {
	manager := NewThreadManager()
	manager.Register("codex", func(context.Context) (Provider, error) { return &generationStub{id: "codex"}, nil })
	reserve, isolated, err := manager.Reserve(17, "codex", 1)
	if err != nil || !isolated {
		t.Fatalf("reserve=%v %v", reserve, err)
	}
	if _, _, err := manager.Reserve(17, "codex", 1); !errors.Is(err, ErrThreadBusy) {
		t.Fatalf("second reserve=%v", err)
	}
	reserve.Release()
	reserve, _, err = manager.Reserve(17, "codex", 1)
	if err != nil {
		t.Fatal(err)
	}
	lease, isolated, err := manager.AcquireReserved(context.Background(), reserve)
	if err != nil || !isolated {
		t.Fatalf("acquire reserved=%v %v", lease, err)
	}
	lease.Release()
}

func TestThreadSnapshotIncludesOwnedGeneration(t *testing.T) {
	m := NewThreadManager()
	m.Register("codex", func(context.Context) (Provider, error) {
		return &generationStub{id: "codex", status: ProviderStatus{State: "idle", Model: "m"}}, nil
	})
	lease, _, err := m.Acquire(context.Background(), 73, "codex", 4)
	if err != nil {
		t.Fatal(err)
	}
	rows := m.Snapshot()
	if len(rows) != 1 || rows[0].ThreadID != 73 || rows[0].BackendID != "codex" || rows[0].Generation != 4 || !rows[0].Busy {
		t.Fatalf("snapshot=%#v", rows)
	}
	lease.Release()
	rows = m.Snapshot()
	if len(rows) != 1 || rows[0].Busy {
		t.Fatalf("released=%#v", rows)
	}
}

type blockedInitProvider struct {
	generationStub
	initialized chan struct{}
}

func (p *blockedInitProvider) Initialize(ctx context.Context) error {
	<-ctx.Done()
	close(p.initialized)
	return ctx.Err()
}
func (p *blockedInitProvider) Shutdown(context.Context) error { return nil }

func TestThreadManagerInitializationTimeoutIsBounded(t *testing.T) {
	m := NewThreadManager()
	p := &blockedInitProvider{initialized: make(chan struct{})}
	m.Register("codex", func(context.Context) (Provider, error) { return p, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := m.Acquire(ctx, 9, "codex", 1)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("timeout was not bounded")
	}
	select {
	case <-p.initialized:
	default:
		t.Fatal("initialize was not cancelled")
	}
	if _, _, _, ok := m.Get(9); ok {
		t.Fatal("failed provider retained")
	}
}

func TestConcurrentInitializationIsAllowedAcrossThreads(t *testing.T) {
	m := NewThreadManager()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	m.Register("codex", func(context.Context) (Provider, error) {
		entered <- struct{}{}
		<-release
		return &generationStub{id: "codex"}, nil
	})
	results := make(chan error, 2)
	for _, id := range []int64{1, 2} {
		go func(id int64) {
			reservation, isolated, err := m.Reserve(id, "codex", 1)
			if err != nil {
				results <- err
				return
			}
			lease, _, err := m.AcquireReserved(context.Background(), reservation)
			if err == nil && isolated {
				lease.Release()
			}
			results <- err
		}(id)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first factory not entered")
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("second initialization was serialized")
	}
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}
