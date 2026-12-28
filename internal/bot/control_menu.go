package bot

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tgbot/internal/provider"
	"tgbot/internal/provider/antigravity"
	"tgbot/internal/skill"
	"tgbot/internal/store"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const (
	modelsPerPage = 8

	legacyReplyKeyboardClearedKey = "legacy_reply_keyboard_cleared"
	legacyProviderPrefix          = "Provider · "
	legacyModelPrefix             = "Model · "
	legacyHideMenuButton          = "Hide menu"
	legacyBackButton              = "← Back"
	legacyPrevModelsButton        = "← Previous models"
	legacyNextModelsButton        = "More models →"
	legacyDefaultModelButton      = "Use provider default"
	legacyEnterModelButton        = "Enter model ID"

	cbMenu        = "ctl:menu"
	cbClose       = "ctl:close"
	cbProvider    = "ctl:prov"
	cbSetProvider = "ctl:sp:"
	cbSetAgyAcct  = "ctl:spa:"
	cbModelsPage  = "ctl:mod:"
	cbSetModel    = "ctl:sm:"
	cbSetModelIdx = "ctl:smi:"
	cbDefaultMod  = "ctl:sm_def"
	cbCustomMod   = "ctl:sm_custom"
	cbStatus        = "ctl:status"
	cbQueue         = "ctl:queue"
	cbQueueCancel   = "ctl:qcancel:"
	cbUsage         = "ctl:usage"
	cbStopJob       = "ctl:stop:"
	cbRetryJob      = "ctl:retry:"
	cbClearConfirm  = "ctl:clear_ok"
	cbResetConfirm  = "ctl:reset_ok"
	cbCancelConfirm = "ctl:cancel_confirm"
	cbSkillsPage    = "ctl:skp:"
	cbSkillToggle   = "ctl:skt:"
	cbSkillEnable   = "ctl:ske:"
	skillsPerPage   = 8
)

type controlMenuState struct {
	mode           string
	models         []provider.Model
	modelProvider  string
	modelAccountID string
	skills         []skill.Document
}

func (r *Runtime) mainKeyboard(ctx context.Context) models.InlineKeyboardMarkup {
	lang := r.chatLang(ctx)
	selected, model := r.selection(ctx)
	selected = r.providerDisplayName(ctx, selected)
	if model == "" {
		model = "default"
	}
	var rows [][]models.InlineKeyboardButton
	if r.webAppURL != "" {
		rows = append(rows, []models.InlineKeyboardButton{
			{Text: chatText(lang, "btn.dashboard"), WebApp: &models.WebAppInfo{URL: r.webAppURL}},
		})
	}
	rows = append(rows,
		[]models.InlineKeyboardButton{
			{Text: "Provider · " + shortLabel(selected, 24), CallbackData: cbProvider},
			{Text: "Model · " + shortLabel(model, 24), CallbackData: cbModelsPage + "0"},
		},
		[]models.InlineKeyboardButton{
			{Text: chatText(lang, "btn.status"), CallbackData: cbStatus},
			{Text: chatText(lang, "btn.queue"), CallbackData: cbQueue},
			{Text: chatText(lang, "btn.usage"), CallbackData: cbUsage},
		},
		[]models.InlineKeyboardButton{
			{Text: chatText(lang, "btn.close"), CallbackData: cbClose},
		},
	)
	return models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func stopProgressMarkup(jobID int64, label ...string) models.InlineKeyboardMarkup {
	text := "Stop"
	if len(label) > 0 && label[0] != "" {
		text = label[0]
	}
	return models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{{Text: text, CallbackData: cbStopJob + strconv.FormatInt(jobID, 10)}},
		},
	}
}

