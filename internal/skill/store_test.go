package skill

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validSkill = "---\nname: summarize\ndescription: Produce a concise summary\n---\n\n# Summarize\nKeep the main decisions.\n"

func TestStoreCRUDAndBotIsolation(t *testing.T) {
	first, err := NewStore(filepath.Join(t.TempDir(), "first", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewStore(filepath.Join(t.TempDir(), "second", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Create("summarize", validSkill); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Get("summarize"); !os.IsNotExist(err) {
		t.Fatalf("skill leaked across stores, error = %v", err)
	}
	documents, err := first.List()
	if err != nil || len(documents) != 1 || documents[0].Description != "Produce a concise summary" || documents[0].Content != "" {
		t.Fatalf("listed documents = %#v, error = %v", documents, err)
	}
	updated := strings.Replace(validSkill, "Produce a concise summary", "Summarize decisions and actions", 1)
	if err := first.Update("summarize", updated); err != nil {
		t.Fatal(err)
	}
	document, err := first.Get("summarize")
	if err != nil || document.Description != "Summarize decisions and actions" {
		t.Fatalf("updated document = %#v, error = %v", document, err)
	}
	if err := first.Delete("summarize"); err != nil {
		t.Fatal(err)
	}
	if documents, err := first.List(); err != nil || len(documents) != 0 {
		t.Fatalf("after delete documents = %#v, error = %v", documents, err)
	}
}

func TestStoreRejectsInvalidNamesAndDocuments(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape", "Upper", "-leading", "trailing-", "with space"} {
		if err := store.Create(name, validSkill); err == nil {
			t.Errorf("Create(%q) unexpectedly succeeded", name)
		}
	}
	for _, content := range []string{"# no frontmatter", "---\nname: other\ndescription: desc\n---\nbody", "---\nname: summarize\ndescription:  \n---\nbody", "---\nname: summarize\ndescription: desc\nnot a yaml field\n---\nbody"} {
		if err := store.Create("summarize", content); err == nil {
			t.Errorf("Create with invalid document %q unexpectedly succeeded", content)
		}
	}
	if err := store.Create("summarize", strings.Repeat("x", MaxDocumentBytes+1)); err == nil {
		t.Fatal("oversized skill unexpectedly succeeded")
	}
}

func TestStoreAcceptsOptionalNativeSkillFrontmatter(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	content := "---\nname: summarize\ndescription: Summarize decisions\nlicense: MIT\ncompatibility: Works in project workspaces\nallowed-tools:\n  - Read\n  - Grep\nmetadata:\n  owner: bot\n---\n\n# Summarize\nKeep the main decisions.\n"
	if err := store.Create("summarize", content); err != nil {
		t.Fatal(err)
	}
	document, err := store.Get("summarize")
	if err != nil || document.Content != content {
		t.Fatalf("native Skill content = %#v, error = %v", document, err)
	}
}

func TestStoreRejectsSymlinkedSkillDirectoryAndFile(t *testing.T) {
	root := t.TempDir()
	store, err := NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "SKILL.md"), []byte(validSkill), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("linked"); err == nil {
		t.Fatal("read through skill-directory symlink unexpectedly succeeded")
	}
	if err := os.Mkdir(filepath.Join(root, "summarize"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(external, "SKILL.md"), filepath.Join(root, "summarize", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("summarize"); err == nil {
		t.Fatal("read through skill-file symlink unexpectedly succeeded")
	}
}

func TestSyncWorkspaceLinksCreatesAndRemovesOnlyManagedLinks(t *testing.T) {
	workspace := t.TempDir()
	store, err := NewStore(filepath.Join(t.TempDir(), "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create("summarize", validSkill); err != nil {
		t.Fatal(err)
	}
	agentsDirectory := filepath.Join(workspace, ".agents", "skills")
	claudeDirectory := filepath.Join(workspace, ".claude", "skills")
	projectSkill := filepath.Join(agentsDirectory, "project-only")
	if err := os.MkdirAll(projectSkill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectSkill, "SKILL.md"), []byte("project skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherTarget := filepath.Join(t.TempDir(), "external")
	if err := os.Mkdir(otherTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	otherLink := filepath.Join(agentsDirectory, "external-skill")
	if err := os.Symlink(otherTarget, otherLink); err != nil {
		t.Fatal(err)
	}
	if err := store.SyncWorkspaceLinks(workspace); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{agentsDirectory, claudeDirectory} {
		link := filepath.Join(directory, "summarize")
		target, err := os.Readlink(link)
		if err != nil || target != filepath.Join(store.root, "summarize") {
			t.Fatalf("native link target = %q, error = %v", target, err)
		}
	}
	if _, err := os.Lstat(projectSkill); err != nil {
		t.Fatalf("existing project skill was changed: %v", err)
	}
	if target, err := os.Readlink(otherLink); err != nil || target != otherTarget {
		t.Fatalf("existing external link target = %q, error = %v", target, err)
	}
	if err := store.Delete("summarize"); err != nil {
		t.Fatal(err)
	}
	if err := store.SyncWorkspaceLinks(workspace); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{agentsDirectory, claudeDirectory} {
		if _, err := os.Lstat(filepath.Join(directory, "summarize")); !os.IsNotExist(err) {
			t.Errorf("stale native link remains in %s: %v", directory, err)
		}
	}
}

func TestSyncWorkspaceLinksDoesNotCreateEmptyNativeDirectories(t *testing.T) {
	workspace := t.TempDir()
	store, err := NewStore(filepath.Join(t.TempDir(), "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SyncWorkspaceLinks(workspace); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{".agents", ".claude"} {
		if _, err := os.Lstat(filepath.Join(workspace, directory)); !os.IsNotExist(err) {
			t.Errorf("empty native directory %s was created: %v", directory, err)
		}
	}
}

func TestSyncWorkspaceLinksDoesNotTraverseSymlinkedNativeDirectory(t *testing.T) {
	workspace := t.TempDir()
	store, err := NewStore(filepath.Join(t.TempDir(), "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create("summarize", validSkill); err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	if err := os.Symlink(external, filepath.Join(workspace, ".agents")); err != nil {
		t.Fatal(err)
	}
	if err := store.SyncWorkspaceLinks(workspace); err == nil {
		t.Fatal("symlinked native directory unexpectedly succeeded")
	}
	if _, err := os.Lstat(filepath.Join(external, "skills")); !os.IsNotExist(err) {
		t.Fatalf("sync wrote through the workspace symlink: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".claude", "skills", "summarize")); err != nil {
		t.Fatalf("independent Claude link was not created: %v", err)
	}
}

func TestToolSocketSupportsCreateListUpdateDelete(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	socket, stop, err := Start(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	t.Setenv(socketEnvironment, socket)
	var output strings.Builder
	if err := Execute([]string{"create", "summarize"}, strings.NewReader(validSkill), &output); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := Execute([]string{"list"}, strings.NewReader(""), &output); err != nil || !strings.Contains(output.String(), "summarize\tProduce a concise summary") {
		t.Fatalf("list output = %q, error = %v", output.String(), err)
	}
	updated := strings.Replace(validSkill, "Produce a concise summary", "Updated summary", 1)
	if err := Execute([]string{"update", "summarize"}, strings.NewReader(updated), &output); err != nil {
		t.Fatal(err)
	}
	if err := Execute([]string{"delete", "summarize"}, strings.NewReader(""), &output); err != nil {
		t.Fatal(err)
	}
	if err := Execute([]string{"show", "summarize"}, strings.NewReader(""), &output); err == nil || !strings.Contains(err.Error(), "usage: tgbot-skill") {
		t.Fatalf("removed show command error = %v", err)
	}
}
