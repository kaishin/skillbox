package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sample = "---\nname: sketch\ndescription: Draw a diagram\n---\n"

func cli(t *testing.T, home string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(home, args, &out, io.Discard); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}
func rejected(t *testing.T, home string, args ...string) {
	t.Helper()
	if err := run(home, args, io.Discard, io.Discard); err == nil {
		t.Fatalf("unexpected success: %v", args)
	}
}
func text(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAdoptRestoreRemove(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // Local providers must work without Node, Git or skills.sh.
	home := t.TempDir()
	dir := filepath.Join(home, "some app/Resources/example")
	put(t, filepath.Join(dir, "SKILL.md"), sample)
	cli(t, home, "init")
	registry := filepath.Join(home, ".config/skillbox/registry.json")
	tracked := filepath.Join(home, "checkout/registry.json")
	put(t, tracked, `{"version":1,"skills":{"other":{"sourceType":"local","target":"~/missing","extra":42}}}`)
	if err := os.Symlink(tracked, registry); err != nil {
		t.Fatal(err)
	}
	cli(t, home, "adopt", filepath.Join(dir, "SKILL.md"))
	if _, err := os.Readlink(registry); err != nil {
		t.Fatal("registry symlink replaced")
	}
	data := text(t, tracked)
	if !strings.Contains(data, "~/some app/") || strings.Contains(data, home) || !strings.Contains(data, `"extra": 42`) {
		t.Fatal(data)
	}
	library := filepath.Join(home, ".local/share/skillbox/skills")
	link := filepath.Join(library, "sketch")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if got := cli(t, home, "restore"); !strings.Contains(got, "provider unavailable") {
		t.Fatal(got)
	}
	if got := cli(t, home, "restore", "sketch"); got != "" {
		t.Fatal("restore must be idempotent", got)
	}
	if !strings.Contains(cli(t, home, "search", "diagram"), "sketch") {
		t.Fatal("not searchable")
	}
	cli(t, home, "sync")
	if _, err := os.Lstat(filepath.Join(home, ".agents/skills/sketch")); !os.IsNotExist(err) {
		t.Fatal("adopt implicitly pinned")
	}
	cli(t, home, "pin", "sketch")
	cli(t, home, "sync")
	rejected(t, home, "remove", "sketch")
	cli(t, home, "unpin", "sketch")
	rejected(t, home, "remove", "sketch")
	cli(t, home, "sync")
	cli(t, home, "remove", "sketch")
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatal("library link still present")
	}
	if text(t, filepath.Join(dir, "SKILL.md")) != sample || strings.Contains(text(t, tracked), "sketch") {
		t.Fatal("provider or registry wrong")
	}
}

// Simulate the external installer at the process boundary. It writes its own
// global lock and skill tree, including any unexpected files in the fixture.
func fixtureSkills(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	shim := filepath.Join(dir, "skills")
	put(t, shim, `#!/bin/sh
set -eu
[ "$1" = add ] && [ "$2" = team/tools ] && [ "$3" = --skill ] && [ "$4" = sketch ] || exit 47
[ "$HOME" -ef . ] && [ -z "${CLAUDE_CONFIG_DIR:-}" ] && [ -z "${XDG_CONFIG_HOME:-}" ] || exit 48
[ ! -e "$HOME/.agents" ] || exit 49
/bin/cp -R "${0%/*}/fixture" "$HOME/.agents"
`)
	if err := os.Chmod(shim, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "live"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	root := filepath.Join(dir, "fixture")
	put(t, filepath.Join(root, ".skill-lock.json"), `{"skills":{"sketch":{"source":"team/tools","sourceType":"github","skillPath":"custom/SKILL.md"}}}`)
	put(t, filepath.Join(root, "skills/sketch/tools/help.txt"), "resource")
	put(t, filepath.Join(root, "skills/sketch/SKILL.md"), sample+"v1")
	return root
}

func TestGitHubLifecycle(t *testing.T) {
	home := t.TempDir()
	fixture := fixtureSkills(t)
	remote := filepath.Join(fixture, "skills/sketch")
	cli(t, home, "init")
	cli(t, home, "install", "team/tools@sketch")
	file := filepath.Join(home, ".local/share/skillbox/skills/sketch/SKILL.md")
	if text(t, file) != sample+"v1" || text(t, filepath.Join(filepath.Dir(file), "tools/help.txt")) != "resource" {
		t.Fatal("incomplete install")
	}
	if _, err := os.Lstat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatal("skills.sh wrote into the agent home")
	}
	rejected(t, home, "install", "team/tools@sketch")
	put(t, filepath.Join(remote, "SKILL.md"), sample+"v2")
	cli(t, home, "restore")
	if text(t, file) != sample+"v1" {
		t.Fatal("restore overwrote installed skill")
	}
	cli(t, home, "update")
	if text(t, file) != sample+"v2" {
		t.Fatal("update did not replace skill")
	}
	if err := os.Rename(filepath.Dir(file), filepath.Join(home, "old")); err != nil {
		t.Fatal(err)
	}
	if got := cli(t, home, "update"); !strings.Contains(got, "not installed") {
		t.Fatal(got)
	}
	cli(t, home, "restore", "sketch")
	if text(t, file) != sample+"v2" {
		t.Fatal("restore did not recreate missing skill")
	}
	if err := os.Symlink("outside", filepath.Join(remote, "link")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(remote, "SKILL.md"), sample+"v3")
	rejected(t, home, "update", "sketch")
	if text(t, file) != sample+"v2" {
		t.Fatal("failed update changed installation")
	}
	cli(t, home, "remove", "sketch")
	if strings.Contains(cli(t, home, "list"), "sketch") {
		t.Fatal("backup leaked into discovery")
	}
}