func (r *Runtime) failureRecoveryMarkup(ctx context.Context, job store.Job) models.ReplyMarkup {
	lang := r.chatLang(ctx)
	rows := [][]models.InlineKeyboardButton{
		{{Text: chatText(lang, "btn.retry"), CallbackData: cbRetryJob + strconv.FormatInt(job.ID, 10)}},
	}
	if job.Status == "failed" {
		rows = append(rows, []models.InlineKeyboardButton{
			{Text: chatText(lang, "btn.switch_model"), CallbackData: cbModelsPage + "0"},
			{Text: chatText(lang, "btn.switch_provider"), CallbackData: cbProvider},
		})
	}
	return models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (r *Runtime) skillLibrary(ctx context.Context) (*skill.Library, error) {
	if err := r.ensureSkillStore(); err != nil {
		return nil, err
	}
	disabled, _ := skill.NewDisabledStore(r.dataDir).Load()
	return skill.NewLibraryWithDisabled(r.globalSkills, r.skillStore, disabled), nil
}

func (r *Runtime) showSkillsMenu(ctx context.Context, chatID int64) {
	r.showSkillsMenuAt(ctx, chatID, 0, 0)
}

func (r *Runtime) showSkillsMenuAt(ctx context.Context, chatID int64, messageID int, page int) {
	lang := r.chatLang(ctx)
	lib, err := r.skillLibrary(ctx)
	if err != nil {
		r.editControlMessage(ctx, chatID, messageID, "Could not load skills: "+err.Error(), nil)
		return
	}
	docs, err := lib.List()
	if err != nil {
		r.editControlMessage(ctx, chatID, messageID, "Could not load skills: "+err.Error(), nil)
		return
	}
	if len(docs) == 0 {
		r.editControlMessage(ctx, chatID, messageID, chatText(lang, "skills.empty"), nil)
		return
	}
	maxPage := (len(docs) - 1) / skillsPerPage
	if page < 0 {
		page = 0
	}
	if page > maxPage {
		page = maxPage
	}
	start := page * skillsPerPage
	end := min(start+skillsPerPage, len(docs))
	rows := make([][]models.InlineKeyboardButton, 0, end-start+2)
	for i := start; i < end; i++ {
		d := docs[i]
		mark := "✓"
		if d.Disabled {
			mark = "○"
		}
		tag := d.Source
		if d.OverridesGlobal {
			tag = "override"
		}
		label := fmt.Sprintf("%s %s [%s]", mark, shortLabel(d.Name, 32), tag)
		rows = append(rows, []models.InlineKeyboardButton{{
			Text:         label,
			CallbackData: fmt.Sprintf("%s%d:%d", cbSkillToggle, page, i-start),
		}})
	}
	var nav []models.InlineKeyboardButton
	if page > 0 {
		nav = append(nav, models.InlineKeyboardButton{Text: chatText(lang, "btn.prev"), CallbackData: cbSkillsPage + strconv.Itoa(page-1)})
	}
	if page < maxPage {
		nav = append(nav, models.InlineKeyboardButton{Text: chatText(lang, "btn.next"), CallbackData: cbSkillsPage + strconv.Itoa(page+1)})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, []models.InlineKeyboardButton{{Text: chatText(lang, "btn.close"), CallbackData: cbClose}})
	r.editControlMessage(ctx, chatID, messageID, chatText(lang, "skills.header", page+1, maxPage+1), models.InlineKeyboardMarkup{InlineKeyboard: rows})
}

func (r *Runtime) popQueueReceipt(jobID int64) int {
	r.queueReceiptsMu.Lock()
	defer r.queueReceiptsMu.Unlock()
	if r.queueReceipts == nil {
		return 0
	}
	msgID := r.queueReceipts[jobID]
	delete(r.queueReceipts, jobID)
	return msgID
}

func (r *Runtime) clearControlState() {
	r.controlMu.Lock()
	r.control = controlMenuState{}
	r.controlMu.Unlock()
}

func (r *Runtime) answerCallback(ctx context.Context, callbackID, text string) {
	if callbackID == "" {
		return
	}
	_ = r.telegramRequest(ctx, r.config.OwnerID, func(requestCtx context.Context) error {
		_, err := r.telegram.AnswerCallbackQuery(requestCtx, &tg.AnswerCallbackQueryParams{
			CallbackQueryID: callbackID,
			Text:            text,
		})
		return err
	})
}

func (r *Runtime) editControlMessage(ctx context.Context, chatID int64, messageID int, text string, markup models.ReplyMarkup) {
	message := plainRichMessage(text)
	if messageID <= 0 {
		_, _ = r.sendRichMessage(ctx, chatID, message, markup)
		return
	}
	err := r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
		_, editErr := r.telegram.EditMessageText(requestCtx, &tg.EditMessageTextParams{
			ChatID:      chatID,
			MessageID:   messageID,
			RichMessage: &message,
			ReplyMarkup: markup,
		})
		return editErr
	})
	if err != nil {
		// Fall back to sending a fresh message if the original cannot be edited.
		_, _ = r.sendRichMessage(ctx, chatID, message, markup)
	}
}

