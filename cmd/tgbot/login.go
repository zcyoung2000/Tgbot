package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/user"
	"golang.org/x/term"
	"rsc.io/qr"
	"tgbot/internal/telegram/account"
)

var qrFiles struct {
	sync.Mutex
	paths []string
}

var openQRPreview = func(path string) error {
	return exec.Command("open", "-a", "Preview", path).Start()
}

func registerQRCleanupOnSignal() func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-ch:
			cleanupQRFiles()
			signal.Stop(ch)
			os.Exit(130)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

func cleanupQRFiles() {
	qrFiles.Lock()
	defer qrFiles.Unlock()
	for _, path := range qrFiles.paths {
		_ = os.Remove(path)
	}
	qrFiles.paths = nil
}

func secret(label string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("use an interactive local terminal for private input")
	}
	fmt.Fprint(os.Stderr, label, "（隐藏输入） ")
	data, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	defer clear(data)
	if len(data) == 0 {
		return "", errors.New("empty input")
	}
	return string(data), nil
}

func authenticator(phone bool) (user.Authenticator, error) {
	if phone {
		number, err := secret("Telegram 手机号（含国家码）")
		if err != nil {
			return nil, err
		}
		return account.Phone(strings.TrimSpace(number), secret), nil
	}
	if !term.IsTerminal(int(os.Stderr.Fd())) || !term.IsTerminal(int(os.Stdin.Fd())) {
		return nil, errors.New("use a local terminal for QR login")
	}
	return user.QR(user.QROptions{Show: showQR, Password: func(context.Context) (string, error) { return secret("Telegram 两步验证密码") }}), nil
}

func showQR(_ context.Context, token qrlogin.Token) error {
	return showQRForPlatform(token, runtime.GOOS, openQRPreview)
}

func showQRForPlatform(token qrlogin.Token, platform string, openPreview func(string) error) error {
	code, err := qr.Encode(token.URL(), qr.M)
	if err != nil {
		return errors.New("cannot generate Telegram login QR")
	}
	if platform == "darwin" {
		path, err := writeQRImage(code)
		if err == nil {
			if err = openPreview(path); err == nil {
				qrFiles.Lock()
				qrFiles.paths = append(qrFiles.paths, path)
				qrFiles.Unlock()
				fmt.Fprintln(os.Stderr, "已在“预览”中打开高清登录二维码。请用 Telegram「设置 → 设备 → 连接桌面设备」扫描。")
				return nil
			}
			_ = os.Remove(path)
		}
	}
	var out strings.Builder
	out.WriteString("\033[2J\033[H请在手机 Telegram 的 设置 → 设备 → 连接桌面设备 扫码授权 Tgbot。\n")
	for y := -4; y < code.Size+4; y += 2 {
		out.WriteString("\033[30;107m")
		for x := -4; x < code.Size+4; x++ {
			top, bottom := code.Black(x, y), code.Black(x, y+1)
			switch {
			case top && bottom:
				out.WriteRune('█')
			case top:
				out.WriteRune('▀')
			case bottom:
				out.WriteRune('▄')
			default:
				out.WriteByte(' ')
			}
		}
		out.WriteString("\033[0m\n")
	}
	_, err = fmt.Fprint(os.Stderr, out.String())
	return err
}

func writeQRImage(code *qr.Code) (string, error) {
	const scale = 12
	const quietZone = 4
	size := (code.Size + quietZone*2) * scale
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	white := color.White
	black := color.Black
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.Set(x, y, white)
		}
	}
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				left := (x + quietZone) * scale
				top := (y + quietZone) * scale
				for py := top; py < top+scale; py++ {
					for px := left; px < left+scale; px++ {
						img.Set(px, py, black)
					}
				}
			}
		}
	}

	file, err := os.CreateTemp("", "tgbot-login-qr-*.png")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := png.Encode(file, img); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}
