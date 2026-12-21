package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tgbot/internal/provider"
	"tgbot/internal/provider/antigravity"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const (
	providerButtonPrefix = "🤖 Provider · "
	modelButtonPrefix    = "🧠 Model · "
	currentButton        = "📊 Current status"
	hideMenuButton       = "⌨️ Hide menu"
	backButton           = "← Back"
	cancelButton         = "Cancel"
	defaultModelButton   = "Use provider default"
	enterModelButton     = "Enter model ID"
	previousPageButton   = "← Previous models"
	nextPageButton       = "More models →"
	modelsPerPage        = 10
)

type controlMenuState struct {
	mode            string
	providerChoices map[string]providerChoice
	modelChoices    map[string]string
	models          []provider.Model
	modelPage       int
	modelProvider   string
	modelAccountID  string
}

type providerChoice struct {
	name      string
	accountID string
}

func (r *Runtime) mainKeyboard(ctx context.Context) models.ReplyKeyboardMarkup {
	selected, model := r.selection(ctx)
	selected = r.providerDisplayName(ctx, selected)
	if model == "" {
		model = "default"
	}
	return models.ReplyKeyboardMarkup{
		Keyboard: [][]models.KeyboardButton{
			{{Text: providerButtonPrefix + selected}, {Text: modelButtonPrefix + shortLabel(model, 30)}},
			{{Text: currentButton}, {Text: hideMenuButton}},
		},
		OneTimeKeyboard: true,
		ResizeKeyboard:  true,
	}
}

func (r *Runtime) clearControlState() {
	r.controlMu.Lock()
	r.control = controlMenuState{}
	r.controlMu.Unlock()
}

func (r *Runtime) handleControlText(ctx context.Context, chatID int64, text string) bool {
	switch {
	case strings.HasPrefix(text, providerButtonPrefix):
		r.showProviderMenu(ctx, chatID)
		return true
	case strings.HasPrefix(text, modelButtonPrefix):
		r.showModelMenu(ctx, chatID)
		return true
	case text == currentButton:
		r.clearControlState()
		selected, model := r.selection(ctx)
		if model == "" {
			model = "provider default"
		}
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{
			ChatID: chatID, Text: fmt.Sprintf("Currently using %s · %s", r.providerDisplayName(ctx, selected), model), ReplyMarkup: r.mainKeyboard(ctx),
		})
		return true
	case text == hideMenuButton:
		r.clearControlState()
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Menu hidden.", ReplyMarkup: r.mainKeyboard(ctx)})
		return true
	}

	r.controlMu.Lock()
	state := r.control
	if state.mode == "provider" {
		if target, ok := state.providerChoices[text]; ok {
			r.control = controlMenuState{}
			r.controlMu.Unlock()
			r.applyMenuProvider(ctx, chatID, target.name, target.accountID)
			return true
		}
	}
	if state.mode == "models" {
		if modelID, ok := state.modelChoices[text]; ok {
			targetProvider, accountID := state.modelProvider, state.modelAccountID
			r.control = controlMenuState{}
			r.controlMu.Unlock()
			r.applyMenuModel(ctx, chatID, targetProvider, accountID, modelID)
			return true
		}
		if text == defaultModelButton {
			targetProvider, accountID := state.modelProvider, state.modelAccountID
			r.control = controlMenuState{}
			r.controlMu.Unlock()
			r.applyMenuModel(ctx, chatID, targetProvider, accountID, "")
			return true
		}
		if text == enterModelButton {
			r.control.mode = "custom-model"
			r.control.modelChoices = nil
			r.controlMu.Unlock()
			markup := models.ReplyKeyboardMarkup{
				Keyboard:              [][]models.KeyboardButton{{{Text: defaultModelButton}, {Text: cancelButton}}},
				OneTimeKeyboard:       true,
				ResizeKeyboard:        true,
				InputFieldPlaceholder: "Enter model ID",
			}
			_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Send a model ID from the selected CLI/provider.", ReplyMarkup: markup})
			return true
		}
		if text == nextPageButton || text == previousPageButton {
			page := state.modelPage
			if text == nextPageButton {
				page++
			} else if page > 0 {
				page--
			}
			r.controlMu.Unlock()
			r.showModelPage(ctx, chatID, page)
			return true
		}
	}
	if state.mode == "custom-model" && text == defaultModelButton {
		targetProvider, accountID := state.modelProvider, state.modelAccountID
		r.control = controlMenuState{}
		r.controlMu.Unlock()
		r.applyMenuModel(ctx, chatID, targetProvider, accountID, "")
		return true
	}
	if text == backButton || text == cancelButton {
		r.control = controlMenuState{}
		r.controlMu.Unlock()
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Provider and model unchanged.", ReplyMarkup: r.mainKeyboard(ctx)})
		return true
	}
	if state.mode == "custom-model" && !strings.HasPrefix(text, "/") {
		targetProvider, accountID := state.modelProvider, state.modelAccountID
		r.control = controlMenuState{}
		r.controlMu.Unlock()
		r.applyMenuModel(ctx, chatID, targetProvider, accountID, strings.TrimSpace(text))
		return true
	}
	if state.mode != "" {
		r.control = controlMenuState{}
	}
	r.controlMu.Unlock()
	return false
}