func (r *Runtime) handleCallbackQuery(ctx context.Context, cb *models.CallbackQuery) {
	if cb == nil || cb.From.ID != r.config.OwnerID {
		return
	}
	msg := cb.Message.Message
	if msg == nil || msg.Chat.Type != "private" {
		return
	}
	r.observeUserLang(ctx, cb.From.LanguageCode)
	lang := r.chatLang(ctx)
	chatID := msg.Chat.ID
	messageID := msg.ID
	data := cb.Data

	switch {
	case data == cbMenu:
		r.clearControlState()
		r.answerCallback(ctx, cb.ID, "")
		selected, model := r.selection(ctx)
		text := chatText(lang, "menu.ready", r.providerDisplayName(ctx, selected), modelLabel(model))
		r.editControlMessage(ctx, chatID, messageID, text, r.mainKeyboard(ctx))

	case data == cbClose:
		r.clearControlState()
		r.answerCallback(ctx, cb.ID, "Closed")
		r.editControlMessage(ctx, chatID, messageID, chatText(lang, "menu.closed"), nil)

	case data == cbProvider:
		r.answerCallback(ctx, cb.ID, "")
		r.showProviderMenuAt(ctx, chatID, messageID)

	case strings.HasPrefix(data, cbSetProvider):
		target := provider.CanonicalName(strings.TrimPrefix(data, cbSetProvider))
		if target == "" {
			r.answerCallback(ctx, cb.ID, "Unsupported provider")
			return
		}
		reply := r.applyMenuProviderResult(ctx, target, "")
		r.answerCallback(ctx, cb.ID, "Updated")
		r.editControlMessage(ctx, chatID, messageID, reply, r.mainKeyboard(ctx))

	case strings.HasPrefix(data, cbSetAgyAcct):
		prefix := strings.TrimPrefix(data, cbSetAgyAcct)
		accountID := ""
		if prefix != "default" {
			accounts, err := antigravity.Accounts(r.serviceDataDir)
			if err != nil {
				r.answerCallback(ctx, cb.ID, "Account error")
				r.editControlMessage(ctx, chatID, messageID, "Could not load Antigravity accounts: "+err.Error(), r.mainKeyboard(ctx))
				return
			}
			found := false
			for _, acct := range accounts {
				if acct.ID != "" && (acct.ID == prefix || strings.HasPrefix(acct.ID, prefix)) {
					accountID = acct.ID
					found = true
					break
				}
			}
			if !found {
				r.answerCallback(ctx, cb.ID, "Account not found")
				r.editControlMessage(ctx, chatID, messageID, "That Antigravity account is no longer available.", r.mainKeyboard(ctx))
				return
			}
		}
		reply := r.applyMenuProviderResult(ctx, "antigravity", accountID)
		r.answerCallback(ctx, cb.ID, "Updated")
		r.editControlMessage(ctx, chatID, messageID, reply, r.mainKeyboard(ctx))

	case strings.HasPrefix(data, cbModelsPage):
		page, err := strconv.Atoi(strings.TrimPrefix(data, cbModelsPage))
		if err != nil || page < 0 {
			page = 0
		}
		r.answerCallback(ctx, cb.ID, "")
		r.showModelMenuAt(ctx, chatID, messageID, page)

	case strings.HasPrefix(data, cbSetModel):
		modelID := strings.TrimPrefix(data, cbSetModel)
		selected, _ := r.selection(ctx)
		accountID := ""
		if selected == "antigravity" {
			accountID = r.safeAntigravityAccount(ctx)
		}
		reply := r.applyMenuModelResult(ctx, selected, accountID, modelID)
		r.answerCallback(ctx, cb.ID, "Model updated")
		r.editControlMessage(ctx, chatID, messageID, reply, r.mainKeyboard(ctx))

	case strings.HasPrefix(data, cbSetModelIdx):
		rest := strings.TrimPrefix(data, cbSetModelIdx)
		pageStr, idxStr, ok := strings.Cut(rest, ":")
		page, err1 := strconv.Atoi(pageStr)
		idx, err2 := strconv.Atoi(idxStr)
		if !ok || err1 != nil || err2 != nil || page < 0 || idx < 0 {
			r.answerCallback(ctx, cb.ID, "Invalid selection")
			return
		}
		selected, _ := r.selection(ctx)
		accountID := ""
		if selected == "antigravity" {
			accountID = r.safeAntigravityAccount(ctx)
		}
		r.controlMu.Lock()
		modelsList := r.control.models
		sameTarget := r.control.modelProvider == selected && r.control.modelAccountID == accountID
		r.controlMu.Unlock()
		if !sameTarget || len(modelsList) == 0 {
			modelsList, _ = r.loadModelCatalog(ctx, selected, accountID)
			r.controlMu.Lock()
			r.control.models = modelsList
			r.control.modelProvider = selected
			r.control.modelAccountID = accountID
			r.controlMu.Unlock()
		}
		absIdx := page*modelsPerPage + idx
		if absIdx < 0 || absIdx >= len(modelsList) {
			r.answerCallback(ctx, cb.ID, "Catalog changed; reopening")
			r.showModelMenuAt(ctx, chatID, messageID, 0)
			return
		}
		reply := r.applyMenuModelResult(ctx, selected, accountID, modelsList[absIdx].ID)
		r.answerCallback(ctx, cb.ID, "Model updated")
		r.editControlMessage(ctx, chatID, messageID, reply, r.mainKeyboard(ctx))

	case data == cbDefaultMod:
		selected, _ := r.selection(ctx)
		accountID := ""
		if selected == "antigravity" {
			accountID = r.safeAntigravityAccount(ctx)
		}
		reply := r.applyMenuModelResult(ctx, selected, accountID, "")
		r.answerCallback(ctx, cb.ID, "Default model")
		r.editControlMessage(ctx, chatID, messageID, reply, r.mainKeyboard(ctx))

	case data == cbCustomMod:
		selected, _ := r.selection(ctx)
		accountID := ""
		if selected == "antigravity" {
			accountID = r.safeAntigravityAccount(ctx)
		}
		r.controlMu.Lock()
		r.control = controlMenuState{mode: "custom-model", modelProvider: selected, modelAccountID: accountID}
		r.controlMu.Unlock()
		r.answerCallback(ctx, cb.ID, "")
		markup := models.InlineKeyboardMarkup{
			InlineKeyboard: [][]models.InlineKeyboardButton{
				{{Text: "Use provider default", CallbackData: cbDefaultMod}, {Text: "Cancel", CallbackData: cbMenu}},
			},
		}
		r.editControlMessage(ctx, chatID, messageID, "Send a model ID (one line, up to 128 characters) for the selected provider.", markup)

	case data == cbStatus:
		r.answerCallback(ctx, cb.ID, "")
		r.editControlMessage(ctx, chatID, messageID, r.formatStatus(ctx), r.mainKeyboard(ctx))

	case data == cbQueue:
		r.answerCallback(ctx, cb.ID, "")
		text, markup := r.queueView(ctx)
		r.editControlMessage(ctx, chatID, messageID, text, markup)

	case strings.HasPrefix(data, cbQueueCancel):
		jobID, err := strconv.ParseInt(strings.TrimPrefix(data, cbQueueCancel), 10, 64)
		if err != nil {
			r.answerCallback(ctx, cb.ID, "Invalid job ID")
			return
		}
		cancelled, err := r.store.CancelQueuedJob(ctx, jobID)
		if err != nil {
			r.answerCallback(ctx, cb.ID, "Cancel failed")
			return
		}
		r.popQueueReceipt(jobID)
		if cancelled {
			r.answerCallback(ctx, cb.ID, chatText(lang, "queue.cancelled", jobID))
		} else {
			r.answerCallback(ctx, cb.ID, "Job is no longer queued")
		}
		if strings.HasPrefix(msg.Text, "Queued ") || strings.HasPrefix(msg.Text, "已排队") {
			if cancelled {
				r.editControlMessage(ctx, chatID, messageID, chatText(lang, "queue.cancelled", jobID), nil)
			} else {
				r.editControlMessage(ctx, chatID, messageID, "Job is no longer queued.", nil)
			}
			return
		}
		text, markup := r.queueView(ctx)
		r.editControlMessage(ctx, chatID, messageID, text, markup)

	case strings.HasPrefix(data, cbRetryJob):
		jobID, err := strconv.ParseInt(strings.TrimPrefix(data, cbRetryJob), 10, 64)
		if err != nil || jobID <= 0 {
			r.answerCallback(ctx, cb.ID, "Invalid job ID")
			return
		}
		retryJob, err := r.store.EnqueueRetryJob(ctx, jobID)
		if err != nil {
			r.answerCallback(ctx, cb.ID, chatText(lang, "retry.failed"))
			return
		}
		select {
		case r.queue <- retryJob:
			r.publishEvent(LiveEvent{Type: "queue_update", JobID: retryJob.ID, Message: "Retry queued"})
		default:
			r.answerCallback(ctx, cb.ID, "Queue is full")
			return
		}
		r.answerCallback(ctx, cb.ID, chatText(lang, "retry.submitted"))
		// Remove Retry button so double-taps cannot re-enqueue; leave Switch buttons removed cleanly.
		_ = r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
			_, editErr := r.telegram.EditMessageReplyMarkup(requestCtx, &tg.EditMessageReplyMarkupParams{
				ChatID:    chatID,
				MessageID: messageID,
			})
			return editErr
		})
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(chatText(lang, "retry.queued", retryJob.ID)), nil)

	case data == cbClearConfirm, data == cbResetConfirm:
		reset := data == cbResetConfirm
		response, err := r.clearConversation(ctx, reset)
		if err != nil {
			r.answerCallback(ctx, cb.ID, "Failed")
			r.editControlMessage(ctx, chatID, messageID, "Could not clear conversation state.", nil)
			return
		}
		r.answerCallback(ctx, cb.ID, "Done")
		r.editControlMessage(ctx, chatID, messageID, response, nil)

	case data == cbCancelConfirm:
		r.answerCallback(ctx, cb.ID, chatText(lang, "btn.cancel"))
		r.editControlMessage(ctx, chatID, messageID, chatText(lang, "confirm.cancelled"), nil)

	case strings.HasPrefix(data, cbSkillsPage):
		page, err := strconv.Atoi(strings.TrimPrefix(data, cbSkillsPage))
		if err != nil || page < 0 {
			page = 0
		}
		r.answerCallback(ctx, cb.ID, "")
		r.showSkillsMenuAt(ctx, chatID, messageID, page)

	case strings.HasPrefix(data, cbSkillToggle):
		rest := strings.TrimPrefix(data, cbSkillToggle)
		pageStr, idxStr, ok := strings.Cut(rest, ":")
		page, err1 := strconv.Atoi(pageStr)
		idx, err2 := strconv.Atoi(idxStr)
		if !ok || err1 != nil || err2 != nil || page < 0 || idx < 0 {
			r.answerCallback(ctx, cb.ID, "Invalid selection")
			return
		}
		lib, err := r.skillLibrary(ctx)
		if err != nil {
			r.answerCallback(ctx, cb.ID, "Skill error")
			return
		}
		docs, err := lib.List()
		if err != nil {
			r.answerCallback(ctx, cb.ID, "Skill error")
			return
		}
		absIdx := page*skillsPerPage + idx
		if absIdx < 0 || absIdx >= len(docs) {
			r.answerCallback(ctx, cb.ID, "List changed; refreshing")
			r.showSkillsMenuAt(ctx, chatID, messageID, 0)
			return
		}
		target := docs[absIdx]
		nextEnabled := target.Disabled
		if err := skill.NewDisabledStore(r.dataDir).SetEnabled(target.Name, nextEnabled); err != nil {
			r.answerCallback(ctx, cb.ID, "Update failed")
			return
		}
		if refreshed, lErr := r.skillLibrary(ctx); lErr == nil {
			_ = refreshed.SyncWorkspaceLinks(r.config.Workspace)
		}
		if nextEnabled {
			r.answerCallback(ctx, cb.ID, chatText(lang, "skills.enabled_msg", target.Name))
		} else {
			r.answerCallback(ctx, cb.ID, chatText(lang, "skills.disabled_msg", target.Name))
		}
		r.showSkillsMenuAt(ctx, chatID, messageID, page)

	case strings.HasPrefix(data, cbSkillEnable):
		skillName := strings.TrimPrefix(data, cbSkillEnable)
		if err := skill.NewDisabledStore(r.dataDir).SetEnabled(skillName, true); err != nil {
			r.answerCallback(ctx, cb.ID, "Enable failed")
			return
		}
		if refreshed, lErr := r.skillLibrary(ctx); lErr == nil {
			_ = refreshed.SyncWorkspaceLinks(r.config.Workspace)
		}
		r.answerCallback(ctx, cb.ID, chatText(lang, "skills.enabled_msg", skillName))
		r.editControlMessage(ctx, chatID, messageID, chatText(lang, "skills.enabled_msg", skillName), nil)

	case data == cbUsage:
		r.answerCallback(ctx, cb.ID, "")
		r.editControlMessage(ctx, chatID, messageID, r.formatUsage(ctx, ""), r.mainKeyboard(ctx))

	case strings.HasPrefix(data, cbStopJob):
		jobID, err := strconv.ParseInt(strings.TrimPrefix(data, cbStopJob), 10, 64)
		if err != nil {
			r.answerCallback(ctx, cb.ID, "Invalid job ID")
			return
		}
		stopped := r.requestStopJob(jobID)
		if stopped {
			r.answerCallback(ctx, cb.ID, "Stopping task...")
		} else {
			r.answerCallback(ctx, cb.ID, "Task is no longer running.")
		}

	case strings.HasPrefix(data, cbMemUndo):
		revID, err := strconv.ParseInt(strings.TrimPrefix(data, cbMemUndo), 10, 64)
		if err != nil || revID <= 0 {
			r.answerCallback(ctx, cb.ID, "Invalid revision")
			return
		}
		rev, found, err := r.store.GetProfileRevision(ctx, revID)
		if err != nil || !found || rev.Kind != "memory" {
			r.answerCallback(ctx, cb.ID, "Revision not found")
			return
		}
		if err := os.WriteFile(filepath.Join(r.dataDir, "MEMORY.md"), []byte(rev.Content), 0o600); err != nil {
			r.answerCallback(ctx, cb.ID, "Undo failed")
			return
		}
		r.answerCallback(ctx, cb.ID, "Memory restored")
		r.editControlMessage(ctx, chatID, messageID, "Memory change undone.", nil)

	default:
		r.answerCallback(ctx, cb.ID, "Unknown action")
	}
}

