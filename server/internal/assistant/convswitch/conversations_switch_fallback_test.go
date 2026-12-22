package convswitch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type fallbackModelsHost struct {
	models.Host
	settings models.SettingsView
}

func (host *fallbackModelsHost) Settings(context.Context) models.SettingsView { return host.settings }

// Store reports no database: launcher discovery then takes the same empty-managed-launcher path as before.
func (host *fallbackModelsHost) Store() platform.Store          { return nil }
func (host *fallbackModelsHost) Lang(context.Context) i18n.Lang { return i18n.Lang("en") }
func (host *fallbackModelsHost) Logf(string, ...any)            {}

func TestLimitFallbackRechecksQueuedAgyToClaude(t *testing.T) {
	host := &fallbackModelsHost{}
	component := models.New(host)
	row := proto.Session{Launcher: "agy", TurnErrorKind: proto.TurnErrorUsageLimit}
	target := models.ConversationExecution{Machine: "server", Launcher: "claude"}
	for _, test := range []struct {
		saved []string
		want  bool
	}{
		{[]string{" claude "}, true},
		{[]string{"codex"}, false},
		{nil, false},
	} {
		host.settings = models.NewSettingsView("server", "", "", "agy", "", test.saved, false)
		allowed, known := component.LimitFallbackStillAllowed(t.Context(), models.ConversationExecution{Machine: "server", Launcher: "agy"}, target, row)
		if !known || allowed != test.want {
			t.Errorf("saved=%v: allowed=%t known=%t", test.saved, allowed, known)
		}
	}
}

// A usage-limit fallback's batch is due at its restore, or at its deadline while its forward switch waits in the busy
// queue; it is pending while its continuation is still to hand over, which no item state shows.
func TestLimitFallbackDueAndPending(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	item := func(outcome string) []ConversationSwitchItem {
		return []ConversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: outcome}}
	}
	fb := func(done, continued bool, restoreAt time.Time) *ConversationSwitchFallback {
		return &ConversationSwitchFallback{ResetsAt: now.Add(time.Hour), RestoreAt: restoreAt, Done: done, Continued: continued}
	}
	state := ConversationSwitchState{Batches: []ConversationSwitchBatch{
		{ID: "a", Items: item(Switched), Fallback: fb(false, true, now.Add(3*time.Hour))},
		{ID: "b", Items: item(Switched), Fallback: fb(false, true, now.Add(2*time.Hour))},
		{ID: "c", Items: item(Switched), Fallback: fb(true, true, now)},
		{ID: "d", Items: item(Switched)},
	}}
	if got := limitFallbackDue(state); !got.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("due: %v", got)
	}
	if limitFallbackPending(state) {
		t.Fatal("pending with every continuation handed over")
	}
	state.Batches[0].Fallback.Continued = false
	if !limitFallbackPending(state) {
		t.Fatal("a continuation still to hand over is not pending")
	}
	if got := limitFallbackDue(ConversationSwitchState{}); !got.IsZero() {
		t.Fatalf("due with no fallback: %v", got)
	}
}

func TestLimitFallbackBookkeeping(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	item := func(outcome string) []ConversationSwitchItem {
		return []ConversationSwitchItem{{Machine: "server", ConversationID: "main-chat", Outcome: outcome}}
	}
	fb := func(done, continued bool, restoreAt time.Time) *ConversationSwitchFallback {
		return &ConversationSwitchFallback{ResetsAt: now.Add(time.Hour), RestoreAt: restoreAt, Done: done, Continued: continued}
	}
	t.Run("blocked", func(t *testing.T) {
		var noFailedTurn time.Time
		open := ConversationSwitchState{Batches: []ConversationSwitchBatch{{ID: "a", Items: item(Switched), Fallback: fb(false, true, now.Add(time.Hour))}}}
		if open.LimitFallbackBlocked("server", "main-chat", now, noFailedTurn) == "" || open.LimitFallbackBlocked("server", "other", now, noFailedTurn) != "" {
			t.Fatal("an open fallback must block only its own conversation")
		}
		refused := ConversationSwitchState{Batches: []ConversationSwitchBatch{{ID: "a", Items: item(Refused), Fallback: fb(true, false, now)}}}
		if refused.LimitFallbackBlocked("server", "main-chat", now, noFailedTurn) == "" || refused.LimitFallbackBlocked("server", "main-chat", now.Add(2*time.Hour), noFailedTurn) != "" {
			t.Fatal("a refused fallback blocks until its limit resets")
		}
		restored := ConversationSwitchState{Batches: []ConversationSwitchBatch{{ID: "a", Items: item(Switched), Fallback: fb(true, true, now)}}}
		if why := restored.LimitFallbackBlocked("server", "main-chat", now, noFailedTurn); why != "" {
			t.Fatalf("a finished fallback blocks: %s", why)
		}
	})
	t.Run("gateway refusal blocks the same failed turn", func(t *testing.T) {
		failedAt := now.Add(-time.Minute)
		state := ConversationSwitchState{Batches: []ConversationSwitchBatch{{ID: "g", Items: item(Refused),
			Fallback: &ConversationSwitchFallback{Done: true, FailedTurnAt: failedAt}}}}
		if state.LimitFallbackBlocked("server", "main-chat", now.Add(time.Hour), failedAt) == "" {
			t.Fatal("the same failed turn can start another fallback after refusal")
		}
		if why := state.LimitFallbackBlocked("server", "main-chat", now, now); why != "" {
			t.Fatalf("the old refusal blocked a new failed turn: %s", why)
		}
	})
	t.Run("prune", func(t *testing.T) {
		old := now.Add(-limitFallbackKeep - time.Hour)
		state := ConversationSwitchState{Batches: []ConversationSwitchBatch{
			{ID: "old", CreatedAt: old, Items: item(Switched), Fallback: fb(true, true, old)},
			{ID: "old-back", RestoreOf: "old", CreatedAt: old, Items: item(Switched), FirstTurn: true},
			{ID: "waiting", CreatedAt: old, Items: item(Switched), Fallback: fb(true, true, old)},
			{ID: "waiting-back", RestoreOf: "waiting", CreatedAt: now, Items: item(Switching), FirstTurn: true},
			{ID: "new", CreatedAt: now, Items: item(Switched), Fallback: fb(true, true, now)},
			{ID: "asked", CreatedAt: old, Items: item(Switched)},
		}}
		if !state.PruneLimitFallbacks(now) {
			t.Fatal("nothing pruned")
		}
		var kept []string
		for _, b := range state.Batches {
			kept = append(kept, b.ID)
		}
		if got := strings.Join(kept, ","); got != "waiting,waiting-back,new,asked" {
			t.Fatalf("kept %s", got)
		}
	})
	t.Run("clean", func(t *testing.T) {
		if got := models.CleanLimitFallbacks([]string{" opus ", "", "kimi", "opus"}); strings.Join(got, ",") != "opus,kimi" {
			t.Fatalf("clean: %v", got)
		}
	})
}
