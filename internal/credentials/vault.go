package credentials

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"tgbot/internal/filelock"
)

type Vault struct {
	dir  string
	aead cipher.AEAD
}

func Open(root string) (*Vault, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return open(root, filepath.Join(base, "tgbot", "master.key"))
}

func open(root, keyPath string) (*Vault, error) {
	dir := filepath.Join(root, "credentials")
	for _, path := range []string{dir, filepath.Dir(keyPath)} {
		if err := os.MkdirAll(path, 0700); err != nil {
			return nil, err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("private directory required (0700): %s", path)
		}
	}
	if _, err := os.Lstat(keyPath); errors.Is(err, os.ErrNotExist) {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		// Publish a fully written key only if another process hasn't won the race.
		if err := writeFile(keyPath, key, true); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := os.Lstat(keyPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("private master key file required (0600)")
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid Tgbot master key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Vault{dir: dir, aead: aead}, nil
}

func writeFile(path string, data []byte, exclusive bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if exclusive {
		return os.Link(f.Name(), path)
	}
	return os.Rename(f.Name(), path)
}

func (v *Vault) Lock() (io.Closer, error) {
	handle, err := filelock.TryLock(filepath.Join(v.dir, "management.lock"))
	if errors.Is(err, filelock.ErrBusy) {
		return nil, errors.New("another Tgbot account command is active")
	}
	return handle, err
}

func (v *Vault) RLock() (io.Closer, error) {
	handle, err := filelock.TryRLock(filepath.Join(v.dir, "management.lock"))
	if errors.Is(err, filelock.ErrBusy) {
		return nil, errors.New("another Tgbot account command is active")
	}
	return handle, err
}

func (v *Vault) Save(name string, value any) error {
	if !validName(name) {
		return errors.New("invalid credential name")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	sealed := v.aead.Seal(nil, nil, data, []byte(name))
	return writeFile(filepath.Join(v.dir, name+".enc"), sealed, false)
}
func (v *Vault) Load(name string, value any) error {
	if !validName(name) {
		return errors.New("invalid credential name")
	}
	data, err := os.ReadFile(filepath.Join(v.dir, name+".enc"))
	if err != nil {
		return err
	}
	plain, err := v.aead.Open(nil, nil, data, []byte(name))
	if err != nil {
		return fmt.Errorf("cannot decrypt %s with this user's Tgbot key", name)
	}
	return json.Unmarshal(plain, value)
}

func validName(name string) bool {
	return name != "." && name != ".." && filepath.IsLocal(name) && filepath.Base(name) == name
}