func (r *Runtime) isLegacyReplyKeyboardCleared(ctx context.Context) bool {
	if r.store == nil {
		return true
	}
	var cleared bool
	found, err := r.store.GetState(ctx, legacyReplyKeyboardClearedKey, &cleared)
	return err == nil && found && cleared
}

func (r *Runtime) removeLegacyReplyKeyboard(ctx context.Context, chatID int64) {
	if r.telegram == nil || chatID == 0 {
		return
	}
	var msg *models.Message
	err := r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
		var sendErr error
		msg, sendErr = r.telegram.SendRichMessage(requestCtx, &tg.SendRichMessageParams{
			ChatID:              chatID,
			RichMessage:         plainRichMessage("Updated menu controls."),
			DisableNotification: true,
			ReplyMarkup:         models.ReplyKeyboardRemove{RemoveKeyboard: true},
		})
		return sendErr
	})
	if err != nil {
		return
	}
	if msg != nil && msg.ID > 0 {
		_ = r.telegramRequest(ctx, chatID, func(requestCtx context.Context) error {
			_, delErr := r.telegram.DeleteMessage(requestCtx, &tg.DeleteMessageParams{ChatID: chatID, MessageID: msg.ID})
			return delErr
		})
	}
	if r.store != nil {
		_ = r.store.SetState(ctx, legacyReplyKeyboardClearedKey, true)
	}
}