func (r *Runtime) showProviderMenu(ctx context.Context, chatID int64) {
	selected, _ := r.selection(ctx)
	selectedAccountID := ""
	if selected == "antigravity" {
		selectedAccountID = selectedAntigravityAccount(ctx, r.store)
	}
	providers := make([]providerChoice, 0, len(provider.SupportedNames()))
	choices := make(map[string]providerChoice)
	for _, name := range provider.SupportedNames() {
		canonical := provider.CanonicalName(name)
		if canonical == "antigravity" {
			continue
		}
		if _, err := newProvider(name, r.dataDir); err != nil {
			continue
		}
		providers = append(providers, providerChoice{name: canonical})
	}
	agyAccounts, err := antigravity.Accounts(r.serviceDataDir)
	if err != nil {
		r.sendProviderError(ctx, chatID, "Could not load Antigravity accounts: "+err.Error())
		return
	}
	if _, err := newProvider("agy", r.dataDir); err == nil {
		for _, account := range agyAccounts {
			providers = append(providers, providerChoice{name: "antigravity", accountID: account.ID})
		}
	}
	keyboard := make([][]models.KeyboardButton, 0, (len(providers)+1)/2+1)
	for index := 0; index < len(providers); index += 2 {
		row := make([]models.KeyboardButton, 0, 2)
		for _, choice := range providers[index:min(index+2, len(providers))] {
			label := displayProviderName(choice.name)
			if choice.name == "antigravity" {
				for _, account := range agyAccounts {
					if account.ID == choice.accountID {
						label = "agy · " + account.Name
						break
					}
				}
			}
			if choice.name == selected && choice.accountID == selectedAccountID {
				label = "✓ " + label
			}
			choices[label] = choice
			row = append(row, models.KeyboardButton{Text: label})
		}
		keyboard = append(keyboard, row)
	}
	keyboard = append(keyboard, []models.KeyboardButton{{Text: backButton}})
	r.controlMu.Lock()
	r.control = controlMenuState{mode: "provider", providerChoices: choices}
	r.controlMu.Unlock()
	if len(providers) == 0 {
		r.clearControlState()
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "No supported provider CLI is available on this service PATH.", ReplyMarkup: r.mainKeyboard(ctx)})
		return
	}
	markup := models.ReplyKeyboardMarkup{Keyboard: keyboard, OneTimeKeyboard: true, ResizeKeyboard: true}
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Choose a provider and, for agy, the Google account.", ReplyMarkup: markup})
}

