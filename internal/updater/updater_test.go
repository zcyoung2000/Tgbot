package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallationMode(t *testing.T) {
	root := t.TempDir()
	userPath := filepath.Join(root, "home", "alice", ".local", "bin", "tgbot")
	systemPath := filepath.Join(root, "usr", "local", "bin", "tgbot")
	for _, path := range []string{userPath, systemPath} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	userExecutable, err := resolvedPath(userPath)
	if err != nil {
		t.Fatal(err)
	}
	mode, installed, err := installationMode(userExecutable, userPath, systemPath)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "user" || installed != userPath {
		t.Fatalf("user installation = (%q, %q), want (%q, %q)", mode, installed, "user", userPath)
	}

	systemExecutable, err := resolvedPath(systemPath)
	if err != nil {
		t.Fatal(err)
	}
	mode, installed, err = installationMode(systemExecutable, userPath, systemPath)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "system" || installed != systemPath {
		t.Fatalf("system installation = (%q, %q), want (%q, %q)", mode, installed, "system", systemPath)
	}
}

func TestRunRejectsUnsupportedHostBeforeTouchingNetwork(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("Linux can reach the installation checks")
	}
	if err := Run(context.Background()); err == nil || !strings.Contains(err.Error(), "supports Linux") {
		t.Fatalf("Run error = %v", err)
	}
}

