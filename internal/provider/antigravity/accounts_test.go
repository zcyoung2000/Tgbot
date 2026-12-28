package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccountsHavePrivateIndependentProfiles(t *testing.T) {
	dataDir := t.TempDir()
	accounts, err := Accounts(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 || accounts[0].ID != "" || accounts[0].Name != "CLI default" {
		t.Fatalf("initial accounts = %#v", accounts)
	}

	personal, err := AddAccount(dataDir, "Personal")
	if err != nil {
		t.Fatal(err)
	}
	work, err := AddAccount(dataDir, "Work")
	if err != nil {
		t.Fatal(err)
	}
	personalHome, err := ProfileDirectory(dataDir, personal.ID)
	if err != nil {
		t.Fatal(err)
	}
	workHome, err := ProfileDirectory(dataDir, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if personalHome == workHome || personalHome == "" || workHome == "" {
		t.Fatalf("account homes are not isolated: personal=%q work=%q", personalHome, workHome)
	}
	for _, directory := range []string{personalHome, workHome} {
		info, err := os.Stat(directory)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Errorf("profile %s mode = %o, want 700", directory, info.Mode().Perm())
		}
	}
	registry, err := os.Stat(accountsPath(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	if registry.Mode().Perm() != 0o600 {
		t.Fatalf("account registry mode = %o, want 600", registry.Mode().Perm())
	}
	if _, err := AddAccount(dataDir, "personal"); err == nil {
		t.Fatal("duplicate account name was accepted")
	}
	if found, err := FindAccount(dataDir, "Work"); err != nil || found.ID != work.ID {
		t.Fatalf("find account = %#v, %v", found, err)
	}
	if found, err := FindAccount(dataDir, "default"); err != nil || found.ID != "" || found.Name != "CLI default" {
		t.Fatalf("find default account alias = %#v, %v", found, err)
	}
}

func TestWithGeminiHomeReplacesInheritedAccount(t *testing.T) {
	environment := []string{"PATH=/bin", "GEMINI_HOME=/old/account", "OTHER=value"}
	result := WithGeminiHome(environment, filepath.Join("/profiles", "work"))
	if strings.Join(result, "\n") != "PATH=/bin\nOTHER=value\nGEMINI_HOME=/profiles/work" {
		t.Fatalf("environment = %#v", result)
	}
	unchanged := WithGeminiHome(environment, "")
	if strings.Join(unchanged, "\n") != strings.Join(environment, "\n") {
		t.Fatalf("default account environment changed: %#v", unchanged)
	}
}

func TestAccountsRejectInvalidNamesAndUnknownProfiles(t *testing.T) {
	dataDir := t.TempDir()
	for _, name := range []string{"", "CLI default", "\n", strings.Repeat("x", 41)} {
		if _, err := AddAccount(dataDir, name); err == nil {
			t.Errorf("accepted invalid account name %q", name)
		}
	}
	if _, err := FindAccount(dataDir, "missing"); err == nil {
		t.Fatal("found an unknown account")
	}
	if directory, err := ProfileDirectory(dataDir, ""); err != nil || directory != "" {
		t.Fatalf("default profile directory = %q, %v", directory, err)
	}
	if _, err := ProfileDirectory(dataDir, "missing"); err == nil {
		t.Fatal("resolved an unknown profile")
	}
}

func TestAccountsRejectMalformedDuplicateRegistries(t *testing.T) {
	dataDir := t.TempDir()
	path := accountsPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, accounts := range [][]Account{
		{{ID: "short", Name: "one"}},
		{{ID: strings.Repeat("g", 32), Name: "one"}},
		{{ID: strings.Repeat("a", 32), Name: "one"}, {ID: strings.Repeat("a", 32), Name: "two"}},
		{{ID: strings.Repeat("a", 32), Name: "one"}, {ID: strings.Repeat("b", 32), Name: "ONE"}},
	} {
		data, err := json.Marshal(accounts)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Accounts(dataDir); err == nil {
			t.Errorf("accepted invalid registry %#v", accounts)
		}
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Accounts(dataDir); err == nil {
		t.Fatal("accepted malformed account registry")
	}
}

func TestAccountWritersRejectBlockedDirectoriesAndLockPaths(t *testing.T) {
	root := t.TempDir()
	blocked := filepath.Join(root, "file")
	if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeAccounts(filepath.Join(blocked, "nested"), nil); err == nil {
		t.Fatal("wrote account registry below a regular file")
	}

	dataDir := t.TempDir()
	lockPath := filepath.Join(filepath.Dir(accountsPath(dataDir)), "accounts.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := lockAccounts(dataDir); err == nil {
		t.Fatal("locked a directory as the account lock file")
	}
}

func TestAccountWriterCannotReplaceRegistryDirectory(t *testing.T) {
	dataDir := t.TempDir()
	path := accountsPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAccounts(dataDir, []Account{{ID: strings.Repeat("a", 32), Name: "Work"}}); err == nil {
		t.Fatal("replaced a directory with the account registry file")
	}
}

func TestRemoveAccountDeletesProfileAndProtectsDefault(t *testing.T) {
	dataDir := t.TempDir()
	work, err := AddAccount(dataDir, "Work")
	if err != nil {
		t.Fatal(err)
	}
	home, err := ProfileDirectory(dataDir, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveAccount(dataDir, "default"); err == nil {
		t.Fatal("removed CLI default")
	}
	if _, err := RemoveAccount(dataDir, "CLI default"); err == nil {
		t.Fatal("removed CLI default by name")
	}
	if _, err := RemoveAccount(dataDir, "missing"); err == nil {
		t.Fatal("removed missing account")
	}
	removed, err := RemoveAccount(dataDir, "work")
	if err != nil {
		t.Fatalf("RemoveAccount: %v", err)
	}
	if removed.ID != work.ID {
		t.Fatalf("removed ID = %q, want %q", removed.ID, work.ID)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("profile dir still exists: %v", err)
	}
	accounts, err := Accounts(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 || accounts[0].ID != "" {
		t.Fatalf("remaining accounts = %#v", accounts)
	}
}
