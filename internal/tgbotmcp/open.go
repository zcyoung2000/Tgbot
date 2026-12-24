package tgbotmcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/telegram/account"
)

// OpenFromConfig opens the encrypted Telegram user session belonging to a
// Tgbot profile. It does not start or contact the Tgbot Supervisor.
func OpenFromConfig(ctx context.Context, configPath string) (*Service, func(), error) {
	if configPath == "" {
		return nil, nil, errors.New("Tgbot configuration path is required")
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, nil, err
	}
	vault, err := credentials.Open(cfg.DataDir)
	if err != nil {
		return nil, nil, err
	}
	lock, err := vault.Lock()
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = lock.Close() }
	var app account.App
	if err := vault.Load("application", &app); err != nil {
		cleanup()
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, errors.New("Telegram application credentials are missing, run tgbot login first")
		}
		return nil, nil, fmt.Errorf("load Telegram application credentials: %w", err)
	}
	session, err := account.Open(ctx, vault, app, nil)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	service, err := NewService(session.API())
	if err != nil {
		_ = session.Close()
		cleanup()
		return nil, nil, err
	}
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			_ = session.Close()
			cleanup()
		})
	}
	return service, closeAll, nil
}

func Run(ctx context.Context, configPath string) error {
	service, closeAll, err := OpenFromConfig(ctx, configPath)
	if err != nil {
		return err
	}
	defer closeAll()
	server, err := NewServer(service)
	if err != nil {
		return err
	}
	session, err := server.Connect(ctx, &mcp.StdioTransport{}, nil)
	if err != nil {
		return err
	}
	defer session.Close()
	return session.Wait()
}
