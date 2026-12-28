package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/provider/antigravity"
)

func antigravityCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: tgbot agy list | add <name> | login <name-or-id> | remove <name-or-id>")
	}
	flags := flag.NewFlagSet("agy", flag.ContinueOnError)
	configPath := flags.String("config", "config/bots.json", "Tgbot configuration path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 0 {
		return errors.New("usage: tgbot agy [--config PATH] list | add <name> | login <name-or-id> | remove <name-or-id>")
	}
	action := flags.Arg(0)
	if action != "list" && action != "add" && action != "login" && action != "remove" {
		return errors.New("usage: tgbot agy list | add <name> | login <name-or-id> | remove <name-or-id>")
	}
	if action == "list" && flags.NArg() != 1 {
		return errors.New("usage: tgbot agy [--config PATH] list")
	}
	if action != "list" && flags.NArg() != 2 {
		return fmt.Errorf("usage: tgbot agy [--config PATH] %s <name-or-id>", action)
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return err
	}
	if action == "list" {
		if _, err := exec.LookPath("agy"); err != nil {
			return fmt.Errorf("agy CLI is unavailable on PATH: %w", err)
		}
		accounts, err := antigravity.Accounts(dataDir)
		if err != nil {
			return err
		}
		for _, account := range accounts {
			status := "not signed in"
			home, err := antigravity.ProfileDirectory(dataDir, account.ID)
			if err != nil {
				return err
			}
			if signedIn, err := antigravitySignedIn(home); err == nil && signedIn {
				status = "signed in"
			}
			id := account.ID
			if id == "" {
				id = "default"
			}
			fmt.Printf("%-32s %-24s %s\n", id, account.Name, status)
		}
		return nil
	}
	nameOrID := strings.TrimSpace(flags.Arg(1))
	switch action {
	case "add":
		account, err := antigravity.AddAccount(dataDir, nameOrID)
		if err != nil {
			return err
		}
		fmt.Printf("Created private Antigravity account %q. Sign in with Google in the CLI prompt.\n", account.Name)
		return antigravityLogin(dataDir, account.ID)
	case "login":
		account, err := antigravity.FindAccount(dataDir, nameOrID)
		if err != nil {
			return err
		}
		return antigravityLogin(dataDir, account.ID)
	case "remove":
		removed, err := antigravity.RemoveAccount(dataDir, nameOrID)
		if err != nil {
			return err
		}
		fmt.Printf("Removed Antigravity account %q (%s). Any Bot using it will fall back to CLI default.\n", removed.Name, removed.ID)
		return nil
	default:
		return errors.New("usage: tgbot agy list | add <name> | login <name-or-id> | remove <name-or-id>")
	}
}

func antigravityLogin(dataDir, accountID string) error {
	home, err := antigravity.ProfileDirectory(dataDir, accountID)
	if err != nil {
		return err
	}
	command := exec.Command("agy", "login", "--no-browser")
	command.Stdin = os.Stdin
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Env = antigravity.WithGeminiHome(os.Environ(), home)
	if err := command.Run(); err != nil {
		return fmt.Errorf("Antigravity sign-in failed for account %q. Its private profile remains available for another login attempt: %w", accountID, err)
	}
	signedIn, err := antigravitySignedIn(home)
	if err != nil {
		return err
	}
	if !signedIn {
		return fmt.Errorf("Antigravity did not confirm sign-in for account %q. Its private profile remains available for another attempt", accountID)
	}
	fmt.Println("Antigravity account signed in. Select it from the Bot's Provider menu.")
	return nil
}

func antigravitySignedIn(home string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "agy", "login", "--status")
	command.Env = antigravity.WithGeminiHome(os.Environ(), home)
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, nil
	}
	return true, nil
}
