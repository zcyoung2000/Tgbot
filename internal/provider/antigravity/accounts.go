package antigravity

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"tgbot/internal/filelock"
)

const defaultAccountID = ""

type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func Accounts(dataDir string) ([]Account, error) {
	accounts, err := readAccounts(dataDir)
	if err != nil {
		return nil, err
	}
	accounts = append([]Account{{ID: defaultAccountID, Name: "CLI default"}}, accounts...)
	return accounts, nil
}

func AddAccount(dataDir, name string) (Account, error) {
	name = strings.TrimSpace(name)
	if !validAccountName(name) {
		return Account{}, errors.New("account name must contain 1 to 40 printable characters")
	}
	if strings.EqualFold(name, "CLI default") {
		return Account{}, errors.New("CLI default is a reserved Antigravity account name")
	}
	lock, err := lockAccounts(dataDir)
	if err != nil {
		return Account{}, err
	}
	defer lock.Close()
	accounts, err := readAccounts(dataDir)
	if err != nil {
		return Account{}, err
	}
	for _, account := range accounts {
		if strings.EqualFold(account.Name, name) {
			return Account{}, fmt.Errorf("Antigravity account %q already exists", name)
		}
	}
	var identifier [16]byte
	if _, err := rand.Read(identifier[:]); err != nil {
		return Account{}, fmt.Errorf("create Antigravity account ID: %w", err)
	}
	account := Account{ID: hex.EncodeToString(identifier[:]), Name: name}
	profile := accountDirectory(dataDir, account.ID)
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return Account{}, fmt.Errorf("create private Antigravity profile: %w", err)
	}
	if err := os.Chmod(profile, 0o700); err != nil {
		return Account{}, fmt.Errorf("secure Antigravity profile: %w", err)
	}
	accounts = append(accounts, account)
	if err := writeAccounts(dataDir, accounts); err != nil {
		_ = os.RemoveAll(profile)
		return Account{}, err
	}
	return account, nil
}

func FindAccount(dataDir, nameOrID string) (Account, error) {
	accounts, err := Accounts(dataDir)
	if err != nil {
		return Account{}, err
	}
	trimmed := strings.TrimSpace(nameOrID)
	if strings.EqualFold(trimmed, "default") {
		for _, account := range accounts {
			if account.ID == defaultAccountID {
				return account, nil
			}
		}
	}
	for _, account := range accounts {
		if strings.EqualFold(account.Name, trimmed) || account.ID == trimmed {
			return account, nil
		}
	}
	return Account{}, fmt.Errorf("unknown Antigravity account %q", nameOrID)
}

func ProfileDirectory(dataDir, accountID string) (string, error) {
	if accountID == defaultAccountID {
		return "", nil
	}
	accounts, err := readAccounts(dataDir)
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(accounts, func(account Account) bool { return account.ID == accountID }) {
		return "", fmt.Errorf("unknown Antigravity account ID %q", accountID)
	}
	return accountDirectory(dataDir, accountID), nil
}

func readAccounts(dataDir string) ([]Account, error) {
	path := accountsPath(dataDir)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Antigravity accounts: %w", err)
	}
	var accounts []Account
	if err := json.Unmarshal(data, &accounts); err != nil {
		return nil, fmt.Errorf("parse Antigravity accounts: %w", err)
	}
	seenIDs := make(map[string]bool, len(accounts))
	seenNames := make(map[string]bool, len(accounts))
	for _, account := range accounts {
		if len(account.ID) != 32 {
			return nil, errors.New("Antigravity account registry contains an invalid account ID")
		}
		if _, err := hex.DecodeString(account.ID); err != nil || !validAccountName(account.Name) {
			return nil, errors.New("Antigravity account registry contains an invalid account")
		}
		if seenIDs[account.ID] || seenNames[strings.ToLower(account.Name)] {
			return nil, errors.New("Antigravity account registry contains a duplicate account")
		}
		seenIDs[account.ID] = true
		seenNames[strings.ToLower(account.Name)] = true
	}
	return accounts, nil
}

func validAccountName(name string) bool {
	return name != "" && utf8.RuneCountInString(name) <= 40 && strings.IndexFunc(name, unicode.IsControl) < 0
}

func writeAccounts(dataDir string, accounts []Account) error {
	directory := filepath.Dir(accountsPath(dataDir))
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create Antigravity account directory: %w", err)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return fmt.Errorf("secure Antigravity account directory: %w", err)
	}
	data, err := json.MarshalIndent(accounts, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".accounts-*")
	if err != nil {
		return fmt.Errorf("create Antigravity account registry: %w", err)
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), accountsPath(dataDir)); err != nil {
		return fmt.Errorf("save Antigravity accounts: %w", err)
	}
	return nil
}

func accountsPath(dataDir string) string {
	return filepath.Join(dataDir, "providers", "antigravity", "accounts.json")
}

func RemoveAccount(dataDir, nameOrID string) (Account, error) {
	trimmed := strings.TrimSpace(nameOrID)
	if trimmed == "" {
		return Account{}, errors.New("account name or ID is required")
	}
	if strings.EqualFold(trimmed, "CLI default") || strings.EqualFold(trimmed, "default") {
		return Account{}, errors.New("CLI default cannot be removed")
	}
	lock, err := lockAccounts(dataDir)
	if err != nil {
		return Account{}, err
	}
	defer lock.Close()
	accounts, err := readAccounts(dataDir)
	if err != nil {
		return Account{}, err
	}
	index := slices.IndexFunc(accounts, func(account Account) bool {
		return strings.EqualFold(account.Name, trimmed) || account.ID == trimmed
	})
	if index < 0 {
		return Account{}, fmt.Errorf("unknown Antigravity account %q", nameOrID)
	}
	removed := accounts[index]
	accounts = append(accounts[:index], accounts[index+1:]...)
	if err := writeAccounts(dataDir, accounts); err != nil {
		return Account{}, err
	}
	if err := os.RemoveAll(accountDirectory(dataDir, removed.ID)); err != nil {
		return removed, fmt.Errorf("remove Antigravity profile directory: %w", err)
	}
	return removed, nil
}

func lockAccounts(dataDir string) (io.Closer, error) {
	directory := filepath.Dir(accountsPath(dataDir))
	return filelock.Lock(filepath.Join(directory, "accounts.lock"))
}

func accountDirectory(dataDir, accountID string) string {
	return filepath.Join(dataDir, "providers", "antigravity", "accounts", accountID)
}
