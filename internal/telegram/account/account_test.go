package account

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/user"
	"github.com/gotd/td/tg"
	"tgbot/internal/credentials"
)

func TestReadAppFromNoteAndEnvironment(t *testing.T) {
	root := t.TempDir()
	note := filepath.Join(root, "Telegram API.md")
	if err := os.WriteFile(note, []byte("# App\napi_id: 123456\napi_hash: abcdefabcdefabcdefabcdefabcdefab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := ReadApp(note)
	if err != nil || app.ID != 123456 || app.Hash != "abcdefabcdefabcdefabcdefabcdefab" {
		t.Fatalf("app from note = %#v, error = %v", app, err)
	}
	t.Setenv("TGBOT_API_ID", "987")
	t.Setenv("TGBOT_API_HASH", "0123456789abcdef0123456789abcdef")
	app, err = ReadApp("")
	if err != nil || app.ID != 987 || app.Hash != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("app from environment = %#v, error = %v", app, err)
	}
}

func TestReadAppRejectsMalformedCredentials(t *testing.T) {
	for _, content := range []string{"api_id: 1\napi_hash: short\n", "api_id: nope\napi_hash: 0123456789abcdef0123456789abcdef\n", "api_id: 1\napi_hash: 0123456789abcdef0123456789abcdeg\n"} {
		path := filepath.Join(t.TempDir(), "api.md")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadApp(path); err == nil {
			t.Errorf("accepted malformed API note %q", content)
		}
	}
}

func TestReadAppRejectsMultipleValuesAndPhoneLoginDelegatesSecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.md")
	content := "api_id: 1\napi_id: 2\napi_hash: 0123456789abcdef0123456789abcdef\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadApp(path); err == nil {
		t.Fatal("accepted multiple api_id values")
	}
	if _, err := ReadApp(filepath.Join(t.TempDir(), "missing.md")); err == nil {
		t.Fatal("accepted missing app note")
	}
	called := ""
	login := phoneLogin{secret: func(prompt string) (string, error) { called = prompt; return "secret", nil }}
	password, err := login.Password(context.Background())
	if err != nil || password != "secret" || called != "Telegram 两步验证密码" {
		t.Fatalf("password = %q, %q, %v", password, called, err)
	}
}

func TestPhoneBuildsGotdAuthenticatorWithoutPrompting(t *testing.T) {
	called := false
	login := Phone("+15551234567", func(string) (string, error) {
		called = true
		return "code", nil
	})
	if login == nil {
		t.Fatal("Phone returned a nil authenticator")
	}
	if called {
		t.Fatal("Phone prompted before gotd requested a code")
	}
	var _ user.Authenticator = login
}

func TestOpenRequiresLoginAndMapsGotdAuthorizationFailures(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), vault, App{ID: 123, Hash: "0123456789abcdef0123456789abcdef"}, nil); err == nil || err.Error() != "run tgbot login first" {
		t.Fatalf("Open without account session = %v", err)
	}
	if err := vault.Save("account-owner", "invalid-owner"); err != nil {
		t.Fatal(err)
	}
	called := false
	start := userStarter(func(context.Context, int, string, user.Options, ...telegram.StartOption) (Session, error) {
		called = true
		return nil, nil
	})
	if _, err := open(context.Background(), vault, App{}, nil, start); err == nil {
		t.Fatal("Open ignored a corrupt saved owner ID")
	}
	if called {
		t.Fatal("gotd started after the local owner credential failed to decode")
	}
	if err := vault.Save("account-owner", int64(7654)); err != nil {
		t.Fatal(err)
	}
	client := &testSession{id: 7654}
	started, err := open(context.Background(), vault, App{}, nil, func(context.Context, int, string, user.Options, ...telegram.StartOption) (Session, error) {
		return client, nil
	})
	if err != nil || started != client {
		t.Fatalf("Open existing session = %v, %v", started, err)
	}
}

