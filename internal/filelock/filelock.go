package filelock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/gofrs/flock"
)

// ErrBusy is returned by TryLock and TryRLock when the lock is already held.
var ErrBusy = errors.New("file lock is busy")

// Handle represents an acquired advisory file lock.
type Handle struct {
	mu     sync.Mutex
	lock   *flock.Flock
	closed bool
}

// Close releases the underlying file lock. Calling Close multiple times is safe.
func (h *Handle) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	return h.lock.Unlock()
}

func prepare(path string) (*flock.Flock, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("lock path %s is not a regular file", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return flock.New(path), nil
}

// Lock acquires an exclusive advisory lock, blocking until it is available.
func Lock(path string) (*Handle, error) {
	fl, err := prepare(path)
	if err != nil {
		return nil, err
	}
	if err := fl.Lock(); err != nil {
		return nil, fmt.Errorf("acquire lock %s: %w", path, err)
	}
	return &Handle{lock: fl}, nil
}

// TryLock attempts to acquire an exclusive advisory lock without blocking.
// It returns ErrBusy when another holder owns the lock.
func TryLock(path string) (*Handle, error) {
	fl, err := prepare(path)
	if err != nil {
		return nil, err
	}
	locked, err := fl.TryLock()
	if err != nil {
		return nil, fmt.Errorf("try lock %s: %w", path, err)
	}
	if !locked {
		return nil, ErrBusy
	}
	return &Handle{lock: fl}, nil
}

// RLock acquires a shared advisory lock, blocking until it is available.
func RLock(path string) (*Handle, error) {
	fl, err := prepare(path)
	if err != nil {
		return nil, err
	}
	if err := fl.RLock(); err != nil {
		return nil, fmt.Errorf("acquire read lock %s: %w", path, err)
	}
	return &Handle{lock: fl}, nil
}

// TryRLock attempts to acquire a shared advisory lock without blocking.
// It returns ErrBusy when an exclusive holder owns the lock.
func TryRLock(path string) (*Handle, error) {
	fl, err := prepare(path)
	if err != nil {
		return nil, err
	}
	locked, err := fl.TryRLock()
	if err != nil {
		return nil, fmt.Errorf("try read lock %s: %w", path, err)
	}
	if !locked {
		return nil, ErrBusy
	}
	return &Handle{lock: fl}, nil
}
