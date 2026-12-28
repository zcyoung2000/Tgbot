package webapp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"tgbot/internal/doctor"
	"tgbot/internal/mcpserver"
	"tgbot/internal/schedule"
	"tgbot/internal/skill"
	"tgbot/internal/store"
)

//go:embed static/*
var staticFS embed.FS

const (
	maxJSONBodyBytes   = 512 * 1024
	maxMemoryBytes     = 256 * 1024
	maxSoulBytes       = 32 * 1024
	maxFilePreviewByte = 128 * 1024
	maxFileEntries     = 200
)

type Server struct {
	backend  Backend
	sessions *sessionStore
	mux      *http.ServeMux
	nowFn    func() time.Time
}

func NewServer(backend Backend) *Server {
	s := &Server{
		backend:  backend,
		sessions: newSessionStore(SessionTTL),
		mux:      http.NewServeMux(),
		nowFn:    time.Now,
	}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "no-referrer")
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) registerRoutes() {
	sub, _ := fs.Sub(staticFS, "static")
	fileServer := http.FileServer(http.FS(sub))
	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "missing ui asset", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	})
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		fileServer.ServeHTTP(w, r)
	})))

	s.mux.HandleFunc("POST /api/auth", s.handleAuth)

	// Per-bot endpoints
	s.mux.HandleFunc("GET /api/bots/{id}/overview", s.handleOverview)
	s.mux.HandleFunc("GET /api/bots/{id}/models", s.handleModels)
	s.mux.HandleFunc("POST /api/bots/{id}/provider", s.handleSwitchProvider)
	s.mux.HandleFunc("POST /api/bots/{id}/model", s.handleSetModel)
	s.mux.HandleFunc("POST /api/bots/{id}/stop", s.handleStop)
	s.mux.HandleFunc("POST /api/bots/{id}/clear", s.handleClear)
	s.mux.HandleFunc("GET /api/bots/{id}/queue", s.handleQueue)
	s.mux.HandleFunc("POST /api/bots/{id}/queue/{jobId}/cancel", s.handleCancelQueuedJob)
	s.mux.HandleFunc("POST /api/bots/{id}/outbox/retry", s.handleRetryOutbox)
	s.mux.HandleFunc("GET /api/bots/{id}/usage", s.handleUsage)

	s.mux.HandleFunc("GET /api/bots/{id}/schedules", s.handleListSchedules)
	s.mux.HandleFunc("POST /api/bots/{id}/schedules", s.handleCreateSchedule)
	s.mux.HandleFunc("POST /api/bots/{id}/schedules/{sid}/pause", s.handlePauseSchedule)
	s.mux.HandleFunc("POST /api/bots/{id}/schedules/{sid}/resume", s.handleResumeSchedule)
	s.mux.HandleFunc("POST /api/bots/{id}/schedules/{sid}/run", s.handleRunScheduleNow)
	s.mux.HandleFunc("DELETE /api/bots/{id}/schedules/{sid}", s.handleDeleteSchedule)
	s.mux.HandleFunc("GET /api/bots/{id}/schedules/{sid}/runs", s.handleScheduleRuns)
	s.mux.HandleFunc("POST /api/bots/{id}/schedules/runs/{runId}/cancel", s.handleCancelScheduleRun)

	s.mux.HandleFunc("GET /api/bots/{id}/search", s.handleSearchMessages)
	s.mux.HandleFunc("GET /api/bots/{id}/prompt-preview", s.handlePromptPreview)
	s.mux.HandleFunc("PUT /api/bots/{id}/settings/auto-memory", s.handleSetAutoMemory)
	s.mux.HandleFunc("PUT /api/bots/{id}/settings/voice", s.handleSetVoiceReply)
	s.mux.HandleFunc("PUT /api/bots/{id}/settings/turn-summary", s.handleSetTurnSummary)
	s.mux.HandleFunc("PUT /api/bots/{id}/settings/chat-lang", s.handleSetChatLang)

	s.mux.HandleFunc("GET /api/bots/{id}/memory", s.handleGetMemory)
	s.mux.HandleFunc("PUT /api/bots/{id}/memory", s.handlePutMemory)
	s.mux.HandleFunc("GET /api/bots/{id}/memory/history", s.handleMemoryHistory)
	s.mux.HandleFunc("POST /api/bots/{id}/memory/revert", s.handleRevertMemory)
	s.mux.HandleFunc("GET /api/bots/{id}/soul", s.handleGetSoul)
	s.mux.HandleFunc("PUT /api/bots/{id}/soul", s.handlePutSoul)
	s.mux.HandleFunc("GET /api/bots/{id}/soul/history", s.handleSoulHistory)
	s.mux.HandleFunc("POST /api/bots/{id}/soul/revert", s.handleRevertSoul)

	s.mux.HandleFunc("GET /api/bots/{id}/skills", s.handleListSkills)
	s.mux.HandleFunc("GET /api/bots/{id}/skills/{name}", s.handleGetSkill)
	s.mux.HandleFunc("PUT /api/bots/{id}/skills/{name}", s.handlePutSkill)
	s.mux.HandleFunc("PUT /api/bots/{id}/skills/{name}/enabled", s.handleSetSkillEnabled)
	s.mux.HandleFunc("DELETE /api/bots/{id}/skills/{name}", s.handleDeleteSkill)
	s.mux.HandleFunc("GET /api/bots/{id}/skills/{name}/files", s.handleListSkillFiles)
	s.mux.HandleFunc("GET /api/bots/{id}/skills/{name}/file", s.handleGetSkillFile)
	s.mux.HandleFunc("PUT /api/bots/{id}/skills/{name}/file", s.handlePutSkillFile)
	s.mux.HandleFunc("DELETE /api/bots/{id}/skills/{name}/file", s.handleDeleteSkillFile)

	s.mux.HandleFunc("GET /api/bots/{id}/mcp", s.handleListMCP)
	s.mux.HandleFunc("POST /api/bots/{id}/mcp", s.handleAddMCP)
	s.mux.HandleFunc("PUT /api/bots/{id}/mcp/{name}", s.handleUpdateMCP)
	s.mux.HandleFunc("PUT /api/bots/{id}/mcp/{name}/enabled", s.handleSetMCPEnabled)
	s.mux.HandleFunc("POST /api/bots/{id}/mcp/{name}/test", s.handleTestMCP)
	s.mux.HandleFunc("DELETE /api/bots/{id}/mcp/{name}", s.handleDeleteMCP)
	s.mux.HandleFunc("POST /api/bots/{id}/mcp/import", s.handleImportMCP)

	s.mux.HandleFunc("GET /api/bots/{id}/webhooks", s.handleListWebhooks)
	s.mux.HandleFunc("POST /api/bots/{id}/webhooks", s.handleCreateWebhook)
	s.mux.HandleFunc("DELETE /api/bots/{id}/webhooks/{wid}", s.handleDeleteWebhook)
	s.mux.HandleFunc("POST /api/webhooks/{botId}/{webhookId}", s.handleTriggerWebhook)

	s.mux.HandleFunc("GET /api/bots/{id}/files", s.handleListFiles)
	s.mux.HandleFunc("GET /api/bots/{id}/files/preview", s.handlePreviewFile)
	s.mux.HandleFunc("POST /api/bots/{id}/files/send", s.handleSendFile)

	s.mux.HandleFunc("GET /api/bots/{id}/events", s.handleEvents)

	// Manager-only endpoints
	s.mux.HandleFunc("GET /api/manager/bots", s.handleManagerBots)
	s.mux.HandleFunc("POST /api/manager/bots/{targetId}/stop", s.handleManagerStopBot)
	s.mux.HandleFunc("POST /api/manager/bots/{targetId}/restart", s.handleManagerRestartBot)
	s.mux.HandleFunc("POST /api/manager/reload", s.handleManagerReload)
	s.mux.HandleFunc("GET /api/manager/doctor", s.handleManagerDoctor)
	s.mux.HandleFunc("GET /api/manager/skills/global", s.handleManagerListGlobalSkills)
	s.mux.HandleFunc("GET /api/manager/skills/global/{name}", s.handleManagerGetGlobalSkill)
	s.mux.HandleFunc("PUT /api/manager/skills/global/{name}", s.handleManagerPutGlobalSkill)
	s.mux.HandleFunc("DELETE /api/manager/skills/global/{name}", s.handleManagerDeleteGlobalSkill)
	s.mux.HandleFunc("GET /api/manager/skills/global/{name}/files", s.handleManagerListGlobalSkillFiles)
	s.mux.HandleFunc("GET /api/manager/skills/global/{name}/file", s.handleManagerGetGlobalSkillFile)
	s.mux.HandleFunc("PUT /api/manager/skills/global/{name}/file", s.handleManagerPutGlobalSkillFile)
	s.mux.HandleFunc("DELETE /api/manager/skills/global/{name}/file", s.handleManagerDeleteGlobalSkillFile)
	s.mux.HandleFunc("POST /api/manager/skills/promote", s.handleManagerPromoteSkill)
	s.mux.HandleFunc("POST /api/manager/skills/copy", s.handleManagerCopySkill)

	s.mux.HandleFunc("GET /api/manager/mcp/global", s.handleManagerListGlobalMCP)
	s.mux.HandleFunc("POST /api/manager/mcp/global", s.handleManagerAddGlobalMCP)
	s.mux.HandleFunc("PUT /api/manager/mcp/global/{name}", s.handleManagerUpdateGlobalMCP)
	s.mux.HandleFunc("DELETE /api/manager/mcp/global/{name}", s.handleManagerDeleteGlobalMCP)
	s.mux.HandleFunc("POST /api/manager/mcp/global/{name}/test", s.handleManagerTestGlobalMCP)
	s.mux.HandleFunc("POST /api/manager/mcp/global/import", s.handleManagerImportGlobalMCP)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(target); err != nil {
		return errors.New("invalid JSON request body")
	}
	return nil
}