func TestInstalledExecutableAndSystemdGuards(t *testing.T) {
	executable, err := installedExecutable()
	if err != nil || !filepath.IsAbs(executable) {
		t.Fatalf("installed executable = %q, %v", executable, err)
	}

	binDir := t.TempDir()
	t.Setenv("PATH", binDir)
	if err := checkSystemd("system"); err == nil || !strings.Contains(err.Error(), "systemctl is required") {
		t.Fatalf("fixed-path systemd guard = %v", err)
	}
	systemdDir := filepath.Join(t.TempDir(), "systemd")
	if err := checkSystemdAt("system", systemdDir); err == nil || !strings.Contains(err.Error(), "systemctl is required") {
		t.Fatalf("missing systemctl error = %v", err)
	}

	systemctl := filepath.Join(binDir, "systemctl")
	if err := os.WriteFile(systemctl, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err = checkSystemdAt("system", systemdDir)
	if err == nil || !strings.Contains(err.Error(), "running systemd host") {
		t.Fatalf("system installation guard = %v", err)
	}
	if err := os.Mkdir(systemdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkSystemdAt("system", systemdDir); err != nil {
		t.Fatalf("systemd system check = %v", err)
	}
	err = checkSystemdAt("user", systemdDir)
	if err == nil || !strings.Contains(err.Error(), "user manager is unavailable") {
		t.Fatalf("unavailable user manager error = %v", err)
	}
	if err := os.WriteFile(systemctl, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkSystemdAt("user", systemdDir); err != nil {
		t.Fatalf("available user manager error = %v", err)
	}
}

func TestDownloadAndInstallMockReleaseAcrossFailureBranches(t *testing.T) {
	archive := makeBundle(t, nil)
	checksum := sha256.Sum256(archive)
	manifest := hex.EncodeToString(checksum[:]) + "  tgbot-linux-amd64.tar.gz\n"
	status := http.StatusOK
	archiveBody := archive
	manifestBody := []byte(manifest)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.WriteHeader(status)
		switch request.URL.Path {
		case "/tgbot-linux-amd64.tar.gz":
			_, _ = w.Write(archiveBody)
		case "/SHA256SUMS":
			_, _ = w.Write(manifestBody)
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	newClient := func() *http.Client { return server.Client() }

	for _, test := range []struct{ mode, installed string }{{mode: "system", installed: "/usr/local/bin/tgbot"}, {mode: "user", installed: "/home/test/.local/bin/tgbot"}} {
		t.Run(test.mode, func(t *testing.T) {
			lockPath := filepath.Join(t.TempDir(), "update.lock")
			called := false
			install := func(_ context.Context, mode, installed, workDir string) error {
				called = true
				if mode != test.mode || installed != test.installed {
					t.Fatalf("installer arguments = %q, %q", mode, installed)
				}
				if _, err := os.Stat(filepath.Join(workDir, "tgbot")); err != nil {
					t.Fatalf("staged binary missing: %v", err)
				}
				updater := "update-systemd.sh"
				if mode == "user" {
					updater = "update-user.sh"
				}
				if _, err := os.Stat(filepath.Join(workDir, "scripts", updater)); err != nil {
					t.Fatalf("staged updater missing: %v", err)
				}
				return nil
			}
			if err := downloadAndInstall(context.Background(), test.mode, test.installed, "amd64", lockPath, server.URL+"/", newClient(), install); err != nil || !called {
				t.Fatalf("download/install = %v, called=%v", err, called)
			}
		})
	}

	lockPath := filepath.Join(t.TempDir(), "update.lock")
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := downloadAndInstall(context.Background(), "system", "/usr/local/bin/tgbot", "amd64", lockPath, server.URL+"/", newClient(), func(context.Context, string, string, string) error { return nil }); err == nil {
		t.Fatal("opened a directory as update lock")
	}

	conflictPath := filepath.Join(t.TempDir(), "update.lock")
	conflict, err := os.OpenFile(conflictPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(conflict.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = conflict.Close()
		t.Fatal(err)
	}
	if err := downloadAndInstall(context.Background(), "system", "/usr/local/bin/tgbot", "amd64", conflictPath, server.URL+"/", newClient(), func(context.Context, string, string, string) error { return nil }); err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("locked update error = %v", err)
	}
	_ = unix.Flock(int(conflict.Fd()), unix.LOCK_UN)
	_ = conflict.Close()

	lockPath = filepath.Join(t.TempDir(), "update.lock")
	if err := downloadAndInstall(context.Background(), "system", "/usr/local/bin/tgbot", "armv7", lockPath, server.URL+"/", newClient(), func(context.Context, string, string, string) error { return nil }); err == nil || !strings.Contains(err.Error(), "unsupported Linux architecture") {
		t.Fatalf("unsupported architecture error = %v", err)
	}
	archiveBody = []byte("bad archive")
	if err := downloadAndInstall(context.Background(), "system", "/usr/local/bin/tgbot", "amd64", filepath.Join(t.TempDir(), "update.lock"), server.URL+"/", newClient(), func(context.Context, string, string, string) error { return nil }); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("bad checksum error = %v", err)
	}
	archiveBody = archive
	manifestBody = []byte("invalid manifest")
	if err := downloadAndInstall(context.Background(), "system", "/usr/local/bin/tgbot", "amd64", filepath.Join(t.TempDir(), "update.lock"), server.URL+"/", newClient(), func(context.Context, string, string, string) error { return nil }); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("missing checksum error = %v", err)
	}
	manifestBody = []byte(manifest)
	if err := downloadAndInstall(context.Background(), "system", "/usr/local/bin/tgbot", "amd64", filepath.Join(t.TempDir(), "update.lock"), server.URL+"/", newClient(), func(context.Context, string, string, string) error { return errors.New("installer failed") }); err == nil || !strings.Contains(err.Error(), "installer failed") {
		t.Fatalf("installer error = %v", err)
	}
	status = http.StatusNotFound
	if err := downloadAndInstall(context.Background(), "system", "/usr/local/bin/tgbot", "amd64", filepath.Join(t.TempDir(), "update.lock"), server.URL+"/", newClient(), func(context.Context, string, string, string) error { return nil }); err == nil || !strings.Contains(err.Error(), "download latest Linux release") {
		t.Fatalf("download HTTP failure = %v", err)
	}
}

func TestRunReleaseInstallerSelectsModeAndReturnsProcessErrors(t *testing.T) {
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "installer-args")
	if err := os.WriteFile(filepath.Join(binDir, "sh"), []byte("#!/bin/sh\nprintf '%s\n' \"$@\" > \"$TGBOT_TEST_INSTALL_ARGS\"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("TGBOT_TEST_INSTALL_ARGS", logPath)
	workDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct {
		name, script string
		want         []string
	}{
		{name: "system", script: "update-systemd.sh", want: []string{filepath.Join(workDir, "scripts", "update-systemd.sh"), filepath.Join(workDir, "tgbot")}},
		{name: "user", script: "update-user.sh", want: []string{filepath.Join(workDir, "scripts", "update-user.sh"), filepath.Join(workDir, "tgbot"), "/home/test/.local/bin/tgbot"}},
	} {
		if err := os.WriteFile(filepath.Join(workDir, "scripts", mode.script), []byte("script"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "tgbot"), []byte("binary"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := runReleaseInstaller(context.Background(), mode.name, "/home/test/.local/bin/tgbot", workDir); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Fields(string(data))
		if len(got) != len(mode.want) {
			t.Fatalf("%s installer arguments = %#v", mode.name, got)
		}
		for index := range got {
			if got[index] != mode.want[index] {
				t.Fatalf("%s installer args = %#v, want %#v", mode.name, got, mode.want)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(binDir, "sh"), []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runReleaseInstaller(context.Background(), "system", "/usr/local/bin/tgbot", workDir); err == nil {
		t.Fatal("installer process failure was ignored")
	}
}

func TestInstallationModeRejectsUninstalledAndResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	userPath := filepath.Join(root, "home", ".local", "bin", "tgbot")
	systemPath := filepath.Join(root, "usr", "local", "bin", "tgbot")
	if err := os.MkdirAll(filepath.Dir(userPath), 0o700); err != nil {
		t.Fatal(err)
	}
	realPath := filepath.Join(root, "real-tgbot")
	if err := os.WriteFile(realPath, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, userPath); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolvedPath(realPath)
	if err != nil {
		t.Fatal(err)
	}
	mode, installed, err := installationMode(resolved, userPath, systemPath)
	if err != nil || mode != "user" || installed != userPath {
		t.Fatalf("symlink installation = %q, %q, %v", mode, installed, err)
	}
	if _, _, err := installationMode(filepath.Join(root, "other"), userPath, systemPath); err == nil {
		t.Fatal("accepted executable outside installation paths")
	}
}

func TestVerifyChecksumRejectsMalformedMissingDuplicateAndMismatch(t *testing.T) {
	asset := []byte("release")
	sum := sha256.Sum256(asset)
	valid := hex.EncodeToString(sum[:])
	if err := verifyChecksum([]byte(valid+"  tgbot-linux-amd64.tar.gz\n"), "tgbot-linux-amd64.tar.gz", asset); err != nil {
		t.Fatal(err)
	}
	for _, manifest := range []string{
		"",
		"bad  other.tar.gz\n",
		"not-a-hash  tgbot-linux-amd64.tar.gz\n",
		valid + "  tgbot-linux-amd64.tar.gz\n" + valid + " *tgbot-linux-amd64.tar.gz\n",
	} {
		if err := verifyChecksum([]byte(manifest), "tgbot-linux-amd64.tar.gz", asset); err == nil {
			t.Errorf("accepted invalid checksum manifest %q", manifest)
		}
	}
	wrong := sha256.Sum256([]byte("different"))
	if err := verifyChecksum([]byte(hex.EncodeToString(wrong[:])+"  tgbot-linux-amd64.tar.gz"), "tgbot-linux-amd64.tar.gz", asset); err == nil {
		t.Fatal("accepted checksum mismatch")
	}
}

func TestDownloadHandlesSuccessHTTPFailureOversizeAndCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "payload")
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/large":
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, io.LimitReader(strings.NewReader(strings.Repeat("x", 1<<20)), 1<<20))
		}
	}))
	defer server.Close()
	data, err := download(context.Background(), server.Client(), server.URL+"/ok")
	if err != nil || string(data) != "payload" {
		t.Fatalf("download success = %q, %v", data, err)
	}
	if _, err := download(context.Background(), server.Client(), server.URL+"/missing"); err == nil {
		t.Fatal("download accepted non-200 response")
	}
	largeClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(io.LimitReader(zeroReader{}, maxAssetSize+1))}, nil
	})}
	if _, err := download(context.Background(), largeClient, "http://example.invalid/large"); err == nil {
		t.Fatal("download accepted an oversized release asset")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := download(ctx, server.Client(), server.URL+"/ok"); err == nil {
		t.Fatal("download accepted canceled context")
	}
	if _, err := download(context.Background(), server.Client(), "://bad-url"); err == nil {
		t.Fatal("download accepted invalid URL")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestExtractBundleRequiresExactRegularFileSet(t *testing.T) {
	data := makeBundle(t, nil)
	destination := t.TempDir()
	if err := extractBundle(data, destination); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(destination, "tgbot"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("executable mode = %v, error = %v", info.Mode().Perm(), err)
	}
	if got, err := os.ReadFile(filepath.Join(destination, "config", "bots.example.json")); err != nil || string(got) != "config/bots.example.json" {
		t.Fatalf("extracted config = %q, error = %v", got, err)
	}

	for _, test := range []struct {
		name  string
		alter func([]bundleEntry) []bundleEntry
	}{
		{"missing", func(entries []bundleEntry) []bundleEntry { return entries[:len(entries)-1] }},
		{"unknown", func(entries []bundleEntry) []bundleEntry { return append(entries, bundleEntry{name: "unexpected"}) }},
		{"duplicate", func(entries []bundleEntry) []bundleEntry { return append(entries, entries[0]) }},
		{"directory", func(entries []bundleEntry) []bundleEntry {
			return append(entries, bundleEntry{name: bundleFiles[0], typeflag: tar.TypeDir})
		}},
		{"oversize", func(entries []bundleEntry) []bundleEntry { entries[0].size = maxFileSize + 1; return entries }},
	} {
		entries := make([]bundleEntry, len(bundleFiles))
		for i, name := range bundleFiles {
			entries[i] = bundleEntry{name: name}
		}
		if err := extractBundle(makeBundleEntries(t, test.alter(entries)), t.TempDir()); err == nil {
			t.Errorf("accepted %s bundle", test.name)
		}
	}
	for _, invalid := range [][]byte{[]byte("not gzip"), gzipBytes(t, func(*tar.Writer) {})} {
		if err := extractBundle(invalid, t.TempDir()); err == nil {
			t.Fatal("accepted invalid or incomplete archive")
		}
	}
}

type bundleEntry struct {
	name     string
	typeflag byte
	size     int64
}

func makeBundle(t *testing.T, alter func([]bundleEntry) []bundleEntry) []byte {
	entries := make([]bundleEntry, len(bundleFiles))
	for i, name := range bundleFiles {
		entries[i] = bundleEntry{name: name}
	}
	if alter != nil {
		entries = alter(entries)
	}
	return makeBundleEntries(t, entries)
}

func makeBundleEntries(t *testing.T, entries []bundleEntry) []byte {
	var compressed bytes.Buffer
	gzipWriter := gzip.NewWriter(&compressed)
	tarWriter := tar.NewWriter(gzipWriter)
	for _, entry := range entries {
		size := entry.size
		if size == 0 {
			size = int64(len(entry.name))
		}
		typeflag := entry.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		if err := tarWriter.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o600, Size: size, Typeflag: typeflag}); err != nil {
			t.Fatal(err)
		}
		if typeflag == tar.TypeReg {
			var content io.Reader = strings.NewReader(entry.name)
			if entry.size > maxFileSize {
				content = zeroReader{}
			}
			if _, err := io.CopyN(tarWriter, content, size); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func gzipBytes(t *testing.T, write func(*tar.Writer)) []byte {
	var compressed bytes.Buffer
	gzipWriter := gzip.NewWriter(&compressed)
	tarWriter := tar.NewWriter(gzipWriter)
	write(tarWriter)
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}
