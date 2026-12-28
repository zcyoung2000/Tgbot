package toolserver

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStartHandlesConcurrentRequestsAndAbortsStalledConnectionsOnStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stalledStarted := make(chan struct{})
	socket, stop, err := Start(ctx, "tgbot-toolserver-test-", "tool.sock", func(_ context.Context, conn net.Conn) {
		buf := make([]byte, 4)
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		if string(buf[:n]) == "hold" {
			close(stalledStarted)
			// Block until stop() aborts the connection.
			_, _ = io.Copy(io.Discard, conn)
			return
		}
		_, _ = conn.Write([]byte("pong"))
	})
	if err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(filepath.Dir(socket))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir mode = %v, err = %v", dirInfo, err)
	}
	sockInfo, err := os.Stat(socket)
	if err != nil || sockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, err = %v", sockInfo, err)
	}

	stalledConn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer stalledConn.Close()
	if _, err := stalledConn.Write([]byte("hold")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stalledStarted:
	case <-time.After(time.Second):
		t.Fatal("stalled handler did not start")
	}

	// Second request must succeed concurrently even while first connection is stalled.
	fastConn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer fastConn.Close()
	_ = fastConn.SetDeadline(time.Now().Add(time.Second))
	if _, err := fastConn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(fastConn, reply); err != nil || string(reply) != "pong" {
		t.Fatalf("concurrent reply = %q, err = %v", reply, err)
	}

	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("stop() blocked on stalled client connection")
	}
	if _, err := os.Stat(filepath.Dir(socket)); !os.IsNotExist(err) {
		t.Fatalf("temporary socket directory was not cleaned up: %v", err)
	}
}
