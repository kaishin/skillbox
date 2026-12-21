package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pruneFixture(t *testing.T) (home, library string) {
	t.Helper()
	home = t.TempDir()
	cli(t, home, "init")
	library = filepath.Join(home, ".local/share/skillbox/skills")
	put(t, filepath.Join(home, ".config/skillbox/registry.json"), `{"version":1,"skills":{"tracked":{"sourceType":"github","spec":"team/tools@tracked"}}}`)
	for _, name := range []string{"tracked", "sketch", "other"} {
		put(t, filepath.Join(library, name, "SKILL.md"), strings.Replace(sample, "sketch", name, 1))
	}
	return home, library
}

func TestPrunePreviewAndConfirmation(t *testing.T) {
	home, library := pruneFixture(t)
	put(t, filepath.Join(library, "sketch/tools/resource"), "keep until confirmed")
	preview := cli(t, home, "prune", "--dry-run")
	if !strings.Contains(preview, "sketch") || !strings.Contains(preview, "other") || strings.Contains(preview, "tracked") || strings.Contains(preview, "[y/N]") {
		t.Fatal(preview)
	}
	for _, input := range []string{"", "\n", "no\n", "yes please\n", "y"} {
		if err := prune(home, nil, false, strings.NewReader(input), io.Discard); err != nil {
			t.Fatal(err)
		}
		if text(t, filepath.Join(library, "sketch/tools/resource")) != "keep until confirmed" {
			t.Fatal("deleted without explicit consent")
		}
	}
	var out bytes.Buffer
	if err := prune(home, []string{"sketch"}, false, strings.NewReader("yes\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "[y/N]") || strings.Contains(out.String(), "other") {
		t.Fatal(out.String())
	}
	if _, err := os.Stat(filepath.Join(library, "sketch")); !os.IsNotExist(err) {
		t.Fatal("confirmed directory still present")
	}
	for _, name := range []string{"other", "tracked"} {
		text(t, filepath.Join(library, name, "SKILL.md"))
	}
}

func TestPruneProtectsManagedAndLinkedSkills(t *testing.T) {
	home, library := pruneFixture(t)
	cli(t, home, "pin", "sketch")
	cli(t, home, "sync")
	cli(t, home, "unpin", "sketch") // Still exposed until sync.
	cli(t, home, "pin", "other")
	provider := filepath.Join(home, "provider")
	put(t, filepath.Join(provider, "SKILL.md"), strings.Replace(sample, "sketch", "provider", 1))
	if err := os.Symlink(provider, filepath.Join(library, "provider")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(library, "native"), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(home, "native.md"), strings.Replace(sample, "sketch", "native", 1))
	if err := os.Symlink(filepath.Join(home, "native.md"), filepath.Join(library, "native/SKILL.md")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(library, "collection/child/SKILL.md"), sample)
	put(t, filepath.Join(library, ".previous-123/sketch/SKILL.md"), sample)
	if got := cli(t, home, "prune", "--dry-run"); !strings.Contains(got, "No unregistered") {
		t.Fatal(got)
	}
	cli(t, home, "sync")
	if err := prune(home, nil, false, strings.NewReader("Y\n"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(library, "sketch")); !os.IsNotExist(err) {
		t.Fatal("confirmed unpinned directory still present")
	}
	for _, dir := range []string{"native", "provider", "tracked", "other", "collection/child", ".previous-123/sketch"} {
		text(t, filepath.Join(library, dir, "SKILL.md"))
	}
}

type confirmation func([]byte) (int, error)

func (f confirmation) Read(p []byte) (int, error) { return f(p) }

func TestPruneRechecksBeforeDeletingAnyFiles(t *testing.T) {
	home, library := pruneFixture(t)
	var out bytes.Buffer
	answer := confirmation(func(p []byte) (int, error) {
		if !strings.Contains(out.String(), "sketch") || !strings.Contains(out.String(), "other") || !strings.Contains(out.String(), "[y/N]") {
			t.Fatal("requested confirmation before listing the candidates")
		}
		cli(t, home, "pin", "sketch")
		return copy(p, "y\n"), nil
	})
	if err := prune(home, nil, false, answer, &out); err == nil {
		t.Fatal("accepted a stale plan")
	}
	for _, name := range []string{"sketch", "other"} {
		text(t, filepath.Join(library, name, "SKILL.md"))
	}
}
