package skill

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const socketEnvironment = "TGBOT_SKILL_SOCKET"

type request struct {
	Action  string `json:"action"`
	Name    string `json:"name"`
	Content string `json:"content,omitempty"`
}

type response struct {
	Documents []Document `json:"documents,omitempty"`
	Error     string     `json:"error,omitempty"`
}

func Start(ctx context.Context, store *Store) (string, func(), error) {
	directory, err := os.MkdirTemp("", "tgbot-skill-")
	if err != nil {
		return "", nil, err
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		_ = os.RemoveAll(directory)
		return "", nil, err
	}
	socket := filepath.Join(directory, "skill.sock")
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
	done := make(chan struct{})
	stopWatch := make(chan struct{})
	go func() {
		defer close(done)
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
			serve(ctx, connection, store)
		}
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(stopWatch)
			_ = listener.Close()
			<-done
			_ = os.RemoveAll(directory)
		})
	}
	return socket, stop, nil
}

func serve(ctx context.Context, connection net.Conn, store *Store) {
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(30 * time.Second))
	var input request
	decoder := json.NewDecoder(io.LimitReader(connection, MaxDocumentBytes+4096))
	if err := decoder.Decode(&input); err != nil {
		writeResponse(connection, response{Error: "invalid skill request"})
		return
	}
	if ctx.Err() != nil {
		writeResponse(connection, response{Error: "the task is no longer active"})
		return
	}
	out := response{}
	switch input.Action {
	case "list":
		documents, err := store.List()
		out.Documents = documents
		if err != nil {
			out.Error = err.Error()
		}
	case "create":
		out.Error = errorText(store.Create(input.Name, input.Content))
	case "update":
		out.Error = errorText(store.Update(input.Name, input.Content))
	case "delete":
		out.Error = errorText(store.Delete(input.Name))
	default:
		out.Error = "unknown skill operation"
	}
	writeResponse(connection, out)
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func writeResponse(connection net.Conn, result response) {
	_ = json.NewEncoder(connection).Encode(result)
}

func Execute(arguments []string, stdin io.Reader, stdout io.Writer) error {
	if len(arguments) == 0 {
		return errors.New(usage)
	}
	input := request{Action: arguments[0]}
	if input.Action != "list" && input.Action != "create" && input.Action != "update" && input.Action != "delete" {
		return errors.New(usage)
	}
	if input.Action != "list" {
		if len(arguments) != 2 {
			return errors.New(usage)
		}
		input.Name = arguments[1]
	} else if len(arguments) != 1 {
		return errors.New(usage)
	}
	if input.Action == "create" || input.Action == "update" {
		content, err := io.ReadAll(io.LimitReader(stdin, MaxDocumentBytes+1))
		if err != nil {
			return err
		}
		if len(content) > MaxDocumentBytes {
			return fmt.Errorf("skill document exceeds %d bytes", MaxDocumentBytes)
		}
		input.Content = string(content)
	}
	socket := os.Getenv(socketEnvironment)
	if socket == "" {
		return errors.New("tgbot-skill is only available during an active task")
	}
	connection, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connect to Tgbot Skill tool: %w", err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(connection).Encode(input); err != nil {
		return err
	}
	var result response
	if err := json.NewDecoder(bufio.NewReader(connection)).Decode(&result); err != nil {
		return err
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	if input.Action == "list" {
		if len(result.Documents) == 0 {
			_, err = io.WriteString(stdout, "No Bot-specific skills yet.\n")
			return err
		}
		for _, document := range result.Documents {
			if _, err := fmt.Fprintf(stdout, "%s\t%s\n", document.Name, document.Description); err != nil {
				return err
			}
		}
		return nil
	}
	_, err = fmt.Fprintf(stdout, "Skill %s %s.\n", input.Name, map[string]string{"create": "created", "update": "updated", "delete": "deleted"}[input.Action])
	return err
}

const usage = "usage: tgbot-skill list | create <name> | update <name> | delete <name>\nCreate and update read a complete SKILL.md document from stdin. Read skills from their native workspace paths."
