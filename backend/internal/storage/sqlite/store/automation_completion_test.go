package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestAutomationChatCompletionRequiresSuccessfulSettledWork(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		state                        domain.TurnState
		activity                     domain.ActivityState
		queued, openPR, orchestrator bool
		reportState                  domain.ReportState
		want                         bool
	}{
		{name: "reported needs input", state: domain.TurnStateCompleted, activity: domain.ActivityIdle, reportState: domain.ReportNeedsInput},
		{name: "reported stuck", state: domain.TurnStateCompleted, activity: domain.ActivityIdle, reportState: domain.ReportStuck},
		{name: "success", state: domain.TurnStateCompleted, activity: domain.ActivityIdle, want: true},
		{name: "running", state: domain.TurnStateRunning, activity: domain.ActivityIdle},
		{name: "failed", state: domain.TurnStateFailed, activity: domain.ActivityIdle},
		{name: "interrupted", state: domain.TurnStateInterrupted, activity: domain.ActivityIdle},
		{name: "recovered", state: domain.TurnStateRecovered, activity: domain.ActivityIdle},
		{name: "queued followup", state: domain.TurnStateCompleted, activity: domain.ActivityIdle, queued: true},
		{name: "open PR", state: domain.TurnStateCompleted, activity: domain.ActivityIdle, openPR: true},
		{name: "approval", state: domain.TurnStateCompleted, activity: domain.ActivityBlocked},
		{name: "waiting input", state: domain.TurnStateCompleted, activity: domain.ActivityWaitingInput},
		{name: "active", state: domain.TurnStateCompleted, activity: domain.ActivityActive},
		{name: "orchestrator", state: domain.TurnStateCompleted, activity: domain.ActivityIdle, orchestrator: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			session.Kind = domain.KindWorker
			if tc.orchestrator {
				// An orchestrator's turns live in its project's conversation.
				session.Kind = domain.KindOrchestrator
				var err error
				conversation, err = s.CreateConversation(ctx, "conversation-project", domain.ConversationScopeProject, session.ProjectID, session.ID, testNow)
				if err != nil {
					t.Fatal(err)
				}
			}
			session.Activity.State = tc.activity
			if err := s.UpdateSession(ctx, session); err != nil {
				t.Fatal(err)
			}
			ready, err := s.AutomationSessionReadyToComplete(ctx, session.ID, testNow)
			if err != nil || ready {
				t.Fatalf("empty conversation ready=%v err=%v", ready, err)
			}
			if tc.state != domain.TurnStateCompleted {
				appendBranchPrompt(t, s, session, conversation, "generation-root", "previous", "Earlier work")
				if err := s.SettleTurnByID(ctx, "turn-previous", domain.TurnStateCompleted, "", testNow); err != nil {
					t.Fatal(err)
				}
			}
			appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "Do the scheduled work")
			if tc.state == domain.TurnStateRunning {
				if err := s.BindTurnToProvider(ctx, "turn-a", "provider-a", testNow); err != nil {
					t.Fatal(err)
				}
			} else if err := s.SettleTurnByID(ctx, "turn-a", tc.state, "", testNow); err != nil {
				t.Fatal(err)
			}
			if tc.reportState != "" {
				if _, err := s.CreateReport(ctx, domain.ReportRecord{ID: "blocked-report", SessionID: session.ID, ProjectID: session.ProjectID, State: tc.reportState, Note: "Need help", CreatedAt: testNow, AvailableAt: testNow, DeliveryState: domain.ReportPending, RepeatCount: 1}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.queued {
				appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "Followup")
			}
			if tc.openPR {
				if err := s.WriteSCMObservation(ctx, domain.PullRequest{URL: "https://github.com/o/r/pull/1", SessionID: session.ID, Number: 1, UpdatedAt: testNow}, nil, nil, nil, nil, ports.ReviewWritePreserve); err != nil {
					t.Fatal(err)
				}
			}
			ready, err = s.AutomationSessionReadyToComplete(ctx, session.ID, testNow.Add(time.Minute))
			if err != nil || ready != tc.want {
				t.Fatalf("ready=%v want=%v err=%v", ready, tc.want, err)
			}
		})
	}
}

