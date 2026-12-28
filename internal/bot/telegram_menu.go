package bot

import (
	"context"
	"errors"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func configureTelegramMenu(ctx context.Context, telegram *tg.Bot, ownerID int64, webAppURL string, useWebAppMenu bool) error {
	return configureTelegramMenuWithAPI(ctx, telegram.SetMyCommands, telegram.SetChatMenuButton, ownerID, webAppURL, useWebAppMenu)
}

type setBotCommands func(context.Context, *tg.SetMyCommandsParams) (bool, error)
type setChatMenuButton func(context.Context, *tg.SetChatMenuButtonParams) (bool, error)

func configureTelegramMenuWithAPI(ctx context.Context, setCommands setBotCommands, setMenu setChatMenuButton, ownerID int64, webAppURL string, useWebAppMenu bool) error {
	commands := []models.BotCommand{
		{Command: "menu", Description: "Show provider and model controls"},
		{Command: "panel", Description: "Open the Bot dashboard"},
		{Command: "start", Description: "Start the bot and show controls"},
		{Command: "status", Description: "Show current provider, model, queue, and health"},
		{Command: "provider", Description: "Choose a provider"},
		{Command: "model", Description: "Choose a model"},
		{Command: "queue", Description: "View or cancel queued tasks"},
		{Command: "usage", Description: "View token and cost usage summary"},
		{Command: "schedule", Description: "Manage scheduled reminders and agent tasks"},
		{Command: "stop", Description: "Stop the active task"},
		{Command: "clear", Description: "Clear conversation history"},
		{Command: "reset", Description: "Reset conversation and provider session"},
		{Command: "memory", Description: "View or update bot memory"},
		{Command: "skills", Description: "View or toggle installed skills"},
		{Command: "skill", Description: "Run a task with a specific skill"},
		{Command: "voice", Description: "Toggle voice note replies (TTS)"},
		{Command: "summary", Description: "Toggle turn duration/cost footer"},
		{Command: "lang", Description: "Set chat language (auto, zh, en)"},
	}
	updated, err := setCommands(ctx, &tg.SetMyCommandsParams{
		Commands: commands,
		Scope:    &models.BotCommandScopeDefault{},
	})
	if err != nil {
		return err
	}
	if !updated {
		return errors.New("Telegram did not accept bot commands")
	}
	var menuButton models.InputMenuButton = models.MenuButtonCommands{Type: models.MenuButtonTypeCommands}
	if webAppURL != "" && useWebAppMenu {
		menuButton = models.MenuButtonWebApp{
			Type:   models.MenuButtonTypeWebApp,
			Text:   "Dashboard",
			WebApp: models.WebAppInfo{URL: webAppURL},
		}
	}
	updated, err = setMenu(ctx, &tg.SetChatMenuButtonParams{
		MenuButton: menuButton,
	})
	if err != nil {
		return err
	}
	if !updated {
		return errors.New("Telegram did not accept the menu button")
	}
	if ownerID > 0 {
		updated, err = setMenu(ctx, &tg.SetChatMenuButtonParams{
			ChatID:     ownerID,
			MenuButton: menuButton,
		})
		if err != nil {
			return err
		}
		if !updated {
			return errors.New("Telegram did not accept the owner chat menu button")
		}
	}
	return nil
}
