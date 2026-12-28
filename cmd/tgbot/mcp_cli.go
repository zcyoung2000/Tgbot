package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"tgbot/internal/config"
	"tgbot/internal/mcpserver"
)

func newMCPCommand(configPath *string, out io.Writer) *cobra.Command {
	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "Manage private stdio MCP servers for any registered Bot",
	}

	var listBotID string
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List MCP servers configured for a Bot",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if listBotID == "" {
				return errors.New("--bot is required")
			}
			target, dataDir, err := resolveRegisteredBot(*configPath, listBotID)
			if err != nil {
				return err
			}
			servers, err := mcpserver.NewStore(target.DataPath(dataDir)).List()
			if err != nil {
				return err
			}
			for i := range servers {
				for key := range servers[i].Env {
					servers[i].Env[key] = "[configured]"
				}
			}
			data, err := json.MarshalIndent(servers, "", "  ")
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, string(data))
			return err
		},
	}
	listCmd.Flags().StringVar(&listBotID, "bot", "", "local Bot ID")

	var addBotID, addName, addCommand string
	var addArgs, addEnvs []string
	addCmd := &cobra.Command{
		Use:   "add",
		Short: "Add a stdio MCP server to a Bot",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if addBotID == "" || addName == "" || addCommand == "" {
				return errors.New("--bot, --name, and --command are required")
			}
			target, dataDir, err := resolveRegisteredBot(*configPath, addBotID)
			if err != nil {
				return err
			}
			srv := mcpserver.Server{Name: addName, Command: addCommand, Args: addArgs}
			for _, raw := range addEnvs {
				key, val, ok := strings.Cut(raw, "=")
				if !ok || key == "" {
					return errors.New("--env entries must use KEY=VALUE")
				}
				if srv.Env == nil {
					srv.Env = make(map[string]string)
				}
				srv.Env[key] = val
			}
			if err := mcpserver.NewStore(target.DataPath(dataDir)).Add(srv); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "MCP server %q added to Bot %s.\n", srv.Name, target.ID)
			return err
		},
	}
	addCmd.Flags().StringVar(&addBotID, "bot", "", "local Bot ID")
	addCmd.Flags().StringVar(&addName, "name", "", "MCP server name")
	addCmd.Flags().StringVar(&addCommand, "command", "", "executable command")
	addCmd.Flags().StringArrayVar(&addArgs, "arg", nil, "command argument (repeatable)")
	addCmd.Flags().StringArrayVar(&addEnvs, "env", nil, "environment entry KEY=VALUE (repeatable)")

	var delBotID string
	deleteCmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an MCP server from a Bot",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if delBotID == "" {
				return errors.New("--bot is required")
			}
			target, dataDir, err := resolveRegisteredBot(*configPath, delBotID)
			if err != nil {
				return err
			}
			if err := mcpserver.NewStore(target.DataPath(dataDir)).Delete(args[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "MCP server %q removed from Bot %s.\n", args[0], target.ID)
			return err
		},
	}
	deleteCmd.Flags().StringVar(&delBotID, "bot", "", "local Bot ID")

	mcpCmd.AddCommand(listCmd, addCmd, deleteCmd)
	return mcpCmd
}

func resolveRegisteredBot(configPath, botID string) (config.BotConfig, string, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return config.BotConfig{}, "", err
	}
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return config.BotConfig{}, "", err
	}
	for _, b := range cfg.Bots {
		if b.ID == botID {
			return b, dataDir, nil
		}
	}
	return config.BotConfig{}, "", fmt.Errorf("unknown Bot %q", botID)
}
