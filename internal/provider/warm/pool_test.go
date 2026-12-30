package warm

import (
	"sync"
	"testing"
	"time"
)

type testProcess struct {
	mu      sync.Mutex
	stopped bool
}

func (p *testProcess) Stop() {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
}

func (p *testProcess) Alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.stopped
}

func (p *testProcess) isStopped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped
}

func TestPoolExpiresIdleProcess(t *testing.T) {
	pool := NewPool(2)
	owner := new(int)
	process := &testProcess{}
	pool.PutFor(owner, process, 20*time.Millisecond)
	deadline := time.Now().Add(time.Second)
	for pool.Size() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if pool.Size() != 0 || !process.isStopped() {
		t.Fatalf("expired process state: size=%d stopped=%v", pool.Size(), process.isStopped())
	}
}

func TestSharedBudgetEvictsLeastRecentlyUsedAcrossOwners(t *testing.T) {
	pool := NewPool(2)
	codex := new(int)
	pi := new(int)
	claude := new(int)
	codexProcess := &testProcess{}
	piProcess := &testProcess{}
	claudeProcess := &testProcess{}

	pool.Put(codex, codexProcess)
	pool.Put(pi, piProcess)
	if pool.Take(codex) != codexProcess {
		t.Fatal("could not take Codex process for a new turn")
	}
	pool.Put(codex, codexProcess)
	pool.Put(claude, claudeProcess)

	if pool.Size() != 2 || piProcess.Alive() || !codexProcess.Alive() || !claudeProcess.Alive() {
		t.Fatalf("LRU state: size=%d codex=%v pi=%v claude=%v", pool.Size(), codexProcess.Alive(), piProcess.Alive(), claudeProcess.Alive())
	}
}

func TestPoolTakeAndForgetCancelIdleTimer(t *testing.T) {
	pool := NewPool(2)
	owner := new(int)
	process := &testProcess{}
	pool.PutFor(owner, process, 30*time.Millisecond)
	if pool.Take(owner) != process {
		t.Fatal("pool did not return the owner's process")
	}
	pool.PutFor(owner, process, 30*time.Millisecond)
	pool.Forget(process)
	time.Sleep(50 * time.Millisecond)
	if process.isStopped() || pool.Size() != 0 {
		t.Fatalf("forgotten process state: size=%d stopped=%v", pool.Size(), process.isStopped())
	}
}

func TestPoolStopsOwnerReplacementAndClear(t *testing.T) {
	pool := NewPool(2)
	owner := new(int)
	first := &testProcess{}
	second := &testProcess{}
	pool.Put(owner, first)
	pool.Put(owner, second)
	if !first.isStopped() || pool.Take(owner) != second {
		t.Fatal("replacing an owner's process did not stop the previous process")
	}
	pool.Put(owner, second)
	pool.Clear()
	if !second.isStopped() || pool.Size() != 0 {
		t.Fatal("clear did not stop every idle process")
	}
}
