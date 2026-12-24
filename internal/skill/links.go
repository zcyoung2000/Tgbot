package skill

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var nativeSkillDirectories = []string{".agents/skills", ".claude/skills", ".codebuddy/skills"}

func (s *Store) SyncWorkspaceLinks(workspace string) error {
	return NewLibrary(nil, s).SyncWorkspaceLinks(workspace)
}

// SyncWorkspaceLinks publishes the merged library into each supported
// Provider-native project Skill directory. Bot Skills override Global Skills.
func (l *Library) SyncWorkspaceLinks(workspace string) error {
	documents, err := l.List()
	if err != nil {
		return err
	}
	desired := make(map[string]string, len(documents))
	for _, document := range documents {
		source := l.Global
		if document.Source == "bot" {
			source = l.Local
		}
		if source != nil {
			desired[document.Name] = filepath.Join(source.root, document.Name)
		}
	}
	var failures []error
	for _, relative := range nativeSkillDirectories {
		directory, err := ensureNativeDirectory(workspace, relative, len(desired) > 0)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if directory == "" {
			continue
		}
		if err := syncNativeDirectory(directory, desired, l.Global, l.Local); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func ensureNativeDirectory(workspace, relative string, create bool) (string, error) {
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	workspaceInfo, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("inspect workspace for native skills: %w", err)
	}
	if !workspaceInfo.IsDir() {
		return "", fmt.Errorf("workspace for native skills is not a directory")
	}
	directory := root
	for _, part := range strings.Split(filepath.Clean(filepath.FromSlash(relative)), string(filepath.Separator)) {
		if part == "" || part == "." || part == string(filepath.Separator) {
			continue
		}
		directory = filepath.Join(directory, part)
		info, err := os.Lstat(directory)
		if errors.Is(err, os.ErrNotExist) {
			if !create {
				return "", nil
			}
			if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", fmt.Errorf("create native skill directory %s: %w", directory, err)
			}
			info, err = os.Lstat(directory)
		}
		if err != nil {
			return "", fmt.Errorf("inspect native skill directory %s: %w", directory, err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("native skill path %s is not a real directory", directory)
		}
	}
	return directory, nil
}

func syncNativeDirectory(directory string, desired map[string]string, stores ...*Store) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("read native skill directory %s: %w", directory, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !namePattern.MatchString(name) {
			continue
		}
		link := filepath.Join(directory, name)
		info, err := os.Lstat(link)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, err := resolvedLinkTarget(directory, link)
		if err != nil {
			continue
		}
		if isManagedSkillTarget(name, target, stores) {
			if wanted, exists := desired[name]; !exists || wanted != target {
				if err := os.Remove(link); err != nil {
					return fmt.Errorf("remove stale native Skill link %s: %w", link, err)
				}
			}
		}
	}
	for name, target := range desired {
		link := filepath.Join(directory, name)
		info, err := os.Lstat(link)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				current, readErr := resolvedLinkTarget(directory, link)
				if readErr == nil && current == target {
					continue
				}
				if readErr == nil && isManagedSkillTarget(name, current, stores) {
					if err := os.Remove(link); err != nil {
						return fmt.Errorf("replace native Skill link %s: %w", link, err)
					}
				} else {
					continue
				}
			} else {
				continue
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect native Skill link %s: %w", link, err)
		}
		if err := os.Symlink(target, link); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("link native Skill %s: %w", name, err)
		}
	}
	return nil
}

func isManagedSkillTarget(name, target string, stores []*Store) bool {
	for _, store := range stores {
		if store != nil && target == filepath.Join(store.root, name) {
			return true
		}
	}
	return false
}

func resolvedLinkTarget(directory, link string) (string, error) {
	target, err := os.Readlink(link)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(directory, target)
	}
	return filepath.Clean(target), nil
}
