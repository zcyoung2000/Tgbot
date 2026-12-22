package bot

import (
	"context"
	"errors"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

func configureTelegramMenu(ctx context.Context, telegram *tg.Bot, ownerID int64) error {
	return configureTelegramMenuWithAPI(ctx, telegram.SetMyCommands, telegram.SetChatMenuButton, ownerID)
}

type setBotCommands func(context.Context, *tg.SetMyCommandsParams) (bool, error)
type setChatMenuButton func(context.Context, *tg.SetChatMenuButtonParams) (bool, error)

func configureTelegramMenuWithAPI(ctx context.Context, setCommands setBotCommands, setMenu setChatMenuButton, ownerID int64) error {
	commands := []models.BotCommand{
		{Command: "menu", Description: "Show provider and model controls"},
		{Command: "start", Description: "Start the bot and show controls"},
		{Command: "status", Description: "Show current provider and model"},
		{Command: "provider", Description: "Choose a provider"},
		{Command: "model", Description: "Choose a model"},
		{Command: "stop", Description: "Stop the active task"},
		{Command: "clear", Description: "Clear conversation history"},
		{Command: "reset", Description: "Reset conversation and provider session"},
		{Command: "memory", Description: "View or update bot memory"},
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
	updated, err = setMenu(ctx, &tg.SetChatMenuButtonParams{
		MenuButton: models.MenuButtonCommands{Type: models.MenuButtonTypeCommands},
	})
	if err != nil {
		return err
	}
	if !updated {
		return errors.New("Telegram did not accept the commands menu button")
	}
	if ownerID > 0 {
		updated, err = setMenu(ctx, &tg.SetChatMenuButtonParams{
			ChatID:     ownerID,
			MenuButton: models.MenuButtonCommands{Type: models.MenuButtonTypeCommands},
		})
		if err != nil {
			return err
		}
		if !updated {
			return errors.New("Telegram did not accept the owner chat commands menu button")
		}
	}
	return nil
}
