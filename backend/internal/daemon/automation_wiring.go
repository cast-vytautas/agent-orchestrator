package daemon

import (
	"context"
	"log/slog"

	automationobserver "github.com/aoagents/agent-orchestrator/backend/internal/observe/automations"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	automationsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/automation"
)

// startAutomations returns before repairing crash-interrupted durable state so
// slow runtime teardown cannot hold the listener-critical startup path. The
// worker keeps reconciliation before the observer's immediate dispatch tick,
// and its completion channel preserves lifecycle shutdown draining.
func startAutomations(ctx context.Context, store automationsvc.Store, sessions automationsvc.SessionSpawner, telemetry ports.EventSink, logger *slog.Logger) (*automationsvc.Service, <-chan struct{}) {
	service := automationsvc.New(automationsvc.Deps{Store: store, Spawner: sessions, Telemetry: telemetry})
	observer := automationobserver.New(service, automationobserver.Config{Logger: logger, Trigger: service.Kicks()})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer sentryobs.RecoverBackground()
		if err := service.Reconcile(ctx); err != nil {
			logger.Warn("automation startup reconciliation completed with errors", "err", err)
		}
		<-observer.Start(ctx)
	}()
	return service, done
}
