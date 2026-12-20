package skill

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const MaxDocumentBytes = 256 * 1024

var namePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

type Document struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content,omitempty"`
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
			return nil, err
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

func (s *Store) Create(name, content string) error {
	if err := validateName(name); err != nil {
		return err
	}
	document, err := parse(name, content)
	if err != nil {
		return err
	}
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
	if !strings.HasPrefix(content, "---\n") {
		return Document{}, errors.New("skill must start with YAML frontmatter")
	}
	end := strings.Index(content[4:], "\n---\n")
	if end < 0 {
		return Document{}, errors.New("skill frontmatter must end with ---")
	}
	header := strings.Split(content[4:4+end], "\n")
	values := map[string]string{}
	for _, line := range header {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return Document{}, errors.New("invalid skill frontmatter")
		}
		key, value = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(value), `"'`)
		if key != "name" && key != "description" {
			continue
		}
		if _, exists := values[key]; exists {
			return Document{}, fmt.Errorf("duplicate skill frontmatter field %q", key)
		}
		values[key] = value
	}
	if values["name"] != name {
		return Document{}, fmt.Errorf("frontmatter name must be %q", name)
	}
	if strings.TrimSpace(values["description"]) == "" {
		return Document{}, errors.New("skill description must not be empty")
	}
	if strings.TrimSpace(content[4+end+5:]) == "" {
		return Document{}, errors.New("skill instructions must not be empty")
	}
	return Document{Name: name, Description: values["description"], Content: content}, nil
}

func validateName(name string) error {
	if !namePattern.MatchString(name) || len(name) > 64 {
		return errors.New("skill name must be 1–64 lowercase letters, numbers, and hyphens, and cannot start or end with a hyphen")
	}
	return nil
}
