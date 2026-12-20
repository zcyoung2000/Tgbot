package sendfile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type request struct {
	Path string `json:"path"`
}
type response struct {
	Error string `json:"error,omitempty"`
}

func Start(ctx context.Context, deliver func(context.Context, string) error) (string, func(), error) {
	dir, err := os.MkdirTemp("", "tgbot-send-")
	if err != nil {
		return "", nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	socket := filepath.Join(dir, "send.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	finished := make(chan struct{})
	stopWatch := make(chan struct{})
	go func() {
		defer close(finished)
		go func() {
			select {
			case <-ctx.Done():
				_ = listener.Close()
			case <-stopWatch:
			}
		}()
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			serve(ctx, connection, deliver)
		}
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(stopWatch)
			_ = listener.Close()
			<-finished
			_ = os.RemoveAll(dir)
		})
	}
	return socket, stop, nil
}

func serve(ctx context.Context, connection net.Conn, deliver func(context.Context, string) error) {
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Minute))
	var input request
	if err := json.NewDecoder(connection).Decode(&input); err != nil {
		_ = json.NewEncoder(connection).Encode(response{Error: "invalid send request"})
		return
	}
	path := strings.TrimSpace(input.Path)
	if path == "" {
		_ = json.NewEncoder(connection).Encode(response{Error: "provide a workspace-relative file path"})
		return
	}
	if ctx.Err() != nil {
		_ = json.NewEncoder(connection).Encode(response{Error: "the task is no longer active"})
		return
	}
	if err := deliver(ctx, path); err != nil {
		_ = json.NewEncoder(connection).Encode(response{Error: err.Error()})
		return
	}
	_ = json.NewEncoder(connection).Encode(response{})
}

func Send(socket, path string) error {
	if socket == "" {
		return errors.New("Tgbot file-send tool is only available during an active task")
	}
	connection, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connect to Tgbot file-send tool: %w", err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Minute))
	if err := json.NewEncoder(connection).Encode(request{Path: path}); err != nil {
		return err
	}
	var result response
	if err := json.NewDecoder(connection).Decode(&result); err != nil {
		return err
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	return nil
}
