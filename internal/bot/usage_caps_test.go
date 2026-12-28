package bot

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/store"
)

func TestUsageCapsWarnAt80AndBlockUnattendedAt100(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	rt := fixture.runtime
	rt.globalUsageCaps = config.UsageCapsConfig{DailyUSD: 1.0, Stops: "unattended"}
	ctx := context.Background()

	// Seed 0.85 USD today -> 80% warning, not blocked.
	j1, _, err := rt.store.Enqueue(ctx, 901, 42, 1, "one")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rt.store.StartJobWithRecovery(ctx, j1.ID, "codex", "", "", nil)
	_ = rt.store.CompleteJob(ctx, j1.ID, "ok", nil, json.RawMessage(`{"InputTokens":10,"OutputTokens":5,"Cost":0.85}`), "completed", "", "", nil)

	st := rt.evaluateUsageCaps(ctx, time.Now().UTC())
	if !st.Warning || st.Blocked {
		t.Fatalf("expected warning at 0.85/1.0, got %+v", st)
	}

	// Add 0.20 USD -> 1.05 USD -> blocked for schedule/webhook, allowed for telegram.
	j2, _, err := rt.store.Enqueue(ctx, 902, 42, 2, "two")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rt.store.StartJobWithRecovery(ctx, j2.ID, "codex", "", "", nil)
	_ = rt.store.CompleteJob(ctx, j2.ID, "ok", nil, json.RawMessage(`{"InputTokens":10,"OutputTokens":5,"Cost":0.20}`), "completed", "", "", nil)

	if blocked, _ := rt.checkUsageCapBeforeTurn(ctx, store.Job{Source: "telegram"}); blocked {
		t.Fatal("interactive turn should not be blocked when stops=unattended")
	}
	if blocked, _ := rt.checkUsageCapBeforeTurn(ctx, store.Job{Source: "schedule"}); !blocked {
		t.Fatal("scheduled turn should be blocked at 100% cap")
	}
	rt.globalUsageCaps.Stops = "all"
	if blocked, _ := rt.checkUsageCapBeforeTurn(ctx, store.Job{Source: "telegram"}); !blocked {
		t.Fatal("interactive turn should be blocked when stops=all")
	}
}