func TestAutomationTerminalCompletionRequiresCurrentSettledDoneReport(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "scheduled")
	rec := sampleRecord("scheduled")
	rec.Kind, rec.Mode, rec.Activity.State = domain.KindWorker, domain.SessionModeTUI, domain.ActivityIdle
	session, err := s.CreateSession(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	now := session.CreatedAt.Add(time.Hour)
	check := func(at time.Time, want bool) {
		t.Helper()
		ready, err := s.AutomationSessionReadyToComplete(ctx, session.ID, at)
		if err != nil || ready != want {
			t.Fatalf("ready=%v want=%v err=%v", ready, want, err)
		}
	}
	check(now, false)
	report := domain.ReportRecord{ID: "done", DeliveryState: domain.ReportPending, SessionID: session.ID, ProjectID: session.ProjectID, State: domain.ReportDone, Note: "finished", CreatedAt: now, AvailableAt: now.Add(domain.ReportSettlementWindow), SettlementDeadline: now.Add(domain.ReportSettlementWindow), RepeatCount: 1}
	if _, err := s.CreateReport(ctx, report); err != nil {
		t.Fatal(err)
	}
	check(now, false)
	check(now.Add(domain.ReportSettlementWindow), true)
	session.Metadata.LatestUserPromptAt = now.Add(time.Minute)
	if err := s.UpdateSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	check(now.Add(time.Hour), false)
}

