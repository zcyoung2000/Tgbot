package antigravity

import (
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
