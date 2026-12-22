package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	repository   = "https://github.com/zcyoung2000/Tgbot"
	maxAssetSize = 128 << 20
	maxFileSize  = 96 << 20
)

var bundleFiles = []string{
	"tgbot",
	"config/bots.example.json",
	"deploy/tgbot.service",
	"scripts/install-systemd.sh",
	"scripts/update-systemd.sh",
	"deploy/tgbot-user.service",
	"scripts/update-user.sh",
}

// Run downloads and verifies the latest Linux release, then invokes the updater
// that matches the current installation scope.
func Run(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return errors.New("the built-in updater currently supports Linux systemd installations")
	}
	executable, err := installedExecutable()
	if err != nil {
		return err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("determine current user's home directory: %w", err)
	}
	userPath := filepath.Join(home, ".local", "bin", "tgbot")
	mode, installedPath, err := installationMode(executable, userPath, "/usr/local/bin/tgbot")
	if err != nil {
		return err
	}
	if mode == "user" && os.Geteuid() == 0 {
		return errors.New("the user installation must be updated as its owning regular account, without sudo")
	}
	if mode == "system" && os.Geteuid() != 0 {
		return errors.New("this is a system-wide installation at /usr/local/bin/tgbot; updating it requires root. For a user-level installation, install Tgbot under ~/.local/bin")
	}
	if err := checkSystemd(mode); err != nil {
		return err
	}

	lockPath := "/run/lock/tgbot-update.lock"
	if mode == "user" {
		lockDir := filepath.Join(home, ".local", "state", "tgbot")
		if err := os.MkdirAll(lockDir, 0o700); err != nil {
			return fmt.Errorf("create user update lock directory: %w", err)
		}
		if err := os.Chmod(lockDir, 0o700); err != nil {
			return fmt.Errorf("secure user update lock directory: %w", err)
		}
		lockPath = filepath.Join(lockDir, "update.lock")
	}
	return downloadAndInstall(ctx, mode, installedPath, runtime.GOARCH, lockPath, repository+"/releases/latest/download/", &http.Client{Timeout: 4 * time.Minute}, runReleaseInstaller)
}

type releaseInstaller func(context.Context, string, string, string) error

func downloadAndInstall(ctx context.Context, mode, installedPath, architecture, lockPath, baseURL string, client *http.Client, install releaseInstaller) error {
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open update lock: %w", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("another Tgbot update is already in progress")
	}
	if architecture != "amd64" && architecture != "arm64" {
		return fmt.Errorf("unsupported Linux architecture %q", architecture)
	}

	archiveName := "tgbot-linux-" + architecture + ".tar.gz"
	archive, err := download(ctx, client, baseURL+archiveName)
	if err != nil {
		return fmt.Errorf("download latest Linux release: %w", err)
	}
	checksums, err := download(ctx, client, baseURL+"SHA256SUMS")
	if err != nil {
		return fmt.Errorf("download release checksums: %w", err)
	}
	if err := verifyChecksum(checksums, archiveName, archive); err != nil {
		return err
	}

	workDir, err := os.MkdirTemp("", "tgbot-update-")
	if err != nil {
		return fmt.Errorf("create update staging directory: %w", err)
	}
	defer os.RemoveAll(workDir)
	if err := extractBundle(archive, workDir); err != nil {
		return err
	}

	return install(ctx, mode, installedPath, workDir)
}

func runReleaseInstaller(ctx context.Context, mode, installedPath, workDir string) error {
	updaterName := "update-systemd.sh"
	if mode == "user" {
		updaterName = "update-user.sh"
	}
	updaterPath := filepath.Join(workDir, "scripts", updaterName)
	binaryPath := filepath.Join(workDir, "tgbot")
	commandArgs := []string{updaterPath, binaryPath}
	if mode == "user" {
		commandArgs = append(commandArgs, installedPath)
	}
	command := exec.CommandContext(ctx, "sh", commandArgs...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("install the downloaded release: %w", err)
	}
	return nil
}