func extractToken(r *http.Request, allowQuery bool) string {
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if allowQuery {
		return strings.TrimSpace(r.URL.Query().Get("token"))
	}
	return ""
}

func (s *Server) requireSession(w http.ResponseWriter, r *http.Request, allowQuery bool) (Session, bool) {
	sess, ok := s.sessions.get(extractToken(r, allowQuery))
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return Session{}, false
	}
	return sess, true
}

func (s *Server) requireBotAccess(w http.ResponseWriter, r *http.Request, allowQuery bool) (Session, BotHandle, bool) {
	sess, ok := s.requireSession(w, r, allowQuery)
	if !ok {
		return Session{}, nil, false
	}
	targetID := r.PathValue("id")
	if targetID == "" {
		writeError(w, http.StatusBadRequest, "missing bot id")
		return Session{}, nil, false
	}
	if targetID != sess.BotID {
		if !sess.IsManager {
			writeError(w, http.StatusForbidden, "forbidden: cannot access another bot")
			return Session{}, nil, false
		}
		_, ownerID, _, exists := s.backend.BotAuthInfo(targetID)
		if !exists || ownerID != sess.OwnerID {
			writeError(w, http.StatusForbidden, "forbidden: target bot not accessible")
			return Session{}, nil, false
		}
	}
	handle, ok := s.backend.BotHandle(targetID)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "bot is not currently running")
		return Session{}, nil, false
	}
	return sess, handle, true
}

func (s *Server) requireManager(w http.ResponseWriter, r *http.Request) (Session, bool) {
	sess, ok := s.requireSession(w, r, false)
	if !ok {
		return Session{}, false
	}
	if !sess.IsManager {
		writeError(w, http.StatusForbidden, "manager bot access required")
		return Session{}, false
	}
	return sess, true
}