func (r *Runtime) showModelMenu(ctx context.Context, chatID int64) {
	selected, _ := r.selection(ctx)
	agyAccountID := ""
	if selected == "antigravity" {
		agyAccountID = selectedAntigravityAccount(ctx, r.store)
	}
	if selected == "pi" {
		if _, err := preparePiAgentDir(r.dataDir, nil); err != nil {
			r.showCustomModelInput(ctx, chatID, selected, agyAccountID, "Could not prepare the Pi agent profile. Enter a model ID or choose the provider default.")
			return
		}
	}
	adapter, err := newProviderForAccount(selected, r.dataDir, r.serviceDataDir, agyAccountID)
	if err != nil {
		r.showCustomModelInput(ctx, chatID, selected, agyAccountID, "The selected provider is unavailable. Enter a model ID or choose the provider default.")
		return
	}
	catalog, ok := adapter.(provider.ModelCatalog)
	if !ok {
		r.showCustomModelInput(ctx, chatID, selected, agyAccountID, "This provider does not expose a model catalog. Enter a model ID or choose the provider default.")
		return
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	available, err := catalog.Models(lookupCtx, r.config.Workspace)
	if err != nil {
		slog.Warn("load provider model catalog", "bot", r.config.ID, "provider", selected, "error", r.redact(err.Error()))
		r.showCustomModelInput(ctx, chatID, selected, agyAccountID, "Could not load the provider model catalog. Enter a model ID or choose the provider default.")
		return
	}
	r.controlMu.Lock()
	r.control = controlMenuState{mode: "models", models: available, modelProvider: selected, modelAccountID: agyAccountID}
	r.controlMu.Unlock()
	if len(available) == 0 {
		r.showCustomModelInput(ctx, chatID, selected, agyAccountID, "No model catalog was returned. Enter a model ID or choose the provider default.")
		return
	}
	r.showModelPage(ctx, chatID, 0)
}

func (r *Runtime) showCustomModelInput(ctx context.Context, chatID int64, selected, accountID, message string) {
	r.controlMu.Lock()
	r.control = controlMenuState{mode: "models", modelProvider: selected, modelAccountID: accountID}
	r.controlMu.Unlock()
	markup := models.ReplyKeyboardMarkup{
		Keyboard:        [][]models.KeyboardButton{{{Text: enterModelButton}, {Text: defaultModelButton}}, {{Text: backButton}}},
		OneTimeKeyboard: true,
		ResizeKeyboard:  true,
	}
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: message, ReplyMarkup: markup})
}

func (r *Runtime) showModelPage(ctx context.Context, chatID int64, page int) {
	r.controlMu.Lock()
	state := r.control
	if page < 0 {
		page = 0
	}
	maxPage := (len(state.models) - 1) / modelsPerPage
	if maxPage < 0 {
		maxPage = 0
	}
	if page > maxPage {
		page = maxPage
	}
	state.modelPage = page
	state.modelChoices = make(map[string]string)
	r.control = state
	r.controlMu.Unlock()

	selectedModel, _ := r.modelForProvider(ctx, state.modelProvider, state.modelAccountID)
	start := page * modelsPerPage
	end := min(start+modelsPerPage, len(state.models))
	keyboard := make([][]models.KeyboardButton, 0, (end-start+1)/2+3)
	for index := start; index < end; index += 2 {
		row := make([]models.KeyboardButton, 0, 2)
		for modelIndex := index; modelIndex < min(index+2, end); modelIndex++ {
			model := state.models[modelIndex]
			name := model.Name
			if name == "" {
				name = model.ID
			}
			label := fmt.Sprintf("%d · %s", modelIndex+1, shortLabel(name, 48))
			if selectedModel == model.ID {
				label = "✓ " + label
			}
			state.modelChoices[label] = model.ID
			row = append(row, models.KeyboardButton{Text: label})
		}
		keyboard = append(keyboard, row)
	}
	if page > 0 || page < maxPage {
		row := make([]models.KeyboardButton, 0, 2)
		if page > 0 {
			row = append(row, models.KeyboardButton{Text: previousPageButton})
		}
		if page < maxPage {
			row = append(row, models.KeyboardButton{Text: nextPageButton})
		}
		keyboard = append(keyboard, row)
	}
	keyboard = append(keyboard, []models.KeyboardButton{{Text: enterModelButton}, {Text: defaultModelButton}})
	keyboard = append(keyboard, []models.KeyboardButton{{Text: backButton}})
	r.controlMu.Lock()
	r.control.modelChoices = state.modelChoices
	r.controlMu.Unlock()
	markup := models.ReplyKeyboardMarkup{Keyboard: keyboard, OneTimeKeyboard: true, ResizeKeyboard: true}
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{
		ChatID: chatID, Text: fmt.Sprintf("Choose a model reported by %s · page %d of %d.", r.providerDisplayName(ctx, state.modelProvider), page+1, maxPage+1), ReplyMarkup: markup,
	})
}

