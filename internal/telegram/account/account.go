package account

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/user"
	"github.com/gotd/td/tg"
	"tgbot/internal/credentials"
)

type App struct {
	ID   int
	Hash string
}

// ReadApp reads only the explicitly selected Telegram application note.
func ReadApp(path string) (App, error) {
	var app App
	if path == "" {
		app.ID, _ = strconv.Atoi(os.Getenv("TGBOT_API_ID"))
		app.Hash = os.Getenv("TGBOT_API_HASH")
	} else {
		data, err := os.ReadFile(path)
		if err != nil {
			return app, err
		}
		note := strings.NewReplacer("*", "", string(rune(96)), "", "：", ":").Replace(string(data))
		ids := regexp.MustCompile("(?im)^[ \t]*(?:app +)?api_id[ \t]*[:=][ \t]*([0-9]+)[ \t\r]*$").FindAllStringSubmatch(note, -1)
		hashes := regexp.MustCompile("(?im)^[ \t]*(?:app +)?api_hash[ \t]*[:=][ \t]*([0-9a-f]{32})[ \t\r]*$").FindAllStringSubmatch(note, -1)
		if len(ids) == 1 && len(hashes) == 1 {
			app.ID, _ = strconv.Atoi(ids[0][1])
			app.Hash = hashes[0][1]
		}
	}
	if app.ID <= 0 || !regexp.MustCompile("^[a-fA-F0-9]{32}$").MatchString(app.Hash) {
		return App{}, errors.New("provide one Telegram api_id and api_hash via --app-file or TGBOT_API_ID and TGBOT_API_HASH")
	}
	return app, nil
}

type storage struct{ vault *credentials.Vault }

func (s storage) LoadSession(context.Context) ([]byte, error) {
	var data []byte
	err := s.vault.Load("account-session", &data)
	if errors.Is(err, os.ErrNotExist) {
		return nil, session.ErrNotFound
	}
	return data, err
}
func (s storage) StoreSession(_ context.Context, data []byte) error {
	return s.vault.Save("account-session", data)
}

// Only login commands supply an authenticator. Other operations reuse the
// session and reject any account other than the one bound at login.
type Session interface {
	ID() int64
	API() *tg.Client
	Close() error
}

type userStarter func(context.Context, int, string, user.Options, ...telegram.StartOption) (Session, error)

var startTelegramUser userStarter = func(ctx context.Context, appID int, appHash string, options user.Options, startOptions ...telegram.StartOption) (Session, error) {
	return user.Start(ctx, appID, appHash, options, startOptions...)
}

func Open(ctx context.Context, v *credentials.Vault, app App, login user.Authenticator) (Session, error) {
	return open(ctx, v, app, login, startTelegramUser)
}

func open(ctx context.Context, v *credentials.Vault, app App, login user.Authenticator, start userStarter) (Session, error) {
	var owner int64
	err := v.Load("account-owner", &owner)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if owner == 0 && login == nil {
		return nil, errors.New("run tgbot login first")
	}
	client, err := start(ctx, app.ID, app.Hash, user.Options{
		Client: telegram.Options{SessionStorage: storage{v}, Device: telegram.DeviceConfig{AppVersion: "Tgbot 1.0"}},
		UserID: owner, Auth: login, MaxLoginWait: -1,
	})
	if errors.Is(err, user.ErrNotAuthorized) {
		return nil, errors.New("Telegram authorization required, run tgbot login")
	}
	if errors.Is(err, user.ErrSessionMismatch) {
		return nil, errors.New("Telegram account does not match the local owner")
	}
	if err != nil {
		return nil, fmt.Errorf("Telegram authorization failed, check the application credentials, connection and login confirmation: %w", err)
	}
	if login != nil {
		if err := v.Save("application", app); err != nil {
			client.Close()
			return nil, err
		}
		if err := v.Save("account-owner", client.ID()); err != nil {
			client.Close()
			return nil, err
		}
	}
	return client, nil
}

// Phone uses gotd's existing-account flow and prompts for 2FA only on demand.
type phoneLogin struct {
	auth.UserAuthenticator
	secret func(string) (string, error)
}

func (p phoneLogin) Password(context.Context) (string, error) {
	return p.secret("Telegram 两步验证密码")
}
func Phone(number string, secret func(string) (string, error)) user.Authenticator {
	code := auth.CodeAuthenticatorFunc(func(context.Context, *tg.AuthSentCode) (string, error) { return secret("Telegram 验证码") })
	return user.Phone(phoneLogin{auth.CodeOnly(number, code), secret}, auth.SendCodeOptions{})
}