func (s *Server) handleAuth(w http.ResponseWriter, r *http.Request) {
	var input struct {
		BotID    string `json:"botId"`
		InitData string `json:"initData"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	botID := strings.TrimSpace(input.BotID)
	if botID == "" {
		writeError(w, http.StatusBadRequest, "botId is required")
		return
	}
	token, ownerID, isManager, exists := s.backend.BotAuthInfo(botID)
	if !exists || token == "" {
		writeError(w, http.StatusNotFound, "unknown bot")
		return
	}
	user, err := VerifyInitData(input.InitData, token, s.nowFn(), InitDataMaxAge)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if user.ID != ownerID {
		writeError(w, http.StatusForbidden, "only the bot owner may access this dashboard")
		return
	}
	sess, err := s.sessions.create(botID, ownerID, isManager, user)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create session")
		return
	}
	slog.Info("webapp authenticated", "bot", botID, "manager", isManager, "user", user.ID)
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, handle.Snapshot(r.Context()))
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	providerName := strings.TrimSpace(r.URL.Query().Get("provider"))
	accountID := strings.TrimSpace(r.URL.Query().Get("account"))
	models, err := handle.ModelsCatalog(r.Context(), providerName, accountID)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) handleSwitchProvider(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Provider  string `json:"provider"`
		AccountID string `json:"accountId"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	msg, err := handle.SwitchProviderAndAccount(r.Context(), input.Provider, input.AccountID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "switch_provider", "bot", r.PathValue("id"), "by", sess.User.ID, "provider", input.Provider)
	writeJSON(w, http.StatusOK, map[string]any{"message": msg, "overview": handle.Snapshot(r.Context())})
}

func (s *Server) handleSetModel(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Provider  string `json:"provider"`
		AccountID string `json:"accountId"`
		Model     string `json:"model"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := handle.SetModelOverride(r.Context(), input.Provider, input.AccountID, strings.TrimSpace(input.Model)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "set_model", "bot", r.PathValue("id"), "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]any{"overview": handle.Snapshot(r.Context())})
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	stopped := handle.StopActiveJob()
	slog.Info("webapp mutation", "action", "stop_job", "bot", r.PathValue("id"), "by", sess.User.ID, "stopped", stopped)
	writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped})
}

func (s *Server) handleClear(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Reset bool `json:"reset"`
	}
	if r.Body != nil {
		_ = decodeJSON(w, r, &input)
	}
	msg, err := handle.ClearConversationState(r.Context(), input.Reset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "clear", "bot", r.PathValue("id"), "by", sess.User.ID, "reset", input.Reset)
	writeJSON(w, http.StatusOK, map[string]string{"message": msg})
}

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	ctx := r.Context()
	snap := handle.Snapshot(ctx)
	queued, err := handle.Store().QueuedJobs(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	undelivered, err := handle.Store().UndeliveredJobs(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	type jobView struct {
		ID               int64  `json:"id"`
		Source           string `json:"source"`
		Kind             string `json:"kind"`
		Text             string `json:"text"`
		CreatedAt        string `json:"createdAt"`
		DeliveryAttempts int    `json:"deliveryAttempts,omitempty"`
		DeliveryRetryAt  string `json:"deliveryRetryAt,omitempty"`
		DeliveryError    string `json:"deliveryError,omitempty"`
	}
	qViews := make([]jobView, 0, len(queued))
	for _, j := range queued {
		qViews = append(qViews, jobView{ID: j.ID, Source: j.Source, Kind: j.Kind, Text: j.Text, CreatedAt: j.CreatedAt})
	}
	uViews := make([]jobView, 0, len(undelivered))
	for _, j := range undelivered {
		uViews = append(uViews, jobView{
			ID: j.ID, Source: j.Source, Kind: j.Kind, Text: j.Text, CreatedAt: j.CreatedAt,
			DeliveryAttempts: j.DeliveryAttempts, DeliveryRetryAt: j.DeliveryRetryAt, DeliveryError: j.DeliveryError,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active": map[string]any{
			"jobId":      snap.ActiveJobID,
			"elapsedSec": snap.ActiveElapsedSec,
			"action":     snap.ActiveAction,
			"steps":      snap.ActiveSteps,
		},
		"queued":      qViews,
		"undelivered": uViews,
	})
}

func (s *Server) handleCancelQueuedJob(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	jobID, err := strconv.ParseInt(r.PathValue("jobId"), 10, 64)
	if err != nil || jobID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid job id")
		return
	}
	cancelled, err := handle.Store().CancelQueuedJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "cancel_queued_job", "bot", r.PathValue("id"), "by", sess.User.ID, "job", jobID)
	writeJSON(w, http.StatusOK, map[string]bool{"cancelled": cancelled})
}

func (s *Server) handleRetryOutbox(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	handle.RetryUndeliveredNow(r.Context())
	slog.Info("webapp mutation", "action", "retry_outbox", "bot", r.PathValue("id"), "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	ctx := r.Context()
	now := s.nowFn().UTC()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	period := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("period")))
	var selectedSince time.Time
	switch period {
	case "today":
		selectedSince = todayStart
	case "week", "7d":
		selectedSince = now.Add(-7 * 24 * time.Hour)
	case "month", "30d":
		selectedSince = now.Add(-30 * 24 * time.Hour)
	default:
		period = "all"
	}
	selected, err := handle.Store().UsageSummary(ctx, selectedSince)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	daily, err := handle.Store().DailyUsage(ctx, 14)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if selected.ByProvider == nil {
		selected.ByProvider = []store.UsageTotals{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"period":   period,
		"selected": selected,
		"daily":    daily,
		"caps":     handle.UsageCapStatus(ctx),
	})
}

func (s *Server) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	tasks, err := handle.Store().ListScheduledTasks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tasks == nil {
		tasks = []store.ScheduledTask{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": tasks})
}

func (s *Server) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Name              string `json:"name"`
		Kind              string `json:"kind"`
		Payload           string `json:"payload"`
		ScheduleKind      string `json:"scheduleKind"`
		ScheduleSpec      string `json:"scheduleSpec"`
		Timezone          string `json:"timezone"`
		MisfirePolicy     string `json:"misfirePolicy"`
		Model             string `json:"model"`
		PrecheckCmd       string `json:"precheckCmd"`
		SilentIfEmpty     bool   `json:"silentIfEmpty"`
		IsolatedSession   *bool  `json:"isolatedSession"`
		RememberLastRun   bool   `json:"rememberLastRun"`
		CatchUpMaxMinutes int    `json:"catchUpMaxMinutes"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	kind := strings.ToLower(strings.TrimSpace(input.Kind))
	if kind == "agent" {
		kind = "agent_turn"
	}
	if kind != "reminder" && kind != "agent_turn" {
		writeError(w, http.StatusBadRequest, "kind must be reminder or agent_turn")
		return
	}
	name := strings.TrimSpace(input.Name)
	payload := strings.TrimSpace(input.Payload)
	if name == "" || payload == "" {
		writeError(w, http.StatusBadRequest, "name and payload are required")
		return
	}
	tz := strings.TrimSpace(input.Timezone)
	if tz == "" {
		tz = strings.TrimSpace(handle.Config().Timezone)
	}
	tz, _, err := schedule.ParseTimezone(tz)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	misfire := strings.TrimSpace(input.MisfirePolicy)
	if misfire == "" {
		misfire = "run_once"
	}
	if misfire != "run_once" && misfire != "skip" {
		writeError(w, http.StatusBadRequest, "misfirePolicy must be run_once or skip")
		return
	}
	nextUTC, err := schedule.ValidateSpec(input.ScheduleKind, input.ScheduleSpec, tz, s.nowFn().UTC())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	isolated := true
	if input.IsolatedSession != nil {
		isolated = *input.IsolatedSession
	}
	catchUp := input.CatchUpMaxMinutes
	if catchUp <= 0 {
		catchUp = schedule.DefaultCatchUpMaxMinutes
	}
	task := store.ScheduledTask{
		ID:                schedule.NewID("sch"),
		Name:              name,
		Kind:              kind,
		Payload:           payload,
		ScheduleKind:      input.ScheduleKind,
		ScheduleSpec:      strings.TrimSpace(input.ScheduleSpec),
		Timezone:          tz,
		NextRunAt:         nextUTC.UTC().Format(time.RFC3339Nano),
		Enabled:           true,
		MisfirePolicy:     misfire,
		OverlapPolicy:     "skip",
		Model:             strings.TrimSpace(input.Model),
		PrecheckCmd:       strings.TrimSpace(input.PrecheckCmd),
		SilentIfEmpty:     input.SilentIfEmpty,
		IsolatedSession:   isolated,
		RememberLastRun:   input.RememberLastRun,
		CatchUpMaxMinutes: catchUp,
	}
	if err := handle.Store().CreateScheduledTask(r.Context(), task); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	handle.WakeScheduler()
	slog.Info("webapp mutation", "action", "create_schedule", "bot", r.PathValue("id"), "by", sess.User.ID, "schedule", task.ID)
	writeJSON(w, http.StatusCreated, task)
}

func (s *Server) handlePauseSchedule(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	updated, err := handle.Store().SetScheduledTaskEnabled(r.Context(), sid, false, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	handle.WakeScheduler()
	slog.Info("webapp mutation", "action", "pause_schedule", "bot", r.PathValue("id"), "by", sess.User.ID, "schedule", sid)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleResumeSchedule(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	task, found, err := handle.Store().GetScheduledTask(r.Context(), sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	nextUTC, _, hasNext, err := schedule.NextOccurrence(task.ScheduleKind, task.ScheduleSpec, task.Timezone, s.nowFn().UTC())
	if err != nil || !hasNext {
		writeError(w, http.StatusBadRequest, "schedule has no future occurrence to resume")
		return
	}
	updated, err := handle.Store().SetScheduledTaskEnabled(r.Context(), sid, true, nextUTC.Format(time.RFC3339Nano))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	handle.WakeScheduler()
	slog.Info("webapp mutation", "action", "resume_schedule", "bot", r.PathValue("id"), "by", sess.User.ID, "schedule", sid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "nextRunAt": nextUTC.Format(time.RFC3339)})
}

func (s *Server) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	deleted, err := handle.Store().DeleteScheduledTask(r.Context(), sid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	handle.WakeScheduler()
	slog.Info("webapp mutation", "action", "delete_schedule", "bot", r.PathValue("id"), "by", sess.User.ID, "schedule", sid)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleScheduleRuns(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	runs, err := handle.Store().ListScheduledRuns(r.Context(), r.PathValue("sid"), 25)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if runs == nil {
		runs = []store.ScheduledRun{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleCancelScheduleRun(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	runID := r.PathValue("runId")
	jobID, status, cancelled, err := handle.Store().CancelScheduledRun(r.Context(), runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !cancelled && status == "running" && jobID > 0 {
		cancelled = handle.StopActiveJob()
	}
	slog.Info("webapp mutation", "action", "cancel_schedule_run", "bot", r.PathValue("id"), "by", sess.User.ID, "run", runID)
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled, "status": status})
}

func (s *Server) handleGetMemory(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	path := filepath.Join(handle.DataDir(), "MEMORY.md")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, map[string]string{"content": ""})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": string(data)})
}

func (s *Server) handleRunScheduleNow(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	sid := r.PathValue("sid")
	run, err := handle.RunScheduledTaskNow(r.Context(), sid)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "run_schedule_now", "bot", r.PathValue("id"), "by", sess.User.ID, "schedule", sid, "run", run.ID)
	writeJSON(w, http.StatusAccepted, run)
}

func (s *Server) handleSearchMessages(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}
	results, err := handle.Store().SearchMessages(r.Context(), q, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) handlePromptPreview(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, handle.PreviewSystemPrompt(r.Context()))
}

func (s *Server) handleSetAutoMemory(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := handle.SetAutoMemory(r.Context(), input.Enabled); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "set_auto_memory", "bot", r.PathValue("id"), "by", sess.User.ID, "enabled", input.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "overview": handle.Snapshot(r.Context())})
}

func (s *Server) handleSetVoiceReply(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := handle.SetVoiceReply(r.Context(), input.Enabled); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "set_voice_reply", "bot", r.PathValue("id"), "by", sess.User.ID, "enabled", input.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "overview": handle.Snapshot(r.Context())})
}

