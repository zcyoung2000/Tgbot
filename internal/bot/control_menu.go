package bot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tgbot/internal/provider"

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
	providerChoices map[string]string
	modelChoices    map[string]string
	models          []provider.Model
	modelPage       int
	modelProvider   string
}

func (r *Runtime) mainKeyboard(ctx context.Context) models.ReplyKeyboardMarkup {
	selected, model := r.selection(ctx)
	selected = displayProviderName(selected)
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
			ChatID: chatID, Text: fmt.Sprintf("Currently using %s · %s", displayProviderName(selected), model), ReplyMarkup: r.mainKeyboard(ctx),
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
			r.applyMenuProvider(ctx, chatID, target)
			return true
		}
	}
	if state.mode == "models" {
		if modelID, ok := state.modelChoices[text]; ok {
			targetProvider := state.modelProvider
			r.control = controlMenuState{}
			r.controlMu.Unlock()
			r.applyMenuModel(ctx, chatID, targetProvider, modelID)
			return true
		}
		if text == defaultModelButton {
			targetProvider := state.modelProvider
			r.control = controlMenuState{}
			r.controlMu.Unlock()
			r.applyMenuModel(ctx, chatID, targetProvider, "")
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
		targetProvider := state.modelProvider
		r.control = controlMenuState{}
		r.controlMu.Unlock()
		r.applyMenuModel(ctx, chatID, targetProvider, "")
		return true
	}
	if text == backButton || text == cancelButton {
		r.control = controlMenuState{}
		r.controlMu.Unlock()
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Provider and model unchanged.", ReplyMarkup: r.mainKeyboard(ctx)})
		return true
	}
	if state.mode == "custom-model" && !strings.HasPrefix(text, "/") {
		targetProvider := state.modelProvider
		r.control = controlMenuState{}
		r.controlMu.Unlock()
		r.applyMenuModel(ctx, chatID, targetProvider, strings.TrimSpace(text))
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
	providers := make([]string, 0, len(provider.SupportedNames()))
	choices := make(map[string]string)
	for _, name := range provider.SupportedNames() {
		if _, err := newProvider(name, r.dataDir); err != nil {
			continue
		}
		providers = append(providers, name)
	}
	keyboard := make([][]models.KeyboardButton, 0, (len(providers)+1)/2+1)
	for index := 0; index < len(providers); index += 2 {
		row := make([]models.KeyboardButton, 0, 2)
		for _, name := range providers[index:min(index+2, len(providers))] {
			label := name
			if provider.CanonicalName(name) == provider.CanonicalName(selected) {
				label = "✓ " + label
			}
			choices[label] = provider.CanonicalName(name)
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
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Choose an installed provider.", ReplyMarkup: markup})
}

func (r *Runtime) showModelMenu(ctx context.Context, chatID int64) {
	selected, _ := r.selection(ctx)
	adapter, err := newProvider(selected, r.dataDir)
	if err != nil {
		r.showCustomModelInput(ctx, chatID, selected, "The selected provider is unavailable. Enter a model ID or choose the provider default.")
		return
	}
	catalog, ok := adapter.(provider.ModelCatalog)
	if !ok {
		r.showCustomModelInput(ctx, chatID, selected, "This provider does not expose a model catalog. Enter a model ID or choose the provider default.")
		return
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	available, err := catalog.Models(lookupCtx, r.config.Workspace)
	if err != nil {
		r.showCustomModelInput(ctx, chatID, selected, "Could not load the provider model catalog. Enter a model ID or choose the provider default.")
		return
	}
	r.controlMu.Lock()
	r.control = controlMenuState{mode: "models", models: available, modelProvider: selected}
	r.controlMu.Unlock()
	if len(available) == 0 {
		r.showCustomModelInput(ctx, chatID, selected, "No model catalog was returned. Enter a model ID or choose the provider default.")
		return
	}
	r.showModelPage(ctx, chatID, 0)
}

func (r *Runtime) showCustomModelInput(ctx context.Context, chatID int64, selected, message string) {
	r.controlMu.Lock()
	r.control = controlMenuState{mode: "models", modelProvider: selected}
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

	selectedModel, _ := r.modelForProvider(ctx, state.modelProvider)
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
		ChatID: chatID, Text: fmt.Sprintf("Choose a model reported by %s · page %d of %d.", displayProviderName(state.modelProvider), page+1, maxPage+1), ReplyMarkup: markup,
	})
}

func (r *Runtime) applyMenuProvider(ctx context.Context, chatID int64, target string) {
	current, _ := r.selection(ctx)
	if current == target {
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Provider is already " + current + ".", ReplyMarkup: r.mainKeyboard(ctx)})
		return
	}
	if _, err := newProvider(target, r.dataDir); err != nil {
		r.sendProviderError(ctx, chatID, "Provider unavailable: "+err.Error())
		return
	}
	model, err := r.modelForProvider(ctx, target)
	if err != nil {
		r.sendProviderError(ctx, chatID, "Could not load model selection.")
		return
	}
	if err := checkProviderAuthentication(target, model); err != nil {
		r.sendProviderError(ctx, chatID, "Provider authentication check failed: "+r.redact(err.Error()))
		return
	}
	if target == "pi" {
		if err := removePiSession(r.dataDir); err != nil {
			r.sendProviderError(ctx, chatID, "Could not start a fresh Pi session: "+err.Error())
			return
		}
	}
	if err := r.store.SwitchProvider(ctx, target); err != nil {
		r.sendProviderError(ctx, chatID, "Could not save provider selection.")
		return
	}
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Provider switched to " + displayProviderName(target) + ". The next task will use the saved conversation history.", ReplyMarkup: r.mainKeyboard(ctx)})
}

func removePiSession(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, "sessions", "pi.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (r *Runtime) applyMenuModel(ctx context.Context, chatID int64, providerName, model string) {
	if len([]rune(model)) > 128 || strings.ContainsAny(model, "\r\n") {
		_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: "Model ID must be at most 128 characters on one line. Try again.", ReplyMarkup: r.mainKeyboard(ctx)})
		return
	}
	var err error
	key := "selected_model_" + providerName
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
	_, _ = r.telegram.SendMessage(ctx, &tg.SendMessageParams{ChatID: chatID, Text: fmt.Sprintf("Using %s · %s for the next task.", providerName, model), ReplyMarkup: r.mainKeyboard(ctx)})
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
