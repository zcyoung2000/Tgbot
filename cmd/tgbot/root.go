package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"tgbot/internal/config"
	"tgbot/internal/supervisor"
	"tgbot/internal/updater"
)

func newRootCommand(out io.Writer) *cobra.Command {
	var (
		configPath     string
		allowEmpty     bool
		controlCommand string
		botID          string
		dataDir        string
	)
	root := &cobra.Command{
		Use:           "tgbot",
		Short:         "Private single-lane Telegram project assistants",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
			if controlCommand != "" {
				rootDir := dataDir
				if rootDir == "" {
					cfg, err := config.Load(configPath)
					if err != nil {
						return fmt.Errorf("load configuration: %w", err)
					}
					rootDir = cfg.DataDir
				}
				result, err := supervisor.Control(rootDir, controlCommand, botID)
				if err != nil {
					return fmt.Errorf("control Tgbot: %w", err)
				}
				if result.Message != "" {
					fmt.Fprintln(out, result.Message)
				}
				if controlCommand == "status" && len(result.Bots) == 0 {
					fmt.Fprintln(out, "Supervisor running, 0 bots")
				}
				for _, item := range result.Bots {
					fmt.Fprintf(out, "%-20s %-10s %s", item.ID, item.State, item.Name)
					if item.Error != "" {
						fmt.Fprintf(out, " (%s)", item.Error)
					}
					fmt.Fprintln(out)
				}
				return nil
			}
			cfg, err := config.Load(configPath)
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if len(cfg.Bots) == 0 && !allowEmpty {
				return errors.New("configuration has no bots")
			}
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			manager, err := supervisor.New(ctx, configPath, cfg)
			if err != nil {
				return fmt.Errorf("initialize supervisor: %w", err)
			}
			if err := manager.Run(ctx, cfg); err != nil {
				return fmt.Errorf("run supervisor: %w", err)
			}
			return nil
		},
	}
	root.PersistentFlags().StringVar(&configPath, "config", "config/bots.json", "path to bot configuration")
	root.Flags().BoolVar(&allowEmpty, "allow-empty", false, "keep the supervisor ready for the first bot")
	root.Flags().StringVar(&controlCommand, "control", "", "control a running service: list, status, stop, restart, reload, or wake-schedule")
	root.Flags().StringVar(&botID, "bot", "", "bot ID for stop, restart, or wake-schedule")
	root.Flags().StringVar(&dataDir, "data-dir", "", "service data directory for control commands")

	withRootConfig := func(cmd *cobra.Command, args []string) []string {
		if cmd.Root().PersistentFlags().Changed("config") {
			return append([]string{"--config", configPath}, args...)
		}
		return args
	}

	root.AddCommand(
		&cobra.Command{
			Use:                "login",
			Short:              "Authorize the Telegram account via QR or phone",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("login", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "manager",
			Short:              "Configure the BotFather Management Mode credential",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("manager", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "list",
			Short:              "List Bots registered with this instance",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("list", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "owned",
			Short:              "Alias for list",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("owned", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "show",
			Short:              "Show details for a registered Bot",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("show", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "create",
			Short:              "Create a new Managed Bot and register it",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("create", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "update",
			Short:              "Update a registered Bot's settings or Telegram profile",
			DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				if len(args) == 0 {
					return errors.New("specify Bot fields to update (tgbot update --bot <id> ...). To update the tgbot binary itself, run: tgbot self-update")
				}
				return admin("update", withRootConfig(cmd, args))
			},
		},
		&cobra.Command{
			Use:   "self-update",
			Short: "Download, verify, and install the latest Linux systemd release",
			Args:  cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				return updater.Run(ctx)
			},
		},
		&cobra.Command{
			Use:                "refresh",
			Short:              "Refresh a registered Bot's token from the Manager Bot",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("refresh", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "delete",
			Short:              "Remove a registered Bot locally (and optionally via BotFather)",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return admin("delete", withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "mcp-server",
			Short:              "Run the standalone Telegram account stdio MCP server",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return runMCPServer(withRootConfig(cmd, args)) },
		},
		&cobra.Command{
			Use:                "agy",
			Short:              "Manage Antigravity Google accounts (list, add, login, remove)",
			DisableFlagParsing: true,
			RunE:               func(cmd *cobra.Command, args []string) error { return antigravityCommand(withRootConfig(cmd, args)) },
		},
		newMCPCommand(&configPath, out),
		&cobra.Command{
			Use:   "doctor",
			Short: "Diagnose configuration, vault, supervisor, providers, and bots",
			Args:  cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				return runDoctor(configPath, out)
			},
		},
	)
	return root
}
