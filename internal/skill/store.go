package skill

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
	"tgbot/internal/filelock"
)

const MaxDocumentBytes = 256 * 1024

var namePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

type Document struct {
	Name            string        `json:"name"`
	Description     string        `json:"description"`
	Content         string        `json:"content,omitempty"`
	Source          string        `json:"source,omitempty"`
	OverridesGlobal bool          `json:"overridesGlobal,omitempty"`
	Disabled        bool          `json:"disabled,omitempty"`
	Warnings        []RiskWarning `json:"warnings,omitempty"`
}

// Library combines shared and Bot-private stores. Bot-private documents override
// shared documents with the same name. Mutations remain scoped to Local.
type Library struct {
	Global   *Store
	Local    *Store
	Disabled map[string]bool
}

func NewLibrary(global, local *Store) *Library { return &Library{Global: global, Local: local} }

func NewLibraryWithDisabled(global, local *Store, disabled map[string]bool) *Library {
	return &Library{Global: global, Local: local, Disabled: disabled}
}

func (l *Library) List() ([]Document, error) {
	merged := make(map[string]Document)
	globalNames := make(map[string]bool)
	if l.Global != nil {
		documents, err := l.Global.List()
		if err != nil {
			return nil, err
		}
		for _, document := range documents {
			globalNames[document.Name] = true
			document.Source = "global"
			merged[document.Name] = document
		}
	}
	if l.Local != nil {
		documents, err := l.Local.List()
		if err != nil {
			return nil, err
		}
		for _, document := range documents {
			document.Source = "bot"
			document.OverridesGlobal = globalNames[document.Name]
			merged[document.Name] = document
		}
	}
	result := make([]Document, 0, len(merged))
	for _, document := range merged {
		if l.Disabled[document.Name] {
			document.Disabled = true
		}
		result = append(result, document)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func (l *Library) ListEnabled() ([]Document, error) {
	all, err := l.List()
	if err != nil {
		return nil, err
	}
	out := make([]Document, 0, len(all))
	for _, doc := range all {
		if !doc.Disabled {
			out = append(out, doc)
		}
	}
	return out, nil
}

func (l *Library) Get(name string) (Document, error) {
	if l.Local != nil {
		document, err := l.Local.Get(name)
		if err == nil {
			document.Source = "bot"
			if l.Global != nil {
				if _, gErr := l.Global.Get(name); gErr == nil {
					document.OverridesGlobal = true
				}
			}
			return document, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Document{}, err
		}
	}
	if l.Global != nil {
		document, err := l.Global.Get(name)
		if err == nil {
			document.Source = "global"
		}
		return document, err
	}
	return Document{}, os.ErrNotExist
}

type Store struct {
	root string
}

func NewStore(root string) (*Store, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return nil, err
	}
	return &Store{root: root}, nil
}

func (s *Store) List() ([]Document, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	documents := make([]Document, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !namePattern.MatchString(entry.Name()) {
			continue
		}
		document, err := s.read(entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			slog.Warn("skip invalid skill document", "skill", entry.Name(), "error", err)
			continue
		}
		document.Content = ""
		documents = append(documents, document)
	}
	sort.Slice(documents, func(i, j int) bool { return documents[i].Name < documents[j].Name })
	return documents, nil
}

func (s *Store) Get(name string) (Document, error) {
	if err := validateName(name); err != nil {
		return Document{}, err
	}
	return s.read(name)
}

func (s *Store) lock() (io.Closer, error) {
	return filelock.Lock(filepath.Join(s.root, ".skills.lock"))
}

func (s *Store) Create(name, content string) error {
	if err := validateName(name); err != nil {
		return err
	}
	document, err := parse(name, content)
	if err != nil {
		return err
	}
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	directory := filepath.Join(s.root, name)
	if err := os.Mkdir(directory, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("skill %q already exists", name)
		}
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte(document.Content), 0o600); err != nil {
		_ = os.Remove(directory)
		return err
	}
	return nil
}

func (s *Store) Update(name, content string) error {
	if err := validateName(name); err != nil {
		return err
	}
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := s.read(name); err != nil {
		return err
	}
	document, err := parse(name, content)
	if err != nil {
		return err
	}
	directory := filepath.Join(s.root, name)
	temporary, err := os.CreateTemp(directory, ".SKILL.md-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.WriteString(document.Content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, filepath.Join(directory, "SKILL.md"))
}

func (s *Store) Delete(name string) error {
	if err := validateName(name); err != nil {
		return err
	}
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := s.read(name); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.root, name))
}

func (s *Store) read(name string) (Document, error) {
	directory := filepath.Join(s.root, name)
	directoryInfo, err := os.Lstat(directory)
	if err != nil {
		return Document{}, err
	}
	if !directoryInfo.IsDir() || directoryInfo.Mode()&os.ModeSymlink != 0 {
		return Document{}, fmt.Errorf("skill %q is not a regular directory", name)
	}
	path := filepath.Join(directory, "SKILL.md")
	info, err := os.Lstat(path)
	if err != nil {
		return Document{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxDocumentBytes {
		return Document{}, fmt.Errorf("skill %q is not a regular file within the size limit", name)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return Document{}, err
	}
	return parse(name, string(content))
}

func parse(name, content string) (Document, error) {
	if len(content) > MaxDocumentBytes {
		return Document{}, fmt.Errorf("skill document exceeds %d bytes", MaxDocumentBytes)
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return Document{}, errors.New("skill must start with YAML frontmatter")
	}
	rest := normalized[4:]
	lines := strings.Split(rest, "\n")
	endLine := -1
	bodyOffset := 0
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			endLine = i
			bodyOffset += len(line) + 1
			break
		}
		bodyOffset += len(line) + 1
	}
	if endLine < 0 {
		return Document{}, errors.New("skill frontmatter must end with ---")
	}
	headerText := strings.Join(lines[:endLine], "\n")
	var raw map[string]any
	if strings.TrimSpace(headerText) != "" {
		if err := yaml.Unmarshal([]byte(headerText), &raw); err != nil {
			return Document{}, errors.New("invalid skill frontmatter")
		}
	}
	frontmatterName, _ := raw["name"].(string)
	if strings.TrimSpace(frontmatterName) != name {
		return Document{}, fmt.Errorf("frontmatter name must be %q", name)
	}
	description, _ := raw["description"].(string)
	description = strings.TrimSpace(description)
	if description == "" {
		return Document{}, errors.New("skill description must not be empty")
	}
	body := ""
	if bodyOffset < len(rest) {
		body = rest[bodyOffset:]
	}
	if strings.TrimSpace(body) == "" {
		return Document{}, errors.New("skill instructions must not be empty")
	}
	return Document{Name: name, Description: description, Content: content}, nil
}

func validateName(name string) error {
	if !namePattern.MatchString(name) || len(name) > 64 {
		return errors.New("skill name must be 1–64 lowercase letters, numbers, and hyphens, and cannot start or end with a hyphen")
	}
	return nil
}