func TestSkillsOutputMustMatchRequest(t *testing.T) {
	for name, path := range map[string]string{
		"different source": ".skill-lock.json",
		"extra skill":      "skills/other/SKILL.md",
		"different name":   "skills/sketch/SKILL.md",
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			fixture := fixtureSkills(t)
			body := strings.Replace(sample, "sketch", "other", 1)
			if path == ".skill-lock.json" {
				body = `{"skills":{"sketch":{"source":"different/tools","sourceType":"github"}}}`
			}
			put(t, filepath.Join(fixture, path), body)
			rejected(t, home, "install", "team/tools@sketch")
			if _, err := os.Lstat(filepath.Join(home, ".config/skillbox/registry.json")); !os.IsNotExist(err) {
				t.Fatal("registered unexpected output")
			}
			if entries, err := os.ReadDir(filepath.Join(home, ".local/share/skillbox/skills")); err != nil || len(entries) != 0 {
				t.Fatal("left staged content in library", entries, err)
			}
		})
	}
}

func TestRegistryWriteFailureRestoresLibrary(t *testing.T) {
	home := t.TempDir()
	b, err := openBox(home)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(b.Library, "sketch")
	put(t, filepath.Join(root, "SKILL.md"), sample)
	// Use a directory where the new registry file should go, even when running as root.
	reg := registry{Version: 1, Skills: map[string]json.RawMessage{"sketch": json.RawMessage(`{"sourceType":"github","spec":"team/tools@sketch"}`)}}
	m := manager{box: b, home: home, file: home, registry: reg, out: io.Discard}
	src, err := reg.entry("sketch")
	if err != nil {
		t.Fatal(err)
	}
	if m.apply("remove", "sketch", src, false) == nil {
		t.Fatal("accepted directory as registry")
	}
	if text(t, filepath.Join(root, "SKILL.md")) != sample || m.registry.Skills["sketch"] == nil {
		t.Fatal("failed removal lost state")
	}
}

func TestInstallerGuards(t *testing.T) {
	home := t.TempDir()
	for _, spec := range []string{"--help", "owner/../@x", "owner/repo@../x", "team/tools@skillbox", "-c/a@x", "team/tools@synced", "a/b@x@y"} {
		rejected(t, home, "install", "--dry-run", spec)
	}
	cli(t, home, "install", "--dry-run", "team/tools@sketch")
	if e, err := os.ReadDir(home); err != nil || len(e) > 0 {
		t.Fatal("dry run wrote state", e, err)
	}
	cli(t, home, "init")
	root := filepath.Join(home, ".local/share/skillbox/skills/sketch")
	put(t, filepath.Join(root, "SKILL.md"), sample)
	rejected(t, home, "install", "team/tools@sketch")
	rejected(t, home, "remove", "sketch")
	rejected(t, home, "adopt", root)
	reg := filepath.Join(home, ".config/skillbox/registry.json")
	put(t, reg, `{"version":1,"skills":{"sketch":{"sourceType":"github","spec":"team/tools@sketch"}}}`)
	if err := os.Symlink(reg, filepath.Join(root, "support")); err != nil {
		t.Fatal(err)
	}
	rejected(t, home, "update", "sketch")
	rejected(t, home, "remove", "sketch")
	if text(t, filepath.Join(root, "SKILL.md")) != sample {
		t.Fatal("native skill changed")
	}
	put(t, reg, `{"version":1,"skills":{"../x":{"sourceType":"local","target":"~/unsafe"}}}`)
	rejected(t, home, "restore")
	if !strings.Contains(cli(t, home, "list"), "sketch") {
		t.Fatal("broken registry interfered with discovery")
	}
}
