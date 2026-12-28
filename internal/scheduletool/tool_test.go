package scheduletool

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"tgbot/internal/store"
)

func TestScheduleToolLifecycle(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	woke := 0
	ranID := ""
	socket, stop, err := Start(context.Background(), st, "UTC", func() { woke++ }, func(ctx context.Context, id string) (store.ScheduledRun, error) {
		ranID = id
		run, _, err := st.TriggerScheduledTaskNow(ctx, id, 42, "run-manual", "")
		return run, err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	t.Setenv(SocketEnvironment, socket)

	var out bytes.Buffer
	if err := Execute([]string{"create", "--kind", "agent", "--name", "Audit", "--every", "1h", "--model", "fast", "--precheck", "echo diff", "--silent-if-empty", "--remember-last-run", "--prompt", "check"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "created") || woke != 1 {
		t.Fatalf("create out=%q woke=%d", out.String(), woke)
	}
	tasks, err := st.ListScheduledTasks(context.Background())
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v, err=%v", tasks, err)
	}
	task := tasks[0]
	if task.Model != "fast" || task.PrecheckCmd != "echo diff" || !task.SilentIfEmpty || !task.IsolatedSession || !task.RememberLastRun {
		t.Fatalf("unexpected task options: %+v", task)
	}

	out.Reset()
	if err := Execute([]string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), task.ID) {
		t.Fatalf("list missing %s: %q", task.ID, out.String())
	}

	out.Reset()
	if err := Execute([]string{"run", task.ID}, &out); err != nil {
		t.Fatal(err)
	}
	if ranID != task.ID || !strings.Contains(out.String(), "run-manual") {
		t.Fatalf("run out=%q ranID=%q", out.String(), ranID)
	}

	out.Reset()
	if err := Execute([]string{"pause", task.ID}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := Execute([]string{"resume", task.ID}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := Execute([]string{"delete", task.ID}, &out); err != nil {
		t.Fatal(err)
	}
}