func (s *Server) handleSetTurnSummary(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := handle.SetTurnSummary(r.Context(), input.Enabled); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "set_turn_summary", "bot", r.PathValue("id"), "by", sess.User.ID, "enabled", input.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "overview": handle.Snapshot(r.Context())})
}

func (s *Server) handleSetChatLang(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Lang string `json:"lang"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := handle.SetChatLang(r.Context(), input.Lang); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "set_chat_lang", "bot", r.PathValue("id"), "by", sess.User.ID, "lang", input.Lang)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "overview": handle.Snapshot(r.Context())})
}

func (s *Server) handlePutMemory(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(input.Content) > maxMemoryBytes {
		writeError(w, http.StatusBadRequest, "MEMORY.md exceeds 256 KiB limit")
		return
	}
	path := filepath.Join(handle.DataDir(), "MEMORY.md")
	if prev, readErr := os.ReadFile(path); readErr == nil && string(prev) != input.Content {
		_, _ = handle.Store().SaveProfileRevision(r.Context(), "memory", string(prev), "webapp")
	}
	if err := atomicWriteFile(path, []byte(input.Content), 0o600); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "update_memory", "bot", r.PathValue("id"), "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMemoryHistory(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	revs, err := handle.Store().ListProfileRevisions(r.Context(), "memory", 30)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revisions": revs})
}

func (s *Server) handleRevertMemory(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		ID int64 `json:"id"`
	}
	if err := decodeJSON(w, r, &input); err != nil || input.ID <= 0 {
		writeError(w, http.StatusBadRequest, "valid revision id is required")
		return
	}
	rev, found, err := handle.Store().GetProfileRevision(r.Context(), input.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found || rev.Kind != "memory" {
		writeError(w, http.StatusNotFound, "revision not found")
		return
	}
	path := filepath.Join(handle.DataDir(), "MEMORY.md")
	if prev, readErr := os.ReadFile(path); readErr == nil && string(prev) != rev.Content {
		_, _ = handle.Store().SaveProfileRevision(r.Context(), "memory", string(prev), "webapp-revert")
	}
	if err := atomicWriteFile(path, []byte(rev.Content), 0o600); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "revert_memory", "bot", r.PathValue("id"), "by", sess.User.ID, "rev", input.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "content": rev.Content})
}

func (s *Server) handleGetSoul(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"soul": handle.Config().Soul})
}

func (s *Server) handlePutSoul(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Soul string `json:"soul"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(input.Soul) > maxSoulBytes {
		writeError(w, http.StatusBadRequest, "soul exceeds 32 KiB limit")
		return
	}
	botID := r.PathValue("id")
	if prev := handle.Config().Soul; prev != input.Soul {
		_, _ = handle.Store().SaveProfileRevision(r.Context(), "soul", prev, "webapp")
	}
	if err := s.backend.UpdateBotSoul(botID, input.Soul); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "update_soul", "bot", botID, "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSoulHistory(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	revs, err := handle.Store().ListProfileRevisions(r.Context(), "soul", 30)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revisions": revs})
}

