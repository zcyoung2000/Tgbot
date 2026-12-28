package toolserver

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
)

// Start creates a private temporary Unix-domain socket server scoped to an
// active task context. Cancelling ctx or calling the returned stop function
// closes the listener, aborts any in-flight connections, waits for handlers to
// exit, and removes the temporary directory.
func Start(ctx context.Context, dirPrefix, socketName string, handle func(context.Context, net.Conn)) (string, func(), error) {
	directory, err := os.MkdirTemp("", dirPrefix)
	if err != nil {
		return "", nil, err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	socket := filepath.Join(directory, socketName)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		_ = os.RemoveAll(directory)
		return "", nil, err
	}

	serverCtx, cancelServer := context.WithCancel(ctx)
	var (
		connMu      sync.Mutex
		activeConns = make(map[net.Conn]struct{})
		closed      bool
		handlersWG  sync.WaitGroup
		acceptDone  = make(chan struct{})
		shutdown    sync.Once
	)

	abortAll := func() {
		shutdown.Do(func() {
			cancelServer()
			_ = listener.Close()
			connMu.Lock()
			closed = true
			for conn := range activeConns {
				_ = conn.Close()
			}
			connMu.Unlock()
		})
	}

	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			abortAll()
		case <-stopWatch:
		}
	}()

	go func() {
		defer close(acceptDone)
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connMu.Lock()
			if closed {
				connMu.Unlock()
				_ = connection.Close()
				return
			}
			activeConns[connection] = struct{}{}
			handlersWG.Add(1)
			connMu.Unlock()

			go func(conn net.Conn) {
				defer func() {
					connMu.Lock()
					delete(activeConns, conn)
					connMu.Unlock()
					_ = conn.Close()
					handlersWG.Done()
				}()
				handle(serverCtx, conn)
			}(connection)
		}
	}()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(stopWatch)
			abortAll()
			<-acceptDone
			handlersWG.Wait()
			_ = os.RemoveAll(directory)
		})
	}
	return socket, stop, nil
}
