package sendfile

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestServeRejectsMalformedEmptyAndCancelledRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name  string
		input string
		ctx   context.Context
		want  string
	}{
		{name: "malformed JSON", input: "x", ctx: context.Background(), want: "invalid send request"},
		{name: "empty path", input: "{\"path\":\"  \"}", ctx: context.Background(), want: "workspace-relative"},
		{name: "cancelled task", input: "{\"path\":\"report.md\"}", ctx: ctx, want: "no longer active"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, client := net.Pipe()
			_ = client.SetDeadline(time.Now().Add(time.Second))
			delivered := false
			done := make(chan struct{})
			go func() {
				serve(test.ctx, server, func(context.Context, string) error { delivered = true; return nil })
				close(done)
			}()
			if _, err := client.Write([]byte(test.input + "\n")); err != nil {
				t.Fatal(err)
			}
			var reply response
			if err := json.NewDecoder(client).Decode(&reply); err != nil {
				t.Fatal(err)
			}
			_ = client.Close()
			<-done
			if !strings.Contains(reply.Error, test.want) || delivered {
				t.Fatalf("response = %#v, delivered = %v", reply, delivered)
			}
		})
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