func installedExecutable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("determine running Tgbot executable: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", fmt.Errorf("resolve running Tgbot executable: %w", err)
	}
	return filepath.Abs(resolved)
}

func installationMode(executable, userPath, systemPath string) (mode, installedPath string, err error) {
	userResolved, userErr := resolvedPath(userPath)
	if userErr == nil && executable == userResolved {
		userPath, err = filepath.Abs(userPath)
		return "user", userPath, err
	}
	systemResolved, systemErr := resolvedPath(systemPath)
	if systemErr == nil && executable == systemResolved {
		systemPath, err = filepath.Abs(systemPath)
		return "system", systemPath, err
	}
	return "", "", fmt.Errorf("this Tgbot binary is not installed at ~/.local/bin/tgbot or /usr/local/bin/tgbot (running from %s)", executable)
}

func resolvedPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

func checkSystemd(mode string) error {
	return checkSystemdAt(mode, "/run/systemd/system")
}

func checkSystemdAt(mode, systemdDirectory string) error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemctl is required to update the Tgbot service")
	}
	if _, err := os.Stat(systemdDirectory); err != nil {
		return errors.New("a running systemd host is required to update Tgbot")
	}
	if mode == "user" {
		command := exec.Command("systemctl", "--user", "show-environment")
		if err := command.Run(); err != nil {
			return errors.New("the systemd user manager is unavailable; log in as the Tgbot account and retry")
		}
	}
	return nil
}

func download(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub returned %s for %s", response.Status, request.URL)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAssetSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAssetSize {
		return nil, fmt.Errorf("release asset exceeds %d bytes", maxAssetSize)
	}
	return data, nil
}

func verifyChecksum(checksums []byte, assetName string, asset []byte) error {
	var expected string
	for _, line := range strings.Split(string(checksums), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.TrimPrefix(fields[1], "*") != assetName {
			continue
		}
		if expected != "" {
			return fmt.Errorf("release checksum manifest contains duplicate entries for %s", assetName)
		}
		expected = fields[0]
	}
	if len(expected) != sha256.Size*2 {
		return fmt.Errorf("release checksum manifest has no valid SHA-256 entry for %s", assetName)
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return fmt.Errorf("release checksum for %s is malformed", assetName)
	}
	actual := sha256.Sum256(asset)
	if !strings.EqualFold(expected, hex.EncodeToString(actual[:])) {
		return fmt.Errorf("SHA-256 verification failed for %s", assetName)
	}
	return nil
}

func extractBundle(data []byte, destination string) error {
	allowed := make(map[string]bool, len(bundleFiles))
	for _, name := range bundleFiles {
		allowed[name] = true
	}
	seen := make(map[string]bool, len(bundleFiles))
	gzipReader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("open compressed Linux release bundle: %w", err)
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read Linux release bundle: %w", err)
		}
		if !allowed[header.Name] || seen[header.Name] || header.Typeflag != tar.TypeReg {
			return fmt.Errorf("Linux release bundle contains unexpected entry %q", header.Name)
		}
		if header.Size < 0 || header.Size > maxFileSize {
			return fmt.Errorf("Linux release entry %q exceeds the allowed size", header.Name)
		}
		seen[header.Name] = true
		path := filepath.Join(destination, filepath.FromSlash(header.Name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("create staging directory for %q: %w", header.Name, err)
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("create staged file %q: %w", header.Name, err)
		}
		_, copyErr := io.CopyN(file, reader, header.Size)
		closeErr := file.Close()
		if copyErr != nil {
			return fmt.Errorf("extract staged file %q: %w", header.Name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close staged file %q: %w", header.Name, closeErr)
		}
	}
	if len(seen) != len(bundleFiles) {
		return errors.New("Linux release bundle is missing required installation files")
	}
	return os.Chmod(filepath.Join(destination, "tgbot"), 0o755)
}