func (r *Runtime) applyMenuProvider(ctx context.Context, chatID int64, target, accountID string) {
	current, _ := r.selection(ctx)
	currentAccountID := ""
	if current == "antigravity" {
		currentAccountID = selectedAntigravityAccount(ctx, r.store)
	}
	if current == target && currentAccountID == accountID {
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Provider is already " + r.providerDisplayName(ctx, current) + ".", ReplyMarkup: r.mainKeyboard(ctx)})
		return
	}
	if _, err := newProviderForAccount(target, r.dataDir, r.serviceDataDir, accountID); err != nil {
		r.sendProviderError(ctx, chatID, "Provider unavailable: "+err.Error())
		return
	}
	model, err := r.modelForProvider(ctx, target, accountID)
	if err != nil {
		r.sendProviderError(ctx, chatID, "Could not load model selection.")
		return
	}
	agyHome, err := antigravity.ProfileDirectory(r.serviceDataDir, accountID)
	if target != "antigravity" {
		agyHome = ""
		err = nil
	}
	if err != nil {
		r.sendProviderError(ctx, chatID, "Could not load the selected Antigravity account.")
		return
	}
	if err := checkProviderAuthentication(target, model, agyHome); err != nil {
		r.sendProviderError(ctx, chatID, "Provider authentication check failed: "+r.redact(err.Error()))
		return
	}
	if target == "pi" {
		if err := removePiSession(r.dataDir); err != nil {
			r.sendProviderError(ctx, chatID, "Could not start a fresh Pi session: "+err.Error())
			return
		}
	}
	if target == "antigravity" {
		err = r.store.SwitchAntigravityAccount(ctx, accountID)
	} else {
		err = r.store.SwitchProvider(ctx, target)
	}
	if err != nil {
		r.sendProviderError(ctx, chatID, "Could not save provider selection.")
		return
	}
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Provider switched to " + r.providerDisplayNameForAccount(target, accountID) + ". The next task will use the saved conversation history.", ReplyMarkup: r.mainKeyboard(ctx)})
}

func removePiSession(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, "sessions", "pi.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (r *Runtime) applyMenuModel(ctx context.Context, chatID int64, providerName, accountID, model string) {
	if len([]rune(model)) > 128 || strings.ContainsAny(model, "\r\n") {
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Model ID must be at most 128 characters on one line. Try again.", ReplyMarkup: r.mainKeyboard(ctx)})
		return
	}
	var err error
	key := modelStateKey(providerName, accountID)
	if model == "" {
		err = r.store.DeleteState(ctx, key)
	} else {
		err = r.store.SetState(ctx, key, model)
	}
	if err != nil {
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Could not save model selection.", ReplyMarkup: r.mainKeyboard(ctx)})
		return
	}
	if model == "" {
		model = "provider default"
	}
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: fmt.Sprintf("Using %s · %s for the next task.", r.providerDisplayNameForAccount(providerName, accountID), model), ReplyMarkup: r.mainKeyboard(ctx)})
}

func (r *Runtime) providerDisplayName(ctx context.Context, name string) string {
	if name != "antigravity" {
		return displayProviderName(name)
	}
	accountID := selectedAntigravityAccount(ctx, r.store)
	return r.providerDisplayNameForAccount(name, accountID)
}

func (r *Runtime) providerDisplayNameForAccount(name, accountID string) string {
	if name != "antigravity" {
		return displayProviderName(name)
	}
	accounts, err := antigravity.Accounts(r.serviceDataDir)
	if err != nil {
		return "agy"
	}
	for _, account := range accounts {
		if account.ID == accountID {
			return "agy · " + account.Name
		}
	}
	return "agy"
}

func (r *Runtime) sendProviderError(ctx context.Context, chatID int64, message string) {
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: message, ReplyMarkup: r.mainKeyboard(ctx)})
}

func modelLabel(model string) string {
	if model == "" {
		return "provider default"
	}
	return model
}

func displayProviderName(name string) string {
	if provider.CanonicalName(name) == "antigravity" {
		return "agy"
	}
	return name
}

func shortLabel(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit-1]) + "…"
}
