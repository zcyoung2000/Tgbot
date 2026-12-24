package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/managerbot"
	"tgbot/internal/sendfile"
	"tgbot/internal/skill"
	"tgbot/internal/supervisor"
	"tgbot/internal/updater"
)

func main() {
	if filepath.Base(os.Args[0]) == "tgbot-send" {
		if len(os.Args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: tgbot-send <workspace-relative-path>")
			os.Exit(2)
		}
		if err := sendfile.Send(os.Getenv("TGBOT_SEND_SOCKET"), os.Args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stdout, "File sent to the owner.")
		return
	}
	if filepath.Base(os.Args[0]) == "tgbot-skill" {
		if err := skill.Execute(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if filepath.Base(os.Args[0]) == "tgbot-manager" {
		if err := managerbot.Execute(os.Args[1:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && len(os.Args[1]) > 0 && os.Args[1][0] != '-' {
		if os.Args[1] == "mcp-server" {
			if err := runMCPServer(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
		if os.Args[1] == "agy" {
			if err := antigravityCommand(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
		if os.Args[1] == "update" && len(os.Args) == 2 {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if err := updater.Run(ctx); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
		if err := admin(os.Args[1], os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "tgbot login | owned | manager | list | show | create | update [--bot ID] | refresh | delete | agy\nBare update downloads the latest Linux systemd release.\nService flags:")
		fmt.Fprintln(os.Stderr, "  mcp-server --config <bots.json> starts the Telegram account MCP server")
		flag.PrintDefaults()
	}
	configPath := flag.String("config", "config/bots.json", "path to bot configuration")
	allowEmpty := flag.Bool("allow-empty", false, "keep the supervisor ready for the first bot")
	controlCommand := flag.String("control", "", "control a running service: list, status, stop, restart, or reload")
	botID := flag.String("bot", "", "bot ID for stop or restart")
	dataDir := flag.String("data-dir", "", "service data directory for control commands")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if *controlCommand != "" {
		root := *dataDir
		if root == "" {
			cfg, err := config.Load(*configPath)
			if err != nil {
				slog.Error("load configuration", "error", err)
				os.Exit(1)
			}
			root = cfg.DataDir
		}
		result, err := supervisor.Control(root, *controlCommand, *botID)
		if err != nil {
			slog.Error("control Tgbot", "error", err)
			os.Exit(1)
		}
		if result.Message != "" {
			fmt.Println(result.Message)
		}
		if *controlCommand == "status" && len(result.Bots) == 0 {
			fmt.Println("Supervisor running, 0 bots")
		}
		for _, item := range result.Bots {
			fmt.Printf("%-20s %-10s %s", item.ID, item.State, item.Name)
			if item.Error != "" {
				fmt.Printf(" (%s)", item.Error)
			}
			fmt.Println()
		}
		return
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("load config", "error", err)
		os.Exit(1)
	}
	if len(cfg.Bots) == 0 && !*allowEmpty {
		slog.Error("configuration has no bots")
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	manager, err := supervisor.New(ctx, *configPath, cfg)
	if err != nil {
		slog.Error("initialize supervisor", "error", err)
		os.Exit(1)
	}
	if err := manager.Run(ctx, cfg); err != nil {
		slog.Error("run supervisor", "error", err)
		os.Exit(1)
	}
}
