package warm

import (
	"slices"
	"sync"
	"time"
)

const (
	Limit = 2
	Idle  = 180 * time.Second
)

// Process is an idle provider subprocess that can be stopped and health-checked.
type Process interface {
	Stop()
	Alive() bool
}

// Pool retains idle processes in least-recently-used order. Active processes
// leave the pool and re-enter at the newest position after a successful turn.
type Pool struct {
	mu      sync.Mutex
	limit   int
	entries []*entry
}

type entry struct {
	owner   any
	process Process
	timer   *time.Timer
}

// Shared is the process-wide budget used by all warm-capable providers.
var Shared = NewPool(Limit)

func NewPool(limit int) *Pool {
	if limit < 1 {
		limit = 1
	}
	return &Pool{limit: limit}
}

func (p *Pool) Take(owner any) Process {
	p.mu.Lock()
	defer p.mu.Unlock()
	for index, item := range p.entries {
		if item.owner == owner {
			return p.removeLocked(index).process
		}
	}
	return nil
}

func (p *Pool) Put(owner any, process Process) {
	p.PutFor(owner, process, Idle)
}

func (p *Pool) PutFor(owner any, process Process, idle time.Duration) {
	if process == nil {
		return
	}
	if idle <= 0 {
		idle = Idle
	}
	p.mu.Lock()
	if !process.Alive() {
		p.mu.Unlock()
		return
	}
	for index := len(p.entries) - 1; index >= 0; index-- {
		item := p.entries[index]
		if item.owner == owner || item.process == process {
			old := p.removeLocked(index).process
			if old != process {
				old.Stop()
			}
		}
	}
	for len(p.entries) >= p.limit {
		p.removeLocked(0).process.Stop()
	}
	item := &entry{owner: owner, process: process}
	p.entries = append(p.entries, item)
	item.timer = time.AfterFunc(idle, func() { p.expire(item) })
	p.mu.Unlock()
}

func (p *Pool) Forget(process Process) {
	if process == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for index, item := range p.entries {
		if item.process == process {
			p.removeLocked(index)
			return
		}
	}
}

func (p *Pool) HasOwner(owner any) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range p.entries {
		if item.owner == owner {
			return true
		}
	}
	return false
}

func (p *Pool) Contains(process Process) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range p.entries {
		if item.process == process {
			return true
		}
	}
	return false
}

func (p *Pool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

func (p *Pool) Clear() {
	p.mu.Lock()
	for len(p.entries) > 0 {
		p.removeLocked(0).process.Stop()
	}
	p.mu.Unlock()
}

func (p *Pool) expire(expired *entry) {
	p.mu.Lock()
	index := slices.Index(p.entries, expired)
	if index < 0 {
		p.mu.Unlock()
		return
	}
	p.removeLocked(index).process.Stop()
	p.mu.Unlock()
}

func (p *Pool) removeLocked(index int) *entry {
	item := p.entries[index]
	if item.timer != nil {
		item.timer.Stop()
	}
	p.entries = slices.Delete(p.entries, index, index+1)
	return item
}
