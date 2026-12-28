package webapp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	InitDataMaxAge = 5 * time.Minute
	SessionTTL     = 30 * time.Minute
)

// TelegramUser is the subset of Telegram WebApp initData.user used for auth.
type TelegramUser struct {
	ID           int64  `json:"id"`
	Username     string `json:"username,omitempty"`
	FirstName    string `json:"first_name,omitempty"`
	LastName     string `json:"last_name,omitempty"`
	LanguageCode string `json:"language_code,omitempty"`
}

// VerifyInitData validates a Telegram Mini App initData string using the bot
// token per Telegram's HMAC-SHA256 specification and enforces auth_date freshness.
func VerifyInitData(rawInitData, botToken string, now time.Time, maxAge time.Duration) (TelegramUser, error) {
	if strings.TrimSpace(rawInitData) == "" || strings.TrimSpace(botToken) == "" {
		return TelegramUser{}, errors.New("missing initData or bot token")
	}
	values, err := url.ParseQuery(rawInitData)
	if err != nil {
		return TelegramUser{}, errors.New("malformed initData query")
	}
	receivedHash := values.Get("hash")
	if receivedHash == "" {
		return TelegramUser{}, errors.New("initData missing hash")
	}
	receivedBytes, err := hex.DecodeString(receivedHash)
	if err != nil || len(receivedBytes) != sha256.Size {
		return TelegramUser{}, errors.New("initData hash is malformed")
	}

	keys := make([]string, 0, len(values))
	for k := range values {
		if k == "hash" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+values.Get(k))
	}
	dataCheckString := strings.Join(lines, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	checkMAC := hmac.New(sha256.New, secretKey)
	checkMAC.Write([]byte(dataCheckString))
	expected := checkMAC.Sum(nil)
	if !hmac.Equal(receivedBytes, expected) {
		return TelegramUser{}, errors.New("invalid initData signature")
	}

	authDateRaw := values.Get("auth_date")
	if authDateRaw == "" {
		return TelegramUser{}, errors.New("initData missing auth_date")
	}
	authUnix, err := strconv.ParseInt(authDateRaw, 10, 64)
	if err != nil {
		return TelegramUser{}, errors.New("invalid initData auth_date")
	}
	authTime := time.Unix(authUnix, 0)
	if maxAge <= 0 {
		maxAge = InitDataMaxAge
	}
	if authTime.Before(now.Add(-maxAge)) {
		return TelegramUser{}, errors.New("initData has expired; reopen the Mini App from Telegram")
	}
	if authTime.After(now.Add(time.Minute)) {
		return TelegramUser{}, errors.New("initData auth_date is in the future")
	}

	userRaw := values.Get("user")
	if userRaw == "" {
		return TelegramUser{}, errors.New("initData missing user")
	}
	var user TelegramUser
	if err := json.Unmarshal([]byte(userRaw), &user); err != nil || user.ID <= 0 {
		return TelegramUser{}, errors.New("invalid initData user")
	}
	return user, nil
}

type Session struct {
	Token     string       `json:"token"`
	BotID     string       `json:"botId"`
	OwnerID   int64        `json:"ownerId"`
	IsManager bool         `json:"isManager"`
	User      TelegramUser `json:"user"`
	ExpiresAt time.Time    `json:"expiresAt"`
}

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]Session
	ttl      time.Duration
}

func newSessionStore(ttl time.Duration) *sessionStore {
	if ttl <= 0 {
		ttl = SessionTTL
	}
	return &sessionStore{
		sessions: make(map[string]Session),
		ttl:      ttl,
	}
}

func (s *sessionStore) create(botID string, ownerID int64, isManager bool, user TelegramUser) (Session, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Session{}, err
	}
	token := hex.EncodeToString(raw[:])
	sess := Session{
		Token:     token,
		BotID:     botID,
		OwnerID:   ownerID,
		IsManager: isManager,
		User:      user,
		ExpiresAt: time.Now().Add(s.ttl),
	}
	s.mu.Lock()
	s.pruneLocked(time.Now())
	s.sessions[token] = sess
	s.mu.Unlock()
	return sess, nil
}

func (s *sessionStore) get(token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return Session{}, false
	}
	if now.After(sess.ExpiresAt) {
		delete(s.sessions, token)
		return Session{}, false
	}
	sess.ExpiresAt = now.Add(s.ttl)
	s.sessions[token] = sess
	return sess, true
}

func (s *sessionStore) pruneLocked(now time.Time) {
	for token, sess := range s.sessions {
		if now.After(sess.ExpiresAt) {
			delete(s.sessions, token)
		}
	}
}