func (s *Server) handleRevertSoul(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		ID int64 `json:"id"`
	}
	if err := decodeJSON(w, r, &input); err != nil || input.ID <= 0 {
		writeError(w, http.StatusBadRequest, "valid revision id is required")
		return
	}
	rev, found, err := handle.Store().GetProfileRevision(r.Context(), input.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found || rev.Kind != "soul" {
		writeError(w, http.StatusNotFound, "revision not found")
		return
	}
	botID := r.PathValue("id")
	if prev := handle.Config().Soul; prev != rev.Content {
		_, _ = handle.Store().SaveProfileRevision(r.Context(), "soul", prev, "webapp-revert")
	}
	if err := s.backend.UpdateBotSoul(botID, rev.Content); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "revert_soul", "bot", botID, "by", sess.User.ID, "rev", input.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "soul": rev.Content})
}

func (s *Server) botSkillLibrary(handle BotHandle) (*skill.Library, error) {
	global, err := skill.NewStore(filepath.Join(handle.ServiceDataDir(), "skills"))
	if err != nil {
		return nil, err
	}
	local, err := skill.NewStore(filepath.Join(handle.DataDir(), "skills"))
	if err != nil {
		return nil, err
	}
	disabled, _ := skill.NewDisabledStore(handle.DataDir()).Load()
	return skill.NewLibraryWithDisabled(global, local, disabled), nil
}

func (s *Server) handleListSkills(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	lib, err := s.botSkillLibrary(handle)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	docs, err := lib.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if docs == nil {
		docs = []skill.Document{}
	}
	for i := range docs {
		if full, getErr := lib.Get(docs[i].Name); getErr == nil {
			docs[i].Warnings = skill.ScanRisk(full.Content)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"skills": docs})
}