func (r *Runtime) clearLegacyReplyKeyboardOnce(ctx context.Context, chatID int64) {
	if r.isLegacyReplyKeyboardCleared(ctx) {
		return
	}
	r.removeLegacyReplyKeyboard(ctx, chatID)
}

func (r *Runtime) handleControlText(ctx context.Context, chatID int64, text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == legacyHideMenuButton {
		r.clearControlState()
		if _, err := r.sendRichMessage(ctx, chatID, plainRichMessage("Menu hidden. Use /menu to open inline controls."), models.ReplyKeyboardRemove{RemoveKeyboard: true}); err == nil {
			_ = r.store.SetState(ctx, legacyReplyKeyboardClearedKey, true)
		}
		return true
	}

	r.controlMu.Lock()
	state := r.control
	if state.mode == "custom-model" && !strings.HasPrefix(text, "/") {
		targetProvider, accountID := state.modelProvider, state.modelAccountID
		r.control = controlMenuState{}
		r.controlMu.Unlock()
		if strings.EqualFold(trimmed, "cancel") {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Model unchanged."), r.mainKeyboard(ctx))
			return true
		}
		r.applyMenuModel(ctx, chatID, targetProvider, accountID, trimmed)
		return true
	}
	if state.mode != "" {
		r.control = controlMenuState{}
	}
	r.controlMu.Unlock()

	switch {
	case strings.HasPrefix(trimmed, legacyProviderPrefix):
		r.removeLegacyReplyKeyboard(ctx, chatID)
		r.showProviderMenu(ctx, chatID)
		return true
	case strings.HasPrefix(trimmed, legacyModelPrefix), trimmed == legacyPrevModelsButton, trimmed == legacyNextModelsButton:
		r.removeLegacyReplyKeyboard(ctx, chatID)
		r.showModelMenu(ctx, chatID)
		return true
	case trimmed == legacyBackButton:
		r.removeLegacyReplyKeyboard(ctx, chatID)
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Provider, model, queue, and usage controls."), r.mainKeyboard(ctx))
		return true
	case trimmed == legacyDefaultModelButton:
		r.removeLegacyReplyKeyboard(ctx, chatID)
		selected, _ := r.selection(ctx)
		accountID := ""
		if selected == "antigravity" {
			accountID = r.safeAntigravityAccount(ctx)
		}
		r.applyMenuModel(ctx, chatID, selected, accountID, "")
		return true
	case trimmed == legacyEnterModelButton:
		r.removeLegacyReplyKeyboard(ctx, chatID)
		selected, _ := r.selection(ctx)
		accountID := ""
		if selected == "antigravity" {
			accountID = r.safeAntigravityAccount(ctx)
		}
		r.controlMu.Lock()
		r.control = controlMenuState{mode: "custom-model", modelProvider: selected, modelAccountID: accountID}
		r.controlMu.Unlock()
		markup := models.InlineKeyboardMarkup{
			InlineKeyboard: [][]models.InlineKeyboardButton{
				{{Text: "Use provider default", CallbackData: cbDefaultMod}, {Text: "Cancel", CallbackData: cbMenu}},
			},
		}
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Send a model ID (one line, up to 128 characters) for the selected provider."), markup)
		return true
	}
	return false
}

