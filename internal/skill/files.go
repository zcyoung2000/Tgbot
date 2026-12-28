package skill

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	maxCompanionFiles = 100
	maxCompanionDepth = 4
)

type CompanionFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Binary bool   `json:"binary,omitempty"`
}

func resolveCompanionPath(skillDir, relPath string) (string, string, error) {
	if strings.ContainsRune(relPath, 0) {
		return "", "", errors.New("file path must not contain NUL bytes")
	}
	cleaned := strings.TrimSpace(relPath)
	if cleaned == "" {
		return "", "", errors.New("file path is required")
	}
	if strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, `\`) || filepath.IsAbs(cleaned) {
		return "", "", errors.New("file path must be relative")
	}
	slash := strings.ReplaceAll(cleaned, `\`, "/")
	if strings.HasPrefix(slash, "./") {
		slash = strings.TrimPrefix(slash, "./")
	}
	parts := strings.Split(slash, "/")
	if len(parts) == 0 || len(parts) > maxCompanionDepth {
		return "", "", fmt.Errorf("file path depth must be between 1 and %d", maxCompanionDepth)
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", "", errors.New("file path contains invalid segment")
		}
		if strings.HasPrefix(p, ".") {
			return "", "", errors.New("hidden files and directories are not allowed")
		}
	}
	normRel := strings.Join(parts, "/")
	if strings.EqualFold(normRel, "SKILL.md") {
		return "", "", errors.New("use the SKILL.md editor to modify SKILL.md")
	}
	absSkillDir, err := filepath.Abs(skillDir)
	if err != nil {
		return "", "", err
	}
	cur := absSkillDir
	for i, p := range parts {
		cur = filepath.Join(cur, p)
		info, statErr := os.Lstat(cur)
		if errors.Is(statErr, os.ErrNotExist) {
			break
		}
		if statErr != nil {
			return "", "", statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", errors.New("symlinks are not allowed in skill companion files")
		}
		if i < len(parts)-1 && !info.IsDir() {
			return "", "", errors.New("parent path is not a directory")
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return "", "", errors.New("path must be a regular file")
		}
	}
	full := filepath.Join(absSkillDir, filepath.FromSlash(normRel))
	return full, normRel, nil
}

func isBinarySample(data []byte) bool {
	if len(data) > 4096 {
		data = data[:4096]
	}
	return !utf8.Valid(data)
}

func (s *Store) ListFiles(name string) ([]CompanionFile, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if _, err := s.read(name); err != nil {
		return nil, err
	}
	skillDir := filepath.Join(s.root, name)
	files := []CompanionFile{}
	err := filepath.WalkDir(skillDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == skillDir {
			return nil
		}
		rel, err := filepath.Rel(skillDir, path)
		if err != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if strings.Count(slashRel, "/") >= maxCompanionDepth-1 {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(slashRel, "SKILL.md") {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		binary := false
		if f, oErr := os.Open(path); oErr == nil {
			buf := make([]byte, 4096)
			n, _ := f.Read(buf)
			_ = f.Close()
			binary = isBinarySample(buf[:n])
		}
		files = append(files, CompanionFile{
			Path:   slashRel,
			Size:   info.Size(),
			Binary: binary,
		})
		if len(files) >= maxCompanionFiles {
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func (s *Store) ReadFile(name, relPath string) ([]byte, bool, error) {
	if err := validateName(name); err != nil {
		return nil, false, err
	}
	if _, err := s.read(name); err != nil {
		return nil, false, err
	}
	full, _, err := resolveCompanionPath(filepath.Join(s.root, name), relPath)
	if err != nil {
		return nil, false, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxDocumentBytes {
		return nil, false, fmt.Errorf("file exceeds limit or is not regular")
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, false, err
	}
	return data, !utf8.Valid(data), nil
}

func (s *Store) WriteFile(name, relPath string, content []byte) error {
	if err := validateName(name); err != nil {
		return err
	}
	if len(content) > MaxDocumentBytes {
		return fmt.Errorf("file exceeds %d bytes", MaxDocumentBytes)
	}
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := s.read(name); err != nil {
		return err
	}
	full, _, err := resolveCompanionPath(filepath.Join(s.root, name), relPath)
	if err != nil {
		return err
	}
	parent := filepath.Dir(full)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".skill-file-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, full)
}

func (s *Store) DeleteFile(name, relPath string) error {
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
	skillDir := filepath.Join(s.root, name)
	full, _, err := resolveCompanionPath(skillDir, relPath)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil {
		return err
	}
	// Clean empty parent subdirectories up to skillDir.
	absSkillDir, _ := filepath.Abs(skillDir)
	for cur := filepath.Dir(full); cur != absSkillDir && strings.HasPrefix(cur, absSkillDir+string(filepath.Separator)); cur = filepath.Dir(cur) {
		entries, rErr := os.ReadDir(cur)
		if rErr != nil || len(entries) > 0 {
			break
		}
		_ = os.Remove(cur)
	}
	return nil
}

// CopyTo copies SKILL.md and all valid companion files from s to dst.
func (s *Store) CopyTo(dst *Store, name string, overwrite bool) error {
	if dst == nil {
		return errors.New("destination skill store is nil")
	}
	if err := validateName(name); err != nil {
		return err
	}
	doc, err := s.Get(name)
	if err != nil {
		return err
	}
	files, err := s.ListFiles(name)
	if err != nil {
		return err
	}
	type loadedFile struct {
		path string
		data []byte
	}
	loaded := make([]loadedFile, 0, len(files))
	for _, f := range files {
		data, _, rErr := s.ReadFile(name, f.Path)
		if rErr != nil {
			continue
		}
		loaded = append(loaded, loadedFile{path: f.Path, data: data})
	}
	if _, dstErr := dst.Get(name); dstErr == nil {
		if !overwrite {
			return fmt.Errorf("skill %q already exists in destination", name)
		}
		if err := dst.Update(name, doc.Content); err != nil {
			return err
		}
	} else if errors.Is(dstErr, os.ErrNotExist) {
		if err := dst.Create(name, doc.Content); err != nil {
			return err
		}
	} else {
		return dstErr
	}
	for _, lf := range loaded {
		if err := dst.WriteFile(name, lf.path, lf.data); err != nil {
			return err
		}
	}
	return nil
}

func (l *Library) ListFiles(name string) ([]CompanionFile, error) {
	if l.Local != nil {
		files, err := l.Local.ListFiles(name)
		if err == nil {
			return files, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if l.Global != nil {
		return l.Global.ListFiles(name)
	}
	return nil, os.ErrNotExist
}

func (l *Library) ReadFile(name, relPath string) ([]byte, bool, error) {
	if l.Local != nil {
		if _, err := l.Local.Get(name); err == nil {
			return l.Local.ReadFile(name, relPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, false, err
		}
	}
	if l.Global != nil {
		return l.Global.ReadFile(name, relPath)
	}
	return nil, false, os.ErrNotExist
}
