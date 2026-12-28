package skill

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"

	"tgbot/internal/filelock"
)

type DisabledStore struct {
	path string
}

func NewDisabledStore(botDataDir string) *DisabledStore {
	return &DisabledStore{path: filepath.Join(botDataDir, "disabled-skills.json")}
}

func (d *DisabledStore) Load() (map[string]bool, error) {
	data, err := os.ReadFile(d.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		return map[string]bool{}, nil
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		if n != "" {
			out[n] = true
		}
	}
	return out, nil
}

func (d *DisabledStore) SetEnabled(name string, enabled bool) error {
	if err := validateName(name); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(d.path), 0o700); err != nil {
		return err
	}
	lock, err := filelock.Lock(filepath.Join(filepath.Dir(d.path), ".disabled-skills.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := d.Load()
	if err != nil {
		return err
	}
	if enabled {
		delete(current, name)
	} else {
		current[name] = true
	}
	names := make([]string, 0, len(current))
	for n := range current {
		names = append(names, n)
	}
	sort.Strings(names)
	data, err := json.MarshalIndent(names, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(d.path), ".disabled-skills-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), d.path)
}