func (r *Runtime) showProviderMenu(ctx context.Context, chatID int64) {
	r.showProviderMenuAt(ctx, chatID, 0)
}

func (r *Runtime) showProviderMenuAt(ctx context.Context, chatID int64, messageID int) {
	selected, _ := r.selection(ctx)
	selectedAccountID := ""
	if selected == "antigravity" {
		selectedAccountID = r.safeAntigravityAccount(ctx)
	}
	var rows [][]models.InlineKeyboardButton
	var currentRow []models.InlineKeyboardButton
	pushButton := func(btn models.InlineKeyboardButton) {
		currentRow = append(currentRow, btn)
		if len(currentRow) == 2 {
			rows = append(rows, currentRow)
			currentRow = nil
		}
	}

	count := 0
	for _, name := range provider.SupportedNames() {
		canonical := provider.CanonicalName(name)
		if canonical == "antigravity" {
			continue
		}
		if !provider.Available(name) {
			continue
		}
		label := displayProviderName(canonical)
		if canonical == selected {
			label = "✓ " + label
		}
		pushButton(models.InlineKeyboardButton{Text: label, CallbackData: cbSetProvider + canonical})
		count++
	}
	agyAccounts, err := antigravity.Accounts(r.serviceDataDir)
	if err != nil {
		r.editControlMessage(ctx, chatID, messageID, "Could not load Antigravity accounts: "+err.Error(), r.mainKeyboard(ctx))
		return
	}
	if provider.Available("agy") {
		for _, account := range agyAccounts {
			label := "agy · " + shortLabel(account.Name, 24)
			if selected == "antigravity" && selectedAccountID == account.ID {
				label = "✓ " + label
			}
			cbKey := "default"
			if account.ID != "" {
				cbKey = account.ID
				if len(cbKey) > 16 {
					cbKey = cbKey[:16]
				}
			}
			pushButton(models.InlineKeyboardButton{Text: label, CallbackData: cbSetAgyAcct + cbKey})
			count++
		}
	}
	if len(currentRow) > 0 {
		rows = append(rows, currentRow)
	}
	if count == 0 {
		r.editControlMessage(ctx, chatID, messageID, "No supported provider CLI is available on this service PATH.", r.mainKeyboard(ctx))
		return
	}
	rows = append(rows, []models.InlineKeyboardButton{{Text: "← Back", CallbackData: cbMenu}})
	markup := models.InlineKeyboardMarkup{InlineKeyboard: rows}
	r.editControlMessage(ctx, chatID, messageID, "Choose a provider and, for agy, the Google account.", markup)
}