func TestCompletedDispatcherChildIsSelectedForLateCleanup(t *testing.T) {
	const unfinished = "Did not finish before the next scheduled run"
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "scheduled")
	now := time.Date(2026, time.December, 1, 15, 0, 0, 0, time.UTC)
	if _, err := s.CreateAutomation(ctx, domain.Automation{
		ID: "automation", ProjectID: "scheduled", DisplayName: "Dispatch", Prompt: "Delegate",
		Kind: domain.KindWorker, RRuleText: "FREQ=HOURLY", Timezone: "UTC", Enabled: true,
		NextRunAt: now.Add(time.Hour), CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	completedRunID := domain.AutomationRunID("completed-run")
	activeRunID := domain.AutomationRunID("active-run")
	for _, runID := range []domain.AutomationRunID{completedRunID, activeRunID} {
		if _, _, err := s.CreateAutomationRun(ctx, domain.AutomationRun{
			ID: runID, AutomationID: "automation", ScheduledFor: now.Add(-time.Hour),
			Status: domain.AutomationRunSpawning, AttemptCount: 1,
			CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}

	dispatcherRecord := sampleRecord("scheduled")
	dispatcherRecord.Kind = domain.KindWorker
	dispatcherRecord.Activity.State = domain.ActivityActive
	dispatcherRecord.AutomationRunID = &completedRunID
	dispatcherRecord.CreatedAt, dispatcherRecord.UpdatedAt = now.Add(-time.Hour), now
	dispatcher, err := s.CreateSession(ctx, dispatcherRecord)
	if err != nil {
		t.Fatal(err)
	}
	if applied, err := s.MarkAutomationRunRunning(ctx, completedRunID, dispatcher.ID, now.Add(-time.Hour)); err != nil || !applied {
		t.Fatalf("mark dispatcher running: applied=%v err=%v", applied, err)
	}
	if applied, err := s.CompleteAutomationRun(ctx, completedRunID, now); err != nil || !applied {
		t.Fatalf("complete dispatcher: applied=%v err=%v", applied, err)
	}

	newIdleChild := func() domain.SessionRecord {
		t.Helper()
		rec := sampleRecord("scheduled")
		rec.Kind = domain.KindWorker
		rec.Activity.State = domain.ActivityIdle
		rec.CreatedAt, rec.UpdatedAt = now.Add(-time.Minute), now
		child, err := s.CreateSession(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		return child
	}
	firstChild := newIdleChild()
	secondChild := newIdleChild()
	assertCandidates := func(stage string, want ...domain.SessionID) {
		t.Helper()
		ids, err := s.ListUnfinishedIdleAutomationWorkers(ctx, unfinished, now.Add(-30*time.Minute), 100)
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[domain.SessionID]bool, len(ids))
		for _, id := range ids {
			got[id] = true
		}
		if len(got) != len(want) || len(ids) != len(want) {
			t.Fatalf("%s candidates=%v, want %v", stage, ids, want)
		}
		for _, id := range want {
			if !got[id] {
				t.Fatalf("%s candidates=%v, missing %s", stage, ids, id)
			}
		}
	}

	// Manual idle workers have no ownership until the internal relation is saved.
	assertCandidates("unlinked")
	if err := s.SetSessionAutomationRun(ctx, firstChild.ID, completedRunID); err != nil {
		t.Fatal(err)
	}
	assertCandidates("first linked child", firstChild.ID)
	if err := s.SetSessionAutomationRun(ctx, secondChild.ID, completedRunID); err != nil {
		t.Fatal(err)
	}
	assertCandidates("multiple children", firstChild.ID, secondChild.ID)

	for _, runID := range []domain.AutomationRunID{completedRunID, activeRunID, ""} {
		if err := s.SetSessionAutomationRun(ctx, firstChild.ID, runID); err == nil {
			t.Fatalf("second assignment to %q succeeded; an existing relation must not be rewritten", runID)
		}
	}
	assertCandidates("duplicate assignments", firstChild.ID, secondChild.ID)
	for _, child := range []domain.SessionRecord{firstChild, secondChild} {
		stored, ok, err := s.GetSession(ctx, child.ID)
		if err != nil || !ok {
			t.Fatalf("read child %s: ok=%v err=%v", child.ID, ok, err)
		}
		if stored.AutomationRunID != nil {
			t.Fatalf("child %s primary run = %q, want nil", child.ID, *stored.AutomationRunID)
		}
	}
}

func TestUnfinishedIdleAutomationWorkersSelectsOnlyRecentFailedWorkers(t *testing.T) {
	const unfinished = "Did not finish before the next scheduled run"
	now := time.Date(2026, time.November, 8, 3, 30, 0, 0, time.UTC)

	for _, tc := range []struct {
		name          string
		mutate        func(*domain.SessionRecord)
		failure       string
		outcome       string
		detach        bool
		linkOther     bool
		wantCandidate bool
	}{
		{name: "eligible", wantCandidate: true},
		{name: "outside lookback", mutate: func(s *domain.SessionRecord) { s.UpdatedAt = now.Add(-31 * time.Minute) }},
		{name: "orchestrator", mutate: func(s *domain.SessionRecord) { s.Kind = domain.KindOrchestrator }},
		{name: "working", mutate: func(s *domain.SessionRecord) { s.Activity.State = domain.ActivityActive }},
		{name: "needs input", mutate: func(s *domain.SessionRecord) { s.Activity.State = domain.ActivityWaitingInput }},
		{name: "blocked", mutate: func(s *domain.SessionRecord) { s.Activity.State = domain.ActivityBlocked }},
		{name: "terminated", mutate: func(s *domain.SessionRecord) { s.IsTerminated = true }},
		{name: "different failure", failure: "Agent crashed"},
		{name: "run active", outcome: "running"},
		{name: "run completed", outcome: "completed", wantCandidate: true},
		{name: "session origin detached", detach: true},
		{name: "run session mismatch", linkOther: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestStore(t)
			seedProject(t, s, "scheduled")
			if _, err := s.CreateAutomation(ctx, domain.Automation{ID: "automation", ProjectID: "scheduled", DisplayName: "Hourly", Prompt: "Review", Kind: domain.KindWorker, RRuleText: "FREQ=HOURLY", Timezone: "UTC", Enabled: true, NextRunAt: now.Add(time.Hour), CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			runID := domain.AutomationRunID("run")
			if _, _, err := s.CreateAutomationRun(ctx, domain.AutomationRun{ID: runID, AutomationID: "automation", ScheduledFor: now.Add(-time.Hour), Status: domain.AutomationRunSpawning, AttemptCount: 1, CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			rec := sampleRecord("scheduled")
			rec.Kind, rec.Activity.State = domain.KindWorker, domain.ActivityIdle
			rec.CreatedAt, rec.UpdatedAt = now.Add(-time.Hour), now.Add(-time.Minute)
			if !tc.detach {
				rec.AutomationRunID = &runID
			}
			if tc.mutate != nil {
				tc.mutate(&rec)
			}
			session, err := s.CreateSession(ctx, rec)
			if err != nil {
				t.Fatal(err)
			}
			linkedSessionID := session.ID
			if tc.linkOther {
				other, err := s.CreateSession(ctx, sampleRecord("scheduled"))
				if err != nil {
					t.Fatal(err)
				}
				linkedSessionID = other.ID
			}
			if applied, err := s.MarkAutomationRunRunning(ctx, runID, linkedSessionID, now.Add(-50*time.Minute)); err != nil || !applied {
				t.Fatalf("mark run running: applied=%v err=%v", applied, err)
			}
			failure := tc.failure
			if failure == "" {
				failure = unfinished
			}
			switch tc.outcome {
			case "running":
			case "completed":
				if applied, err := s.CompleteAutomationRun(ctx, runID, now.Add(-time.Minute)); err != nil || !applied {
					t.Fatalf("complete run: applied=%v err=%v", applied, err)
				}
			default:
				if applied, err := s.FailAutomationRun(ctx, runID, failure, now.Add(-time.Minute)); err != nil || !applied {
					t.Fatalf("fail run: applied=%v err=%v", applied, err)
				}
			}

			ids, err := s.ListUnfinishedIdleAutomationWorkers(ctx, unfinished, now.Add(-30*time.Minute), 100)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantCandidate {
				if len(ids) != 1 || ids[0] != session.ID {
					t.Fatalf("candidates=%v, want %s", ids, session.ID)
				}
			} else if len(ids) != 0 {
				t.Fatalf("candidates=%v, want none", ids)
			}
		})
	}

	t.Run("newest first and limited", func(t *testing.T) {
		ctx := context.Background()
		s := newTestStore(t)
		seedProject(t, s, "scheduled")
		if _, err := s.CreateAutomation(ctx, domain.Automation{ID: "automation", ProjectID: "scheduled", DisplayName: "Hourly", Prompt: "Review", Kind: domain.KindWorker, RRuleText: "FREQ=HOURLY", Timezone: "UTC", Enabled: true, NextRunAt: now.Add(time.Hour), CreatedAt: now.Add(-200 * time.Hour), UpdatedAt: now.Add(-200 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		expected := make([]domain.SessionID, 0, 100)
		var oldest domain.SessionID
		for i := range 101 {
			runID := domain.AutomationRunID(fmt.Sprintf("run-%03d", i))
			if _, _, err := s.CreateAutomationRun(ctx, domain.AutomationRun{ID: runID, AutomationID: "automation", ScheduledFor: now.Add(-time.Duration(i+1) * time.Hour), Status: domain.AutomationRunSpawning, AttemptCount: 1, CreatedAt: now.Add(-time.Duration(i+1) * time.Hour), UpdatedAt: now.Add(-time.Duration(i+1) * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			rec := sampleRecord("scheduled")
			rec.Kind, rec.Activity.State = domain.KindWorker, domain.ActivityIdle
			rec.AutomationRunID = &runID
			rec.CreatedAt, rec.UpdatedAt = now.Add(-time.Duration(i+1)*time.Hour), now
			session, err := s.CreateSession(ctx, rec)
			if err != nil {
				t.Fatal(err)
			}
			if applied, err := s.MarkAutomationRunRunning(ctx, runID, session.ID, now.Add(-time.Duration(i+1)*time.Hour)); err != nil || !applied {
				t.Fatalf("mark run running: applied=%v err=%v", applied, err)
			}
			if applied, err := s.FailAutomationRun(ctx, runID, unfinished, now.Add(-time.Duration(i)*time.Minute)); err != nil || !applied {
				t.Fatalf("fail run: applied=%v err=%v", applied, err)
			}
			if i < 100 {
				expected = append(expected, session.ID)
			} else {
				oldest = session.ID
			}
		}

		ids, err := s.ListUnfinishedIdleAutomationWorkers(ctx, unfinished, now.Add(-30*time.Minute), 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != len(expected) {
			t.Fatalf("candidate count=%d, want %d", len(ids), len(expected))
		}
		for i := range expected {
			if ids[i] != expected[i] {
				t.Fatalf("candidate %d=%s, want %s", i, ids[i], expected[i])
			}
		}
		for _, id := range ids {
			if id == oldest {
				t.Fatalf("candidate limit included oldest session %s", oldest)
			}
		}
	})
}

func TestAutomationPendingCoalescingPreservesOtherDefinitionsAndActiveRuns(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "scheduled")
	now := time.Date(2026, 10, 27, 3, 30, 0, 0, time.UTC)
	for _, id := range []domain.AutomationID{"a", "b"} {
		if _, err := s.CreateAutomation(ctx, domain.Automation{ID: id, ProjectID: "scheduled", DisplayName: "Daily", Prompt: "Review", Kind: domain.KindWorker, RRuleText: "FREQ=DAILY", Timezone: "UTC", Enabled: true, NextRunAt: now.Add(24 * time.Hour), CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	for _, run := range []domain.AutomationRun{
		{ID: "active", AutomationID: "a", Status: domain.AutomationRunRunning, ScheduledFor: now.Add(-48 * time.Hour)},
		{ID: "old", AutomationID: "a", Status: domain.AutomationRunPending, ScheduledFor: now.Add(-24 * time.Hour)},
		{ID: "latest", AutomationID: "a", Status: domain.AutomationRunPending, ScheduledFor: now},
		{ID: "other", AutomationID: "b", Status: domain.AutomationRunPending, ScheduledFor: now.Add(-24 * time.Hour)},
	} {
		run.CreatedAt, run.UpdatedAt = now, now
		if _, _, err := s.CreateAutomationRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	claimed, ok, err := s.ClaimNextAutomationRun(ctx, now, now.Add(time.Minute))
	if err != nil || !ok || claimed.ID != "other" {
		t.Fatalf("claim=%+v ok=%v err=%v", claimed, ok, err)
	}
	for id, want := range map[domain.AutomationRunID]domain.AutomationRunStatus{"active": domain.AutomationRunRunning, "old": domain.AutomationRunFailed, "latest": domain.AutomationRunPending} {
		run, ok, err := s.GetAutomationRun(ctx, id)
		if err != nil || !ok || run.Status != want {
			t.Fatalf("%s=%+v err=%v", id, run, err)
		}
	}
}