func TestOpenUsesGotdStarterForOrdinaryAndAuthorizedSessionPaths(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(77)); err != nil {
		t.Fatal(err)
	}
	previous := startTelegramUser
	t.Cleanup(func() { startTelegramUser = previous })
	client := &testSession{id: 77}
	called := false
	startTelegramUser = func(_ context.Context, appID int, appHash string, options user.Options, _ ...telegram.StartOption) (Session, error) {
		called = true
		if appID != 123 || appHash != "0123456789abcdef0123456789abcdef" || options.UserID != 77 {
			t.Fatalf("gotd starter arguments = %d, %q, %#v", appID, appHash, options)
		}
		return client, nil
	}
	opened, err := Open(context.Background(), vault, App{ID: 123, Hash: "0123456789abcdef0123456789abcdef"}, nil)
	if err != nil || opened != client || !called {
		t.Fatalf("Open result = %v, called=%v, err=%v", opened, called, err)
	}
}

func TestOpenPassesAccountOptionsAndMapsStartErrors(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(9876)); err != nil {
		t.Fatal(err)
	}
	login := user.QR(user.QROptions{Show: func(context.Context, qrlogin.Token) error { return nil }})
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{name: "not authorized", err: user.ErrNotAuthorized, want: "Telegram authorization required"},
		{name: "wrong account", err: user.ErrSessionMismatch, want: "Telegram account does not match"},
		{name: "transport error", err: errors.New("network down"), want: "Telegram authorization failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			start := userStarter(func(ctx context.Context, appID int, appHash string, options user.Options, _ ...telegram.StartOption) (Session, error) {
				called = true
				if appID != 123 || appHash != "0123456789abcdef0123456789abcdef" || options.UserID != 9876 || options.Auth == nil || options.MaxLoginWait != -1 {
					t.Errorf("gotd start options = (%d, %q, %#v)", appID, appHash, options)
				}
				return nil, test.err
			})
			_, err := open(context.Background(), vault, App{ID: 123, Hash: "0123456789abcdef0123456789abcdef"}, login, start)
			if !called || err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Open error = %v, starter called = %v", err, called)
			}
		})
	}
}