func (r *Runtime) loadModelCatalog(ctx context.Context, selected, agyAccountID string) ([]provider.Model, error) {
	if selected == "pi" {
		if _, err := preparePiAgentProfile(r.dataDir); err != nil {
			return nil, err
		}
	}
	adapter, err := newProviderForAccount(selected, r.dataDir, r.serviceDataDir, agyAccountID)
	if err != nil {
		return nil, err
	}
	catalog, ok := adapter.(provider.ModelCatalog)
	if !ok {
		return nil, fmt.Errorf("provider %s does not expose a model catalog", selected)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return catalog.Models(lookupCtx, r.config.Workspace)
}

func (r *Runtime) showModelMenu(ctx context.Context, chatID int64) {
	r.showModelMenuAt(ctx, chatID, 0, 0)
}

func (r *Runtime) showModelMenuAt(ctx context.Context, chatID int64, messageID int, page int) {
	selected, _ := r.selection(ctx)
	agyAccountID := ""
	if selected == "antigravity" {
		agyAccountID = r.safeAntigravityAccount(ctx)
	}
	var available []provider.Model
	r.controlMu.Lock()
	if page > 0 && r.control.modelProvider == selected && r.control.modelAccountID == agyAccountID && len(r.control.models) > 0 {
		available = r.control.models
	}
	r.controlMu.Unlock()
	if len(available) == 0 {
		var err error
		available, err = r.loadModelCatalog(ctx, selected, agyAccountID)
		if err != nil {
			slog.Warn("load provider model catalog", "bot", r.config.ID, "provider", selected, "error", r.redact(err.Error()))
			r.showCustomModelInputAt(ctx, chatID, messageID, selected, agyAccountID, "Could not load the provider model catalog. Enter a model ID or choose the provider default.")
			return
		}
	}
	if len(available) == 0 {
		r.showCustomModelInputAt(ctx, chatID, messageID, selected, agyAccountID, "No model catalog was returned. Enter a model ID or choose the provider default.")
		return
	}
	r.controlMu.Lock()
	r.control = controlMenuState{models: available, modelProvider: selected, modelAccountID: agyAccountID}
	r.controlMu.Unlock()
	r.showModelPageAt(ctx, chatID, messageID, selected, agyAccountID, available, page)
}

func (r *Runtime) showCustomModelInputAt(ctx context.Context, chatID int64, messageID int, selected, accountID, message string) {
	r.controlMu.Lock()
	r.control = controlMenuState{mode: "custom-model", modelProvider: selected, modelAccountID: accountID}
	r.controlMu.Unlock()
	markup := models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{
			{{Text: "Enter model ID", CallbackData: cbCustomMod}, {Text: "Use provider default", CallbackData: cbDefaultMod}},
			{{Text: "← Back", CallbackData: cbMenu}},
		},
	}
	r.editControlMessage(ctx, chatID, messageID, message, markup)
}

