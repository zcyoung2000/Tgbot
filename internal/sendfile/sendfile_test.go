package sendfile

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestSendCallsDeliveryAndReturnsValidationErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var received string
	socket, stop, err := Start(ctx, func(_ context.Context, path string) error {
		received = path
		if path == "missing.txt" {
			return errors.New("file does not exist")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	if err := Send(socket, "reports/summary.md"); err != nil {
		t.Fatal(err)
	}
	if received != "reports/summary.md" {
		t.Fatalf("delivered path = %q", received)
	}
	if err := Send(socket, "missing.txt"); err == nil || err.Error() != "file does not exist" {
		t.Fatalf("delivery error = %v", err)
	}
	if err := Send(socket, ""); err == nil {
		t.Fatal("empty socket should be rejected")
	}
}

func TestStopRemovesTemporarySocket(t *testing.T) {
	socket, stop, err := Start(context.Background(), func(context.Context, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	stop()
	stop()
	if _, err := filepath.EvalSymlinks(socket); err == nil {
		t.Fatal("temporary socket directory remains")
	}
}