func TestOpenSavesLoginCredentialsAndClosesOnSaveFailure(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	app := App{ID: 123, Hash: "0123456789abcdef0123456789abcdef"}
	login := user.QR(user.QROptions{Show: func(context.Context, qrlogin.Token) error { return nil }})

	vault, err := credentials.Open(filepath.Join(root, "new-data"))
	if err != nil {
		t.Fatal(err)
	}
	created := &testSession{id: 7654}
	opened, err := open(context.Background(), vault, app, login, func(context.Context, int, string, user.Options, ...telegram.StartOption) (Session, error) {
		return created, nil
	})
	if err != nil || opened != created {
		t.Fatalf("new login = %v, %v", opened, err)
	}
	var savedApp App
	var savedOwner int64
	if err := vault.Load("application", &savedApp); err != nil || savedApp != app {
		t.Fatalf("saved app = %#v, %v", savedApp, err)
	}
	if err := vault.Load("account-owner", &savedOwner); err != nil || savedOwner != created.id {
		t.Fatalf("saved owner = %d, %v", savedOwner, err)
	}

	for _, fail := range []string{"application", "account-owner"} {
		t.Run(fail, func(t *testing.T) {
			failureRoot := t.TempDir()
			t.Setenv("HOME", failureRoot)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(failureRoot, "config"))
			dataDir := filepath.Join(failureRoot, "data")
			failingVault, err := credentials.Open(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if fail == "application" {
				if err := os.Mkdir(filepath.Join(dataDir, "credentials", "application.enc"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			client := &testSession{id: 9001}
			started := func(context.Context, int, string, user.Options, ...telegram.StartOption) (Session, error) {
				if fail == "account-owner" {
					if err := os.Mkdir(filepath.Join(dataDir, "credentials", "account-owner.enc"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				return client, nil
			}
			if _, err := open(context.Background(), failingVault, app, login, started); err == nil {
				t.Fatal("Open succeeded when it could not persist login credentials")
			}
			if !client.closed {
				t.Fatal("failed login persistence left Telegram session open")
			}
		})
	}
}

type testSession struct {
	id     int64
	closed bool
}

func (s *testSession) ID() int64       { return s.id }
func (s *testSession) API() *tg.Client { return nil }
func (s *testSession) Close() error    { s.closed = true; return nil }

func TestOpenReusesExistingSessionAndPersistsNewLogin(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("account-owner", int64(4321)); err != nil {
		t.Fatal(err)
	}
	app := App{ID: 123, Hash: "0123456789abcdef0123456789abcdef"}
	reused := &testSession{id: 4321}
	var options user.Options
	opened, err := open(context.Background(), vault, app, nil, func(_ context.Context, _ int, _ string, got user.Options, _ ...telegram.StartOption) (Session, error) {
		options = got
		return reused, nil
	})
	if err != nil || opened != reused || options.UserID != 4321 || options.Auth != nil {
		t.Fatalf("existing session = %v, options=%#v, error=%v", opened, options, err)
	}
	var savedApp App
	if err := vault.Load("application", &savedApp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary reconnect rewrote application credentials: %#v, %v", savedApp, err)
	}

	newRoot := t.TempDir()
	t.Setenv("HOME", newRoot)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(newRoot, "config"))
	newVault, err := credentials.Open(filepath.Join(newRoot, "data"))
	if err != nil {
		t.Fatal(err)
	}
	created := &testSession{id: 7654}
	login := user.QR(user.QROptions{Show: func(context.Context, qrlogin.Token) error { return nil }})
	opened, err = open(context.Background(), newVault, app, login, func(_ context.Context, _ int, _ string, got user.Options, _ ...telegram.StartOption) (Session, error) {
		if got.UserID != 0 || got.Auth == nil {
			t.Fatalf("first-login options = %#v", got)
		}
		return created, nil
	})
	if err != nil || opened != created {
		t.Fatalf("new login = %v, %v", opened, err)
	}
	var savedOwner int64
	if err := newVault.Load("account-owner", &savedOwner); err != nil || savedOwner != 7654 {
		t.Fatalf("saved Telegram owner = %d, %v", savedOwner, err)
	}
	if err := newVault.Load("application", &savedApp); err != nil || savedApp != app {
		t.Fatalf("saved Telegram application = %#v, %v", savedApp, err)
	}
}

func TestOpenClosesSessionWhenLoginCredentialsCannotBeSaved(t *testing.T) {
	for _, failure := range []string{"application", "account-owner"} {
		t.Run(failure, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("HOME", root)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
			dataDir := filepath.Join(root, "data")
			vault, err := credentials.Open(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if failure == "application" {
				if err := os.Mkdir(filepath.Join(dataDir, "credentials", "application.enc"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			client := &testSession{id: 7654}
			start := func(context.Context, int, string, user.Options, ...telegram.StartOption) (Session, error) {
				if failure == "account-owner" {
					if err := os.Mkdir(filepath.Join(dataDir, "credentials", "account-owner.enc"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				return client, nil
			}
			login := user.QR(user.QROptions{Show: func(context.Context, qrlogin.Token) error { return nil }})
			if _, err := open(context.Background(), vault, App{ID: 123, Hash: "0123456789abcdef0123456789abcdef"}, login, start); err == nil {
				t.Fatal("Open succeeded despite failed login credential persistence")
			}
			if !client.closed {
				t.Fatal("Open left a live Telegram session after persistence failed")
			}
		})
	}
}

func TestSessionStoragePersistsSessionBytes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	store := storage{vault: vault}
	want := []byte("session-bytes")
	if err := store.StoreSession(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadSession(context.Background())
	if err != nil || string(got) != string(want) {
		t.Fatalf("session = %q, error = %v", got, err)
	}
}

func TestSessionStorageMissingSessionUsesGotdSentinel(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := credentials.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = (storage{vault: vault}).LoadSession(context.Background())
	if !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("missing session error = %v", err)
	}
}