func (r *Runtime) showModelPageAt(ctx context.Context, chatID int64, messageID int, providerName, accountID string, modelsList []provider.Model, page int) {
	if page < 0 {
		page = 0
	}
	maxPage := (len(modelsList) - 1) / modelsPerPage
	if maxPage < 0 {
		maxPage = 0
	}
	if page > maxPage {
		page = maxPage
	}
	selectedModel, _ := r.modelForProvider(ctx, providerName, accountID)
	start := page * modelsPerPage
	end := min(start+modelsPerPage, len(modelsList))
	rows := make([][]models.InlineKeyboardButton, 0, end-start+4)
	for index := start; index < end; index++ {
		model := modelsList[index]
		name := model.Name
		if name == "" {
			name = model.ID
		}
		label := fmt.Sprintf("%d · %s", index+1, shortLabel(name, 42))
		if selectedModel == model.ID {
			label = "✓ " + label
		}
		cbData := cbSetModel + model.ID
		if len(cbData) > 64 {
			cbData = fmt.Sprintf("%s%d:%d", cbSetModelIdx, page, index-start)
		}
		rows = append(rows, []models.InlineKeyboardButton{{Text: label, CallbackData: cbData}})
	}
	var nav []models.InlineKeyboardButton
	if page > 0 {
		nav = append(nav, models.InlineKeyboardButton{Text: "← Prev", CallbackData: cbModelsPage + strconv.Itoa(page-1)})
	}
	if page < maxPage {
		nav = append(nav, models.InlineKeyboardButton{Text: "Next →", CallbackData: cbModelsPage + strconv.Itoa(page+1)})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, []models.InlineKeyboardButton{
		{Text: "Enter model ID", CallbackData: cbCustomMod},
		{Text: "Default", CallbackData: cbDefaultMod},
	})
	rows = append(rows, []models.InlineKeyboardButton{{Text: "← Back", CallbackData: cbMenu}})
	markup := models.InlineKeyboardMarkup{InlineKeyboard: rows}
	r.editControlMessage(ctx, chatID, messageID, fmt.Sprintf("Choose a model reported by %s · page %d of %d.", r.providerDisplayNameForAccount(providerName, accountID), page+1, maxPage+1), markup)
}

func (r *Runtime) applyMenuProvider(ctx context.Context, chatID int64, target, accountID string) {
	reply := r.applyMenuProviderResult(ctx, target, accountID)
	_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(reply), r.mainKeyboard(ctx))
}

func (r *Runtime) applyMenuProviderResult(ctx context.Context, target, accountID string) string {
	current, _ := r.selection(ctx)
	currentAccountID := ""
	if current == "antigravity" {
		currentAccountID = r.safeAntigravityAccount(ctx)
	}
	if current == target && currentAccountID == accountID {
		return "Provider is already " + r.providerDisplayNameForAccount(current, currentAccountID) + "."
	}
	if _, err := newProviderForAccount(target, r.dataDir, r.serviceDataDir, accountID); err != nil {
		return "Provider unavailable: " + err.Error()
	}
	model, err := r.modelForProvider(ctx, target, accountID)
	if err != nil {
		return "Could not load model selection."
	}
	agyHome := ""
	if target == "antigravity" {
		agyHome, err = antigravity.ProfileDirectory(r.serviceDataDir, accountID)
		if err != nil {
			return "Could not load the selected Antigravity account."
		}
	}
	if err := checkProviderAuthentication(target, model, agyHome); err != nil {
		return "Provider authentication check failed: " + r.redact(err.Error())
	}
	if target == "pi" && !r.isProviderTurnActive("pi") {
		if err := removePiSession(r.dataDir); err != nil {
			return "Could not start a fresh Pi session: " + err.Error()
		}
	}
	if target == "antigravity" {
		err = r.store.SwitchAntigravityAccount(ctx, accountID)
	} else {
		err = r.store.SwitchProvider(ctx, target)
	}
	if err != nil {
		return "Could not save provider selection."
	}
	return "Provider switched to " + r.providerDisplayNameForAccount(target, accountID) + ". The next task will use the saved conversation history."
}

func removePiSession(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, "sessions", "pi.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (r *Runtime) applyMenuModel(ctx context.Context, chatID int64, providerName, accountID, model string) {
	reply := r.applyMenuModelResult(ctx, providerName, accountID, model)
	_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(reply), r.mainKeyboard(ctx))
}

func (r *Runtime) applyMenuModelResult(ctx context.Context, providerName, accountID, model string) string {
	if len([]rune(model)) > 128 || strings.ContainsAny(model, "\r\n") {
		return "Model ID must be at most 128 characters on one line. Try again."
	}
	var err error
	key := modelStateKey(providerName, accountID)
	if model == "" {
		err = r.store.DeleteState(ctx, key)
	} else {
		err = r.store.SetState(ctx, key, model)
	}
	if err != nil {
		return "Could not save model selection."
	}
	if model == "" {
		model = "provider default"
	}
	return fmt.Sprintf("Using %s · %s for the next task.", r.providerDisplayNameForAccount(providerName, accountID), model)
}

func (r *Runtime) providerDisplayName(ctx context.Context, name string) string {
	if name != "antigravity" {
		return displayProviderName(name)
	}
	return r.providerDisplayNameForAccount(name, r.safeAntigravityAccount(ctx))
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
	_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(message), r.mainKeyboard(ctx))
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