func (s *Server) handleGetSkill(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	lib, err := s.botSkillLibrary(handle)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := r.PathValue("name")
	doc, err := lib.Get(name)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	doc.Disabled = lib.Disabled[doc.Name]
	doc.Warnings = skill.ScanRisk(doc.Content)
	files, _ := lib.ListFiles(name)
	if files == nil {
		files = []skill.CompanionFile{}
	}
	type skillDetail struct {
		skill.Document
		GlobalContent string                `json:"globalContent,omitempty"`
		Files         []skill.CompanionFile `json:"files"`
	}
	out := skillDetail{Document: doc, Files: files}
	if doc.OverridesGlobal && lib.Global != nil {
		if gDoc, gErr := lib.Global.Get(name); gErr == nil {
			out.GlobalContent = gDoc.Content
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleListSkillFiles(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	lib, err := s.botSkillLibrary(handle)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	files, err := lib.ListFiles(r.PathValue("name"))
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if files == nil {
		files = []skill.CompanionFile{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) handleGetSkillFile(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	lib, err := s.botSkillLibrary(handle)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rel := r.URL.Query().Get("path")
	data, binary, err := lib.ReadFile(r.PathValue("name"), rel)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	out := map[string]any{"path": rel, "binary": binary, "size": len(data)}
	if !binary {
		out["content"] = string(data)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePutSkillFile(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	local, err := skill.NewStore(filepath.Join(handle.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := r.PathValue("name")
	if err := local.WriteFile(name, input.Path, []byte(input.Content)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "put_skill_file", "bot", r.PathValue("id"), "by", sess.User.ID, "skill", name, "file", input.Path)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteSkillFile(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	local, err := skill.NewStore(filepath.Join(handle.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := r.PathValue("name")
	rel := r.URL.Query().Get("path")
	if err := local.DeleteFile(name, rel); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "delete_skill_file", "bot", r.PathValue("id"), "by", sess.User.ID, "skill", name, "file", rel)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetSkillEnabled(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := skill.NewDisabledStore(handle.DataDir()).SetEnabled(name, input.Enabled); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if lib, err := s.botSkillLibrary(handle); err == nil {
		_ = lib.SyncWorkspaceLinks(handle.Workspace())
	}
	slog.Info("webapp mutation", "action", "toggle_skill", "bot", r.PathValue("id"), "by", sess.User.ID, "skill", name, "enabled", input.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": input.Enabled})
}

func (s *Server) handlePutSkill(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var input struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	local, err := skill.NewStore(filepath.Join(handle.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := upsertSkill(local, name, input.Content); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if lib, lErr := s.botSkillLibrary(handle); lErr == nil {
		_ = lib.SyncWorkspaceLinks(handle.Workspace())
	}
	slog.Info("webapp mutation", "action", "put_skill", "bot", r.PathValue("id"), "by", sess.User.ID, "skill", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	local, err := skill.NewStore(filepath.Join(handle.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := local.Delete(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if lib, lErr := s.botSkillLibrary(handle); lErr == nil {
		_ = lib.SyncWorkspaceLinks(handle.Workspace())
	}
	slog.Info("webapp mutation", "action", "delete_skill", "bot", r.PathValue("id"), "by", sess.User.ID, "skill", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func upsertSkill(st *skill.Store, name, content string) error {
	_, err := st.Get(name)
	if errors.Is(err, os.ErrNotExist) {
		return st.Create(name, content)
	}
	if err != nil {
		return err
	}
	return st.Update(name, content)
}

func (s *Server) botMCPLibrary(handle BotHandle) *mcpserver.Library {
	global := mcpserver.NewStore(handle.ServiceDataDir())
	local := mcpserver.NewStore(handle.DataDir())
	disabled, _ := mcpserver.NewDisabledStore(handle.DataDir()).Load()
	return mcpserver.NewLibrary(global, local, disabled)
}

func (s *Server) handleListMCP(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	entries, err := s.botMCPLibrary(handle).List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	botHealth, _ := mcpserver.NewHealthStore(handle.DataDir()).List()
	globalHealth, _ := mcpserver.NewHealthStore(handle.ServiceDataDir()).List()
	type mcpView struct {
		mcpserver.ServerEntry
		Health    *mcpserver.HealthEntry `json:"health,omitempty"`
		EnvChecks []mcpserver.EnvCheck   `json:"envChecks,omitempty"`
	}
	views := make([]mcpView, 0, len(entries))
	for _, entry := range entries {
		envChecks := mcpserver.CheckEnvRefs(entry.Server)
		entry.Server = mcpserver.MaskSecrets(entry.Server)
		v := mcpView{ServerEntry: entry, EnvChecks: envChecks}
		if h, ok := botHealth[entry.Name]; ok {
			copyEntry := h
			v.Health = &copyEntry
		} else if entry.Source == "global" {
			if h, ok := globalHealth[entry.Name]; ok {
				copyEntry := h
				v.Health = &copyEntry
			}
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": views})
}

func (s *Server) handleTestMCP(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	entry, err := s.botMCPLibrary(handle).Get(name)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "MCP server not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resolved, err := mcpserver.Resolve([]mcpserver.Server{entry.Server})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	healthEntry := mcpserver.NewHealthStore(handle.DataDir()).ProbeOne(r.Context(), resolved[0])
	slog.Info("webapp mutation", "action", "test_mcp", "bot", r.PathValue("id"), "by", sess.User.ID, "server", name, "status", healthEntry.Status)
	writeJSON(w, http.StatusOK, healthEntry)
}

func (s *Server) handleUpdateMCP(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var incoming mcpserver.Server
	if err := decodeJSON(w, r, &incoming); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(incoming.Name) == "" {
		incoming.Name = name
	}
	local := mcpserver.NewStore(handle.DataDir())
	prev, localErr := local.Get(name)
	if localErr == nil {
		incoming = mcpserver.MergePreservedSecrets(prev, incoming)
		if err := local.Update(name, incoming); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else if errors.Is(localErr, os.ErrNotExist) {
		// Editing an inherited global server creates a bot-local override.
		if gSrv, gErr := mcpserver.NewStore(handle.ServiceDataDir()).Get(name); gErr == nil {
			incoming = mcpserver.MergePreservedSecrets(gSrv, incoming)
		}
		if err := local.Add(incoming); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		writeError(w, http.StatusInternalServerError, localErr.Error())
		return
	}
	slog.Info("webapp mutation", "action", "update_mcp", "bot", r.PathValue("id"), "by", sess.User.ID, "server", incoming.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetMCPEnabled(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := mcpserver.NewDisabledStore(handle.DataDir()).SetEnabled(name, input.Enabled); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "toggle_mcp", "bot", r.PathValue("id"), "by", sess.User.ID, "server", name, "enabled", input.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": input.Enabled})
}

func (s *Server) handleImportMCP(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Raw       string `json:"raw"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	servers, err := mcpserver.ParseImportJSON(input.Raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	imported, skipped, errs := importMCPIntoStore(mcpserver.NewStore(handle.DataDir()), servers, input.Overwrite)
	slog.Info("webapp mutation", "action", "import_mcp", "bot", r.PathValue("id"), "by", sess.User.ID, "imported", len(imported), "skipped", len(skipped))
	writeJSON(w, http.StatusOK, map[string]any{"imported": imported, "skipped": skipped, "errors": errs})
}

func importMCPIntoStore(st *mcpserver.Store, servers []mcpserver.Server, overwrite bool) (imported, skipped, errs []string) {
	imported, skipped, errs = []string{}, []string{}, []string{}
	for _, srv := range servers {
		if overwrite {
			if _, err := st.Upsert(srv); err != nil {
				errs = append(errs, srv.Name+": "+err.Error())
			} else {
				imported = append(imported, srv.Name)
			}
			continue
		}
		if _, err := st.Get(srv.Name); err == nil {
			skipped = append(skipped, srv.Name)
			continue
		}
		if err := st.Add(srv); err != nil {
			errs = append(errs, srv.Name+": "+err.Error())
		} else {
			imported = append(imported, srv.Name)
		}
	}
	return imported, skipped, errs
}

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	hooks, err := handle.Store().ListWebhooks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": hooks})
}

func (s *Server) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Name           string `json:"name"`
		PromptTemplate string `json:"promptTemplate"`
		Model          string `json:"model"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(input.Name)
	tmpl := strings.TrimSpace(input.PromptTemplate)
	if name == "" || tmpl == "" {
		writeError(w, http.StatusBadRequest, "name and promptTemplate are required")
		return
	}
	var secretBytes [24]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		writeError(w, http.StatusInternalServerError, "could not generate secret")
		return
	}
	hook := store.Webhook{
		ID:             schedule.NewID("wh"),
		Name:           name,
		Secret:         hex.EncodeToString(secretBytes[:]),
		PromptTemplate: tmpl,
		Model:          strings.TrimSpace(input.Model),
		Enabled:        true,
		CreatedAt:      s.nowFn().UTC().Format(time.RFC3339Nano),
	}
	if err := handle.Store().CreateWebhook(r.Context(), hook); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	botID := r.PathValue("id")
	slog.Info("webapp mutation", "action", "create_webhook", "bot", botID, "by", sess.User.ID, "webhook", hook.ID)
	writeJSON(w, http.StatusCreated, map[string]any{
		"webhook": hook,
		"path":    "/api/webhooks/" + botID + "/" + hook.ID,
	})
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	wid := r.PathValue("wid")
	deleted, err := handle.Store().DeleteWebhook(r.Context(), wid)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "webhook not found")
		return
	}
	slog.Info("webapp mutation", "action", "delete_webhook", "bot", r.PathValue("id"), "by", sess.User.ID, "webhook", wid)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTriggerWebhook(w http.ResponseWriter, r *http.Request) {
	botID := r.PathValue("botId")
	webhookID := r.PathValue("webhookId")
	handle, ok := s.backend.BotHandle(botID)
	if !ok {
		writeError(w, http.StatusNotFound, "bot not found or not running")
		return
	}
	hook, found, err := handle.Store().GetWebhook(r.Context(), webhookID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found || !hook.Enabled {
		writeError(w, http.StatusNotFound, "webhook not found")
		return
	}
	const maxWebhookBody = 256 * 1024
	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "webhook payload exceeds 256 KiB")
		return
	}
	if !verifyWebhookAuth(r, hook.Secret, body) {
		writeError(w, http.StatusUnauthorized, "invalid webhook signature or bearer token")
		return
	}
	prompt := hook.PromptTemplate
	if len(bytesTrimSpace(body)) > 0 {
		if strings.Contains(prompt, "{{payload}}") {
			prompt = strings.ReplaceAll(prompt, "{{payload}}", string(body))
		} else {
			prompt += "\n\nWebhook payload:\n" + string(body)
		}
	}
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	sourceKey := fmt.Sprintf("webhook:%s:%d:%s", hook.ID, s.nowFn().UnixNano(), hex.EncodeToString(nonce[:]))
	job, err := handle.EnqueueWebhookJob(r.Context(), hook, sourceKey, prompt)
	if err != nil {
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "jobId": job.ID})
}

func verifyWebhookAuth(r *http.Request, secret string, body []byte) bool {
	if secret == "" {
		return false
	}
	if sig := strings.TrimSpace(r.Header.Get("X-Tgbot-Signature")); sig != "" {
		return verifyHMACHeader(sig, secret, body)
	}
	if sig := strings.TrimSpace(r.Header.Get("X-Hub-Signature-256")); sig != "" {
		return verifyHMACHeader(sig, secret, body)
	}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		token := strings.TrimSpace(auth[7:])
		return subtle.ConstantTimeCompare([]byte(token), []byte(secret)) == 1
	}
	return false
}

func verifyHMACHeader(header, secret string, body []byte) bool {
	hexSig := strings.TrimPrefix(strings.ToLower(header), "sha256=")
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func (s *Server) handleAddMCP(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var srv mcpserver.Server
	if err := decodeJSON(w, r, &srv); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := mcpserver.NewStore(handle.DataDir()).Add(srv); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "add_mcp", "bot", r.PathValue("id"), "by", sess.User.ID, "server", srv.Name)
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteMCP(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := mcpserver.NewStore(handle.DataDir()).Delete(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "delete_mcp", "bot", r.PathValue("id"), "by", sess.User.ID, "server", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func resolveSafeWorkspacePath(workspace, rel string) (string, string, error) {
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", "", err
	}
	cleaned := strings.TrimSpace(rel)
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return root, "", nil
	}
	if filepath.IsAbs(cleaned) {
		return "", "", errors.New("absolute paths are not allowed")
	}
	joined := filepath.Join(root, filepath.FromSlash(cleaned))
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", "", err
	}
	relative, err := filepath.Rel(root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", "", errors.New("path must stay inside workspace")
	}
	if relative == "." {
		relative = ""
	}
	return resolved, filepath.ToSlash(relative), nil
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	absPath, relPath, err := resolveSafeWorkspacePath(handle.Workspace(), r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := os.Stat(absPath)
	if err != nil || !info.IsDir() {
		writeError(w, http.StatusBadRequest, "not a directory")
		return
	}
	entries, err := os.ReadDir(absPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	type fileEntry struct {
		Name  string `json:"name"`
		Path  string `json:"path"`
		IsDir bool   `json:"isDir"`
		Size  int64  `json:"size"`
	}
	out := make([]fileEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Name() == ".git" {
			continue
		}
		entryInfo, err := entry.Info()
		if err != nil {
			continue
		}
		childRel := entry.Name()
		if relPath != "" {
			childRel = relPath + "/" + entry.Name()
		}
		out = append(out, fileEntry{
			Name:  entry.Name(),
			Path:  childRel,
			IsDir: entry.IsDir(),
			Size:  entryInfo.Size(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	truncated := false
	if len(out) > maxFileEntries {
		out = out[:maxFileEntries]
		truncated = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": relPath, "entries": out, "truncated": truncated})
}

func (s *Server) handlePreviewFile(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	absPath, relPath, err := resolveSafeWorkspacePath(handle.Workspace(), r.URL.Query().Get("path"))
	if err != nil || relPath == "" {
		writeError(w, http.StatusBadRequest, "invalid file path")
		return
	}
	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, "not a regular file")
		return
	}
	file, err := os.Open(absPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFilePreviewByte+1))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	truncated := false
	if len(data) > maxFilePreviewByte {
		data = data[:maxFilePreviewByte]
		truncated = true
	}
	if !utf8.Valid(data) {
		writeJSON(w, http.StatusOK, map[string]any{"path": relPath, "binary": true, "size": info.Size()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      relPath,
		"size":      info.Size(),
		"truncated": truncated,
		"content":   string(data),
	})
}

func (s *Server) handleSendFile(w http.ResponseWriter, r *http.Request) {
	sess, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := handle.SendWorkspaceFileToOwner(r.Context(), strings.TrimSpace(input.Path)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "send_file", "bot", r.PathValue("id"), "by", sess.User.ID, "file", filepath.Base(input.Path))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, true)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Send initial snapshot immediately.
	snapBytes, _ := json.Marshal(handle.Snapshot(r.Context()))
	fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", snapBytes)
	flusher.Flush()

	events, unsubscribe := handle.SubscribeEvents()
	defer unsubscribe()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		case ev, open := <-events:
			if !open {
				return
			}
			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: update\ndata: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

func (s *Server) handleManagerBots(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireManager(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bots": s.backend.ListBots()})
}

func (s *Server) handleManagerStopBot(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	target := r.PathValue("targetId")
	if err := s.backend.StopBot(target); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "manager_stop_bot", "target", target, "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]any{"bots": s.backend.ListBots()})
}

func (s *Server) handleManagerRestartBot(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	target := r.PathValue("targetId")
	if err := s.backend.RestartBot(target); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "manager_restart_bot", "target", target, "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]any{"bots": s.backend.ListBots()})
}

func (s *Server) handleManagerReload(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	if err := s.backend.Reload(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "manager_reload", "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]any{"bots": s.backend.ListBots()})
}

func (s *Server) handleManagerDoctor(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireManager(w, r); !ok {
		return
	}
	checks := doctor.Run(s.backend.ConfigPath(), func(string) (int, error) {
		return len(s.backend.ListBots()), nil
	})
	writeJSON(w, http.StatusOK, map[string]any{"checks": checks})
}

func (s *Server) handleManagerListGlobalSkills(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	docs, err := global.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ownedBots := s.ownedBotIDs(sess.OwnerID)
	type globalSkillView struct {
		skill.Document
		DisabledBy   []string `json:"disabledBy,omitempty"`
		OverriddenBy []string `json:"overriddenBy,omitempty"`
	}
	views := make([]globalSkillView, 0, len(docs))
	for _, doc := range docs {
		v := globalSkillView{Document: doc}
		for _, botID := range ownedBots {
			botDir := filepath.Join(s.backend.DataDir(), "bots", botID)
			if disabled, dErr := skill.NewDisabledStore(botDir).Load(); dErr == nil && disabled[doc.Name] {
				v.DisabledBy = append(v.DisabledBy, botID)
			}
			if local, lErr := skill.NewStore(filepath.Join(botDir, "skills")); lErr == nil {
				if _, gErr := local.Get(doc.Name); gErr == nil {
					v.OverriddenBy = append(v.OverriddenBy, botID)
				}
			}
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"skills": views})
}

func (s *Server) ownedBotIDs(ownerID int64) []string {
	var ids []string
	for _, b := range s.backend.ListBots() {
		if b.OwnerID == ownerID {
			ids = append(ids, b.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func (s *Server) isOwnedBot(ownerID int64, botID string) bool {
	_, botOwner, _, exists := s.backend.BotAuthInfo(botID)
	return exists && botOwner == ownerID
}

func (s *Server) handleManagerGetGlobalSkill(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireManager(w, r); !ok {
		return
	}
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := r.PathValue("name")
	doc, err := global.Get(name)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	files, _ := global.ListFiles(name)
	if files == nil {
		files = []skill.CompanionFile{}
	}
	writeJSON(w, http.StatusOK, struct {
		skill.Document
		Files []skill.CompanionFile `json:"files"`
	}{Document: doc, Files: files})
}

func (s *Server) handleManagerListGlobalSkillFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireManager(w, r); !ok {
		return
	}
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	files, err := global.ListFiles(r.PathValue("name"))
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if files == nil {
		files = []skill.CompanionFile{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) handleManagerGetGlobalSkillFile(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireManager(w, r); !ok {
		return
	}
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rel := r.URL.Query().Get("path")
	data, binary, err := global.ReadFile(r.PathValue("name"), rel)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	out := map[string]any{"path": rel, "binary": binary, "size": len(data)}
	if !binary {
		out["content"] = string(data)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleManagerPutGlobalSkillFile(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	var input struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := r.PathValue("name")
	if err := global.WriteFile(name, input.Path, []byte(input.Content)); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "put_global_skill_file", "by", sess.User.ID, "skill", name, "file", input.Path)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleManagerDeleteGlobalSkillFile(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := r.PathValue("name")
	rel := r.URL.Query().Get("path")
	if err := global.DeleteFile(name, rel); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "delete_global_skill_file", "by", sess.User.ID, "skill", name, "file", rel)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleManagerPromoteSkill(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	var input struct {
		SourceBotID string `json:"sourceBotId"`
		Name        string `json:"name"`
		Overwrite   bool   `json:"overwrite"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.isOwnedBot(sess.OwnerID, input.SourceBotID) {
		writeError(w, http.StatusForbidden, "source bot not accessible")
		return
	}
	src, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "bots", input.SourceBotID, "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dst, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := src.CopyTo(dst, input.Name, input.Overwrite); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "promote_skill", "source", input.SourceBotID, "skill", input.Name, "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleManagerCopySkill(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	var input struct {
		SourceBotID string `json:"sourceBotId"`
		TargetBotID string `json:"targetBotId"`
		Name        string `json:"name"`
		Overwrite   bool   `json:"overwrite"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.isOwnedBot(sess.OwnerID, input.TargetBotID) {
		writeError(w, http.StatusForbidden, "target bot not accessible")
		return
	}
	var srcDir string
	if input.SourceBotID == "global" || input.SourceBotID == "" {
		srcDir = filepath.Join(s.backend.DataDir(), "skills")
	} else {
		if !s.isOwnedBot(sess.OwnerID, input.SourceBotID) {
			writeError(w, http.StatusForbidden, "source bot not accessible")
			return
		}
		srcDir = filepath.Join(s.backend.DataDir(), "bots", input.SourceBotID, "skills")
	}
	src, err := skill.NewStore(srcDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dst, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "bots", input.TargetBotID, "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := src.CopyTo(dst, input.Name, input.Overwrite); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if targetHandle, ok := s.backend.BotHandle(input.TargetBotID); ok {
		if lib, lErr := s.botSkillLibrary(targetHandle); lErr == nil {
			_ = lib.SyncWorkspaceLinks(targetHandle.Workspace())
		}
	}
	slog.Info("webapp mutation", "action", "copy_skill", "source", input.SourceBotID, "target", input.TargetBotID, "skill", input.Name, "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleManagerListGlobalMCP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	servers, err := mcpserver.NewStore(s.backend.DataDir()).List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	healthMap, _ := mcpserver.NewHealthStore(s.backend.DataDir()).List()
	ownedBots := s.ownedBotIDs(sess.OwnerID)
	type globalMCPView struct {
		mcpserver.Server
		Source       string                 `json:"source"`
		Health       *mcpserver.HealthEntry `json:"health,omitempty"`
		EnvChecks    []mcpserver.EnvCheck   `json:"envChecks,omitempty"`
		DisabledBy   []string               `json:"disabledBy,omitempty"`
		OverriddenBy []string               `json:"overriddenBy,omitempty"`
	}
	views := make([]globalMCPView, 0, len(servers))
	for _, srv := range servers {
		envChecks := mcpserver.CheckEnvRefs(srv)
		v := globalMCPView{
			Server:    mcpserver.MaskSecrets(srv),
			Source:    "global",
			EnvChecks: envChecks,
		}
		if h, ok := healthMap[srv.Name]; ok {
			copyEntry := h
			v.Health = &copyEntry
		}
		for _, botID := range ownedBots {
			botDir := filepath.Join(s.backend.DataDir(), "bots", botID)
			if disabled, dErr := mcpserver.NewDisabledStore(botDir).Load(); dErr == nil && disabled[srv.Name] {
				v.DisabledBy = append(v.DisabledBy, botID)
			}
			if _, gErr := mcpserver.NewStore(botDir).Get(srv.Name); gErr == nil {
				v.OverriddenBy = append(v.OverriddenBy, botID)
			}
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": views})
}

func (s *Server) handleManagerAddGlobalMCP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	var srv mcpserver.Server
	if err := decodeJSON(w, r, &srv); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := mcpserver.NewStore(s.backend.DataDir()).Add(srv); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "add_global_mcp", "by", sess.User.ID, "server", srv.Name)
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (s *Server) handleManagerUpdateGlobalMCP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var incoming mcpserver.Server
	if err := decodeJSON(w, r, &incoming); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(incoming.Name) == "" {
		incoming.Name = name
	}
	st := mcpserver.NewStore(s.backend.DataDir())
	prev, err := st.Get(name)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "global MCP server not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	incoming = mcpserver.MergePreservedSecrets(prev, incoming)
	if err := st.Update(name, incoming); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "update_global_mcp", "by", sess.User.ID, "server", incoming.Name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleManagerDeleteGlobalMCP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := mcpserver.NewStore(s.backend.DataDir()).Delete(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "delete_global_mcp", "by", sess.User.ID, "server", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleManagerTestGlobalMCP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	srv, err := mcpserver.NewStore(s.backend.DataDir()).Get(name)
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "global MCP server not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resolved, err := mcpserver.Resolve([]mcpserver.Server{srv})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	entry := mcpserver.NewHealthStore(s.backend.DataDir()).ProbeOne(r.Context(), resolved[0])
	slog.Info("webapp mutation", "action", "test_global_mcp", "by", sess.User.ID, "server", name, "status", entry.Status)
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleManagerImportGlobalMCP(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	var input struct {
		Raw       string `json:"raw"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	servers, err := mcpserver.ParseImportJSON(input.Raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	imported, skipped, errs := importMCPIntoStore(mcpserver.NewStore(s.backend.DataDir()), servers, input.Overwrite)
	slog.Info("webapp mutation", "action", "import_global_mcp", "by", sess.User.ID, "imported", len(imported), "skipped", len(skipped))
	writeJSON(w, http.StatusOK, map[string]any{"imported": imported, "skipped": skipped, "errors": errs})
}

func (s *Server) handleManagerPutGlobalSkill(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var input struct {
		Content string `json:"content"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := upsertSkill(global, name, input.Content); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "put_global_skill", "by", sess.User.ID, "skill", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleManagerDeleteGlobalSkill(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireManager(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	global, err := skill.NewStore(filepath.Join(s.backend.DataDir(), "skills"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := global.Delete(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "delete_global_skill", "by", sess.User.ID, "skill", name)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".webapp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
