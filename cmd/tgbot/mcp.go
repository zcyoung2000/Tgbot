package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"tgbot/internal/tgbotmcp"
)

func runMCPServer(args []string) error {
	flags := flag.NewFlagSet("mcp-server", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "config/bots.json", "Tgbot profile configuration path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return flag.ErrHelp
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return tgbotmcp.Run(ctx, *configPath)
}
