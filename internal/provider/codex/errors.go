package codex

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tgbot/internal/provider"
)

var (
	codexAuthPattern       = regexp.MustCompile(`(?i)(?:missing bearer or basic authentication|invalid_api_key|\bunauthorized\b|401 unauthorized)`)
	codexThreadBusyPattern = regexp.MustCompile(`(?i)thread\s+\S+\s+already has an active writer|already has an active writer`)
	codexUsageLimitPattern = regexp.MustCompile(`(?i)(?:usage[\s_-]*limit|subscription_sharing_usage_limit_exceeded|quota exceeded|rate limit reached)`)
	codexModelScopePattern = regexp.MustCompile(`(?i)\busage limit for \S+?\.(?:\s|$)`)
	codexTryAgainAtPattern = regexp.MustCompile(`(?i)try again at ([^.]+)`)
	codexTimeOnlyPattern   = regexp.MustCompile(`(?i)^(\d{1,2}):(\d{2})\s*([AP]M)$`)
	codexDatedTimePattern  = regexp.MustCompile(`(?i)^([A-Za-z]{3})[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4}),?\s+(\d{1,2}):(\d{2})\s*([AP]M)$`)
)

var shortMonths = map[string]time.Month{
	"jan": time.January, "feb": time.February, "mar": time.March,
	"apr": time.April, "may": time.May, "jun": time.June,
	"jul": time.July, "aug": time.August, "sep": time.September,
	"oct": time.October, "nov": time.November, "dec": time.December,
}

func classifyCodexError(raw, codexErrorInfo string, preActivity bool) *provider.ProviderError {
	return classifyCodexErrorAt(raw, codexErrorInfo, preActivity, time.Now())
}

func classifyCodexErrorAt(raw, codexErrorInfo string, preActivity bool, now time.Time) *provider.ProviderError {
	msg := strings.TrimSpace(raw)
	if msg == "" && codexErrorInfo == "" {
		return nil
	}
	if codexThreadBusyPattern.MatchString(msg) {
		return &provider.ProviderError{
			Kind:        provider.ErrorThreadBusy,
			Scope:       "engine",
			PreActivity: preActivity,
			Message:     msg,
		}
	}
	if codexAuthPattern.MatchString(msg) {
		return &provider.ProviderError{
			Kind:        provider.ErrorAuth,
			Scope:       "engine",
			PreActivity: preActivity,
			Message:     msg,
		}
	}
	if codexErrorInfo == "usageLimitExceeded" || codexUsageLimitPattern.MatchString(msg) || strings.Contains(codexErrorInfo, "usage_limit") {
		scope := "engine"
		if codexModelScopePattern.MatchString(msg) {
			scope = "model"
		}
		return &provider.ProviderError{
			Kind:        provider.ErrorUsageLimit,
			Scope:       scope,
			ResetsAt:    parseCodexResetTime(msg, now),
			PreActivity: preActivity,
			Message:     msg,
		}
	}
	return nil
}

func extractCodexTurnError(raw json.RawMessage) (message string, errorInfo string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", ""
	}
	var obj struct {
		Message           string `json:"message"`
		AdditionalDetails string `json:"additionalDetails"`
		CodexErrorInfo    any    `json:"codexErrorInfo"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return string(raw), ""
	}
	message = strings.TrimSpace(obj.Message)
	if obj.AdditionalDetails != "" {
		if message != "" {
			message += " (" + strings.TrimSpace(obj.AdditionalDetails) + ")"
		} else {
			message = strings.TrimSpace(obj.AdditionalDetails)
		}
	}
	if s, ok := obj.CodexErrorInfo.(string); ok {
		errorInfo = s
	} else if obj.CodexErrorInfo != nil {
		if b, err := json.Marshal(obj.CodexErrorInfo); err == nil {
			errorInfo = string(b)
		}
	}
	if message == "" {
		message = string(raw)
	}
	return message, errorInfo
}

func parseCodexResetTime(raw string, now time.Time) time.Time {
	m := codexTryAgainAtPattern.FindStringSubmatch(raw)
	if len(m) < 2 {
		return time.Time{}
	}
	when := strings.TrimSpace(m[1])
	loc := now.Location()
	if tm := codexTimeOnlyPattern.FindStringSubmatch(when); len(tm) == 4 {
		hour := clockHours(tm[1], tm[3])
		minute, err := strconv.Atoi(tm[2])
		if err != nil {
			return time.Time{}
		}
		at := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
		if !at.After(now) {
			at = at.Add(24 * time.Hour)
		}
		return at
	}
	if dm := codexDatedTimePattern.FindStringSubmatch(when); len(dm) == 7 {
		month, ok := shortMonths[strings.ToLower(dm[1])]
		if !ok {
			return time.Time{}
		}
		day, err1 := strconv.Atoi(dm[2])
		year, err2 := strconv.Atoi(dm[3])
		minute, err3 := strconv.Atoi(dm[5])
		if err1 != nil || err2 != nil || err3 != nil {
			return time.Time{}
		}
		return time.Date(year, month, day, clockHours(dm[4], dm[6]), minute, 0, 0, loc)
	}
	return time.Time{}
}

func clockHours(hourStr, ampm string) int {
	h, _ := strconv.Atoi(hourStr)
	h = h % 12
	if strings.EqualFold(ampm, "PM") {
		h += 12
	}
	return h
}
