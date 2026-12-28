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
		Short: "Manage private and global MCP servers (stdio, http, sse)",
	}

	var listBotID string
	var listGlobal bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List MCP servers configured globally or for a Bot",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var servers []mcpserver.Server
			var err error
			if listGlobal {
				dataDir, dErr := resolveDataDir(*configPath)
				if dErr != nil {
					return dErr
				}
				servers, err = mcpserver.NewStore(dataDir).List()
			} else {
				if listBotID == "" {
					return errors.New("--bot or --global is required")
				}
				target, dataDir, rErr := resolveRegisteredBot(*configPath, listBotID)
				if rErr != nil {
					return rErr
				}
				servers, err = mcpserver.NewStore(target.DataPath(dataDir)).List()
			}
			if err != nil {
				return err
			}
			for i := range servers {
				for key := range servers[i].Env {
					servers[i].Env[key] = mcpserver.MaskedValue
				}
				for key := range servers[i].Headers {
					servers[i].Headers[key] = mcpserver.MaskedValue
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
	listCmd.Flags().BoolVar(&listGlobal, "global", false, "operate on shared global MCP servers")

	var addBotID, addName, addCommand, addTransport, addURL string
	var addArgs, addEnvs, addHeaders []string
	var addGlobal bool
	addCmd := &cobra.Command{
		Use:   "add",
		Short: "Add an MCP server globally or to a Bot",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if addName == "" {
				return errors.New("--name is required")
			}
			transport := strings.ToLower(strings.TrimSpace(addTransport))
			if transport == "" {
				if strings.TrimSpace(addURL) != "" {
					transport = mcpserver.TransportHTTP
				} else {
					transport = mcpserver.TransportStdio
				}
			}
			srv := mcpserver.Server{
				Name:      addName,
				Transport: transport,
				Command:   addCommand,
				Args:      addArgs,
				URL:       addURL,
			}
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
			for _, raw := range addHeaders {
				key, val, ok := strings.Cut(raw, "=")
				if !ok || strings.TrimSpace(key) == "" {
					return errors.New("--header entries must use KEY=VALUE")
				}
				if srv.Headers == nil {
					srv.Headers = make(map[string]string)
				}
				srv.Headers[strings.TrimSpace(key)] = strings.TrimSpace(val)
			}
			if addGlobal {
				dataDir, err := resolveDataDir(*configPath)
				if err != nil {
					return err
				}
				if err := mcpserver.NewStore(dataDir).Add(srv); err != nil {
					return err
				}
				_, err = fmt.Fprintf(out, "Global MCP server %q added.\n", srv.Name)
				return err
			}
			if addBotID == "" {
				return errors.New("--bot or --global is required")
			}
			target, dataDir, err := resolveRegisteredBot(*configPath, addBotID)
			if err != nil {
				return err
			}
			if err := mcpserver.NewStore(target.DataPath(dataDir)).Add(srv); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "MCP server %q added to Bot %s.\n", srv.Name, target.ID)
			return err
		},
	}
	addCmd.Flags().StringVar(&addBotID, "bot", "", "local Bot ID")
	addCmd.Flags().BoolVar(&addGlobal, "global", false, "operate on shared global MCP servers")
	addCmd.Flags().StringVar(&addName, "name", "", "MCP server name")
	addCmd.Flags().StringVar(&addTransport, "transport", "", "transport: stdio, http, or sse")
	addCmd.Flags().StringVar(&addCommand, "command", "", "executable command (stdio)")
	addCmd.Flags().StringArrayVar(&addArgs, "arg", nil, "command argument (repeatable, stdio)")
	addCmd.Flags().StringArrayVar(&addEnvs, "env", nil, "environment entry KEY=VALUE (repeatable, stdio)")
	addCmd.Flags().StringVar(&addURL, "url", "", "endpoint URL (http/sse)")
	addCmd.Flags().StringArrayVar(&addHeaders, "header", nil, "HTTP header KEY=VALUE (repeatable, http/sse)")

	var delBotID string
	var delGlobal bool
	deleteCmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an MCP server globally or from a Bot",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if delGlobal {
				dataDir, err := resolveDataDir(*configPath)
				if err != nil {
					return err
				}
				if err := mcpserver.NewStore(dataDir).Delete(args[0]); err != nil {
					return err
				}
				_, err = fmt.Fprintf(out, "Global MCP server %q removed.\n", args[0])
				return err
			}
			if delBotID == "" {
				return errors.New("--bot or --global is required")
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
	deleteCmd.Flags().BoolVar(&delGlobal, "global", false, "operate on shared global MCP servers")

	var enableBotID string
	enableCmd := &cobra.Command{
		Use:   "enable <name>",
		Short: "Enable an MCP server for a Bot",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if enableBotID == "" {
				return errors.New("--bot is required")
			}
			target, dataDir, err := resolveRegisteredBot(*configPath, enableBotID)
			if err != nil {
				return err
			}
			if err := mcpserver.NewDisabledStore(target.DataPath(dataDir)).SetEnabled(args[0], true); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "MCP server %q enabled for Bot %s.\n", args[0], target.ID)
			return err
		},
	}
	enableCmd.Flags().StringVar(&enableBotID, "bot", "", "local Bot ID")

	var disableBotID string
	disableCmd := &cobra.Command{
		Use:   "disable <name>",
		Short: "Disable an MCP server for a Bot",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if disableBotID == "" {
				return errors.New("--bot is required")
			}
			target, dataDir, err := resolveRegisteredBot(*configPath, disableBotID)
			if err != nil {
				return err
			}
			if err := mcpserver.NewDisabledStore(target.DataPath(dataDir)).SetEnabled(args[0], false); err != nil {
				return err
			}
			_, err = fmt.Fprintf(out, "MCP server %q disabled for Bot %s.\n", args[0], target.ID)
			return err
		},
	}
	disableCmd.Flags().StringVar(&disableBotID, "bot", "", "local Bot ID")

	mcpCmd.AddCommand(listCmd, addCmd, deleteCmd, enableCmd, disableCmd)
	return mcpCmd
}

func resolveDataDir(configPath string) (string, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return "", err
	}
	return filepath.Abs(cfg.DataDir)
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
