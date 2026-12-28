package webapp

import (
	"embed"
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
	s.mux.HandleFunc("DELETE /api/bots/{id}/schedules/{sid}", s.handleDeleteSchedule)
	s.mux.HandleFunc("GET /api/bots/{id}/schedules/{sid}/runs", s.handleScheduleRuns)
	s.mux.HandleFunc("POST /api/bots/{id}/schedules/runs/{runId}/cancel", s.handleCancelScheduleRun)

	s.mux.HandleFunc("GET /api/bots/{id}/memory", s.handleGetMemory)
	s.mux.HandleFunc("PUT /api/bots/{id}/memory", s.handlePutMemory)
	s.mux.HandleFunc("GET /api/bots/{id}/soul", s.handleGetSoul)
	s.mux.HandleFunc("PUT /api/bots/{id}/soul", s.handlePutSoul)

	s.mux.HandleFunc("GET /api/bots/{id}/skills", s.handleListSkills)
	s.mux.HandleFunc("GET /api/bots/{id}/skills/{name}", s.handleGetSkill)
	s.mux.HandleFunc("PUT /api/bots/{id}/skills/{name}", s.handlePutSkill)
	s.mux.HandleFunc("DELETE /api/bots/{id}/skills/{name}", s.handleDeleteSkill)

	s.mux.HandleFunc("GET /api/bots/{id}/mcp", s.handleListMCP)
	s.mux.HandleFunc("POST /api/bots/{id}/mcp", s.handleAddMCP)
	s.mux.HandleFunc("DELETE /api/bots/{id}/mcp/{name}", s.handleDeleteMCP)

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
		Name          string `json:"name"`
		Kind          string `json:"kind"`
		Payload       string `json:"payload"`
		ScheduleKind  string `json:"scheduleKind"`
		ScheduleSpec  string `json:"scheduleSpec"`
		Timezone      string `json:"timezone"`
		MisfirePolicy string `json:"misfirePolicy"`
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
	task := store.ScheduledTask{
		ID:            schedule.NewID("sch"),
		Name:          name,
		Kind:          kind,
		Payload:       payload,
		ScheduleKind:  input.ScheduleKind,
		ScheduleSpec:  strings.TrimSpace(input.ScheduleSpec),
		Timezone:      tz,
		NextRunAt:     nextUTC.UTC().Format(time.RFC3339Nano),
		Enabled:       true,
		MisfirePolicy: misfire,
		OverlapPolicy: "skip",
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
	if err := atomicWriteFile(path, []byte(input.Content), 0o600); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "update_memory", "bot", r.PathValue("id"), "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetSoul(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"soul": handle.Config().Soul})
}

func (s *Server) handlePutSoul(w http.ResponseWriter, r *http.Request) {
	sess, _, ok := s.requireBotAccess(w, r, false)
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
	if err := s.backend.UpdateBotSoul(botID, input.Soul); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("webapp mutation", "action", "update_soul", "bot", botID, "by", sess.User.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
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
	return skill.NewLibrary(global, local), nil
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
	doc, err := lib.Get(r.PathValue("name"))
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, doc)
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

func (s *Server) handleListMCP(w http.ResponseWriter, r *http.Request) {
	_, handle, ok := s.requireBotAccess(w, r, false)
	if !ok {
		return
	}
	servers, err := mcpserver.NewStore(handle.DataDir()).List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range servers {
		for k := range servers[i].Env {
			servers[i].Env[k] = "[configured]"
		}
	}
	if servers == nil {
		servers = []mcpserver.Server{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers})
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
	if _, ok := s.requireManager(w, r); !ok {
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
	if docs == nil {
		docs = []skill.Document{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"skills": docs})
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
	doc, err := global.Get(r.PathValue("name"))
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, doc)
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
