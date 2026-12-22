package credentials

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVaultEncryptsAndRoundTripsValues(t *testing.T) {
	root := t.TempDir()
	vault, err := open(filepath.Join(root, "data"), filepath.Join(root, "config", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	value := map[string]any{"token": "secret", "number": 42}
	if err := vault.Save("manager", value); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := vault.Load("manager", &got); err != nil {
		t.Fatal(err)
	}
	if got["token"] != "secret" || got["number"].(float64) != 42 {
		t.Fatalf("round trip value = %#v", got)
	}
	plaintext, err := os.ReadFile(filepath.Join(root, "data", "credentials", "manager.enc"))
	if err != nil {
		t.Fatal(err)
	}
	if string(plaintext) == "{\"token\":\"secret\",\"number\":42}" {
		t.Fatal("credential was stored as plaintext")
	}
	if info, err := os.Stat(filepath.Join(root, "config", "master.key")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("master key permissions = %v, error = %v", info.Mode().Perm(), err)
	}
}

func TestVaultRejectsInvalidNamesAndTampering(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	vault, err := open(filepath.Join(root, "data"), filepath.Join(root, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape", "a/b", "", "."} {
		if err := vault.Save(name, "value"); err == nil {
			t.Errorf("accepted invalid credential name %q", name)
		}
	}
	if err := vault.Save("item", "value"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "data", "credentials", "item.enc")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := vault.Load("item", &got); err == nil {
		t.Fatal("tampered credential unexpectedly decrypted")
	}
}

func TestVaultLockRejectsConcurrentManagementCommand(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	vault, err := open(filepath.Join(root, "data"), filepath.Join(root, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := vault.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := vault.Lock(); err == nil {
		second.Close()
		t.Fatal("second management lock unexpectedly succeeded")
	}
}

func TestOpenRejectsInsecureDirectoriesAndKeys(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	key := filepath.Join(root, "master.key")
	if err := os.MkdirAll(filepath.Join(data, "credentials"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := open(data, key); err == nil {
		t.Fatal("accepted an insecure credentials directory")
	}
	root = t.TempDir()
	data = filepath.Join(root, "data")
	key = filepath.Join(root, "master.key")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := open(data, key); err == nil {
		t.Fatal("accepted an invalid master key")
	}
}

func TestVaultRejectsBlockedDirectoriesFilesAndLockPath(t *testing.T) {
	root := t.TempDir()
	blockedData := filepath.Join(root, "data-file")
	if err := os.WriteFile(blockedData, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := open(blockedData, filepath.Join(root, "config", "master.key")); err == nil {
		t.Fatal("opened credentials below regular file")
	}
	blockedKeyParent := filepath.Join(root, "key-file")
	if err := os.WriteFile(blockedKeyParent, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := open(filepath.Join(root, "data"), filepath.Join(blockedKeyParent, "master.key")); err == nil {
		t.Fatal("opened key below regular file")
	}

	lockRoot := t.TempDir()
	vault, err := open(filepath.Join(lockRoot, "data"), filepath.Join(lockRoot, "config", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(vault.dir, "management.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.Lock(); err == nil {
		t.Fatal("locked a directory as management lock")
	}
}

func TestVaultReportsCredentialReadTypeAndWriteFailures(t *testing.T) {
	root := t.TempDir()
	vault, err := open(filepath.Join(root, "data"), filepath.Join(root, "config", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("object", map[string]string{"value": "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("unsupported", make(chan int)); err == nil {
		t.Fatal("saved an unsupported JSON value")
	}
	path := filepath.Join(vault.dir, "blocked.enc")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("blocked", "value"); err == nil {
		t.Fatal("overwrote an unremovable credential directory")
	}
	if err := vault.Load("missing", new(string)); !os.IsNotExist(err) {
		t.Fatalf("missing credential error = %v", err)
	}
	if err := os.Mkdir(filepath.Join(vault.dir, "directory.enc"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := vault.Load("directory", new(string)); err == nil {
		t.Fatal("read a directory as a credential")
	}
	if err := vault.Save("valid", "value"); err != nil {
		t.Fatal(err)
	}
	if err := vault.Load("valid", new(int)); err == nil {
		t.Fatal("decoded credential into an incompatible type")
	}
}

func TestOpenUsesUserConfigDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	vault, err := Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Save("token", "value"); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := vault.Load("token", &value); err != nil || value != "value" {
		t.Fatalf("value = %q, error = %v", value, err)
	}
}
