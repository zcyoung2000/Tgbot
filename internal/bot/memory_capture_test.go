package bot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutoMemoryCaptureHeuristicDeduplicatesAndSnapshots(t *testing.T) {
	t.Setenv("TGBOT_MEMORY_MODE", "heuristic")
	fixture := newMenuTestRuntime(t)
	rt := fixture.runtime
	ctx := context.Background()
	memPath := filepath.Join(rt.dataDir, "MEMORY.md")
	if err := os.WriteFile(memPath, []byte("# Memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rt.SetAutoMemory(ctx, true); err != nil {
		t.Fatal(err)
	}
	rt.maybeCaptureMemory(ctx, 42, "Please always reply concisely in Chinese.", "好的")
	rt.bgWg.Wait()

	data, err := os.ReadFile(memPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "reply concisely in Chinese") {
		t.Fatalf("expected captured preference in MEMORY.md, got %q", data)
	}
	// Duplicate call should not append again.
	rt.maybeCaptureMemory(ctx, 42, "Please always reply concisely in Chinese.", "好的")
	rt.bgWg.Wait()
	data2, _ := os.ReadFile(memPath)
	if strings.Count(string(data2), "reply concisely in Chinese") != 1 {
		t.Fatalf("duplicate fact appended: %q", data2)
	}
	revs, err := rt.store.ListProfileRevisions(ctx, "memory", 10)
	if err != nil || len(revs) != 1 {
		t.Fatalf("expected 1 snapshot revision before auto-memory edit, got %+v err=%v", revs, err)
	}
}
