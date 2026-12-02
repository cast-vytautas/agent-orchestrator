package daemon

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

type startupReconcileStore struct {
	*sqlite.Store
	run         domain.AutomationRun
	session     domain.SessionRecord
	activeReads atomic.Int64
	tickStarted chan struct{}
	tickOnce    sync.Once
}

func (s *startupReconcileStore) ListActiveAutomationRuns(context.Context) ([]domain.AutomationRun, error) {
	s.activeReads.Add(1)
	return []domain.AutomationRun{s.run}, nil
}

func (s *startupReconcileStore) GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error) {
	return s.session, true, nil
}

func (s *startupReconcileStore) AutomationSessionReadyToComplete(context.Context, domain.SessionID, time.Time) (bool, error) {
	return true, nil
}

func (*startupReconcileStore) ListDueAutomations(context.Context, time.Time, int64) ([]domain.Automation, error) {
	return nil, nil
}

func (s *startupReconcileStore) ListUnfinishedIdleAutomationWorkers(context.Context, string, time.Time, int64) ([]domain.SessionID, error) {
	s.tickOnce.Do(func() { close(s.tickStarted) })
	return nil, nil
}

func (*startupReconcileStore) ClaimNextAutomationRun(context.Context, time.Time, time.Time) (domain.AutomationRun, bool, error) {
	return domain.AutomationRun{}, false, nil
}

type blockingKillSpawner struct {
	killStarted chan struct{}
	releaseKill <-chan struct{}
	startOnce   sync.Once
}

func (*blockingKillSpawner) Spawn(context.Context, ports.SpawnConfig) (domain.Session, int, int, error) {
	panic("unexpected automation spawn")
}

func (s *blockingKillSpawner) RequestKill(ctx context.Context, _ domain.SessionID) (sessionmanager.KillResult, error) {
	s.startOnce.Do(func() { close(s.killStarted) })
	select {
	case <-s.releaseKill:
		return sessionmanager.KillResult{}, context.DeadlineExceeded
	case <-ctx.Done():
		return sessionmanager.KillResult{}, ctx.Err()
	}
}

func TestStartAutomationsDoesNotDelayListenerOnReconciliation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sessionID := domain.SessionID("finished-worker")
	store := &startupReconcileStore{
		run: domain.AutomationRun{
			ID:        "run-1",
			SessionID: &sessionID,
			Status:    domain.AutomationRunRunning,
		},
		session: domain.SessionRecord{
			ID:       sessionID,
			Kind:     domain.KindWorker,
			Activity: domain.Activity{State: domain.ActivityIdle},
		},
		tickStarted: make(chan struct{}),
	}
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseKill := func() { releaseOnce.Do(func() { close(release) }) }
	spawner := &blockingKillSpawner{killStarted: make(chan struct{}), releaseKill: release}

	started := make(chan struct{})
	var done <-chan struct{}
	go func() {
		_, done = startAutomations(ctx, store, spawner, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(started)
	}()
	defer func() {
		releaseKill()
		cancel()
		select {
		case <-started:
			if done != nil {
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Error("automation worker did not stop")
				}
			}
		case <-time.After(2 * time.Second):
			t.Error("startup did not return after teardown was released")
		}
	}()

	select {
	case <-spawner.killStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("startup reconciliation did not reach the controlled teardown")
	}
	select {
	case <-started:
		// The caller can now start the HTTP listener while teardown continues.
	case <-time.After(2 * time.Second):
		t.Fatal("startAutomations is still blocked by automation teardown; the daemon listener cannot open")
	}
	if got := store.activeReads.Load(); got != 1 {
		t.Fatalf("automation scheduler passes before teardown completed = %d, want only the startup reconciliation", got)
	}

	releaseKill()
	select {
	case <-store.tickStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("automation observer did not start after reconciliation completed")
	}
}
