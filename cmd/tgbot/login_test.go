package main

import (
	"context"
	"errors"
	"image/png"
	"os"
	"testing"

	"github.com/gotd/td/telegram/auth/qrlogin"
	"golang.org/x/term"
	"rsc.io/qr"
)

func TestLoginTerminalGuards(t *testing.T) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		t.Skip("secret prompts are interactive when stdin is a terminal")
	}
	if _, err := secret("test secret"); err == nil {
		t.Fatal("secret accepted non-terminal input")
	}
	if _, err := authenticator(true); err == nil {
		t.Fatal("phone authenticator accepted non-terminal input")
	}
	if _, err := authenticator(false); err == nil {
		t.Fatal("QR authenticator accepted non-terminal input")
	}
}

func TestQRImageAndCleanup(t *testing.T) {
	code, err := qr.Encode("tg://login?token=dGVzdA==", qr.M)
	if err != nil {
		t.Fatal(err)
	}
	path, err := writeQRImage(code)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	image, err := png.Decode(file)
	_ = file.Close()
	if err != nil {
		_ = os.Remove(path)
		t.Fatalf("decode QR image: %v", err)
	}
	if got, want := image.Bounds().Dx(), (code.Size+8)*12; got != want {
		_ = os.Remove(path)
		t.Fatalf("QR image width = %d, want %d", got, want)
	}
	if got, want := image.Bounds().Dy(), (code.Size+8)*12; got != want {
		_ = os.Remove(path)
		t.Fatalf("QR image height = %d, want %d", got, want)
	}
	qrFiles.Lock()
	qrFiles.paths = append(qrFiles.paths, path)
	qrFiles.Unlock()
	cleanupQRFiles()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("QR file remained after cleanup: %v", err)
	}
}

func TestShowQRPlatformHandlesPreviewAndTerminalFallback(t *testing.T) {
	token := qrlogin.NewToken([]byte("test token"), 0)
	var opened string
	err := showQRForPlatform(token, "darwin", func(path string) error {
		opened = path
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("preview image missing: %v", err)
		}
		return nil
	})
	if err != nil || opened == "" {
		t.Fatalf("Preview QR = %q, %v", opened, err)
	}
	cleanupQRFiles()
	if _, err := os.Stat(opened); !os.IsNotExist(err) {
		t.Fatalf("Preview QR remained after cleanup: %v", err)
	}

	if err := showQRForPlatform(token, "darwin", func(string) error { return errors.New("Preview unavailable") }); err != nil {
		t.Fatalf("terminal fallback after Preview failure: %v", err)
	}
	if err := showQRForPlatform(token, "linux", func(string) error {
		t.Fatal("non-macOS platform attempted to open Preview")
		return nil
	}); err != nil {
		t.Fatalf("terminal QR output: %v", err)
	}

	previous := openQRPreview
	openQRPreview = func(string) error { return errors.New("test Preview error") }
	t.Cleanup(func() { openQRPreview = previous })
	if err := showQR(context.Background(), token); err != nil {
		t.Fatalf("showQR fallback: %v", err)
	}
}
