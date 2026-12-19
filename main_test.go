package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaishin/skillbox/internal/catalog"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPinAndDiscover(t *testing.T) {
	home := t.TempDir()
	call := func(args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		if err := run(home, args, &out, &diag); err != nil || diag.Len() != 0 {
			t.Fatalf("%v: %v %s", args, err, diag.String())
		}
		return out.String()
	}
	call("init")
	dir := filepath.Join(home, ".config/skillbox")
	pinFile := filepath.Join(dir, "pins.toml")
	tracked := filepath.Join(home, "checkout/pins.toml")
	put(t, tracked, "pins = []\n")
	if err := os.Remove(pinFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tracked, pinFile); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "catalog.toml"), "[skills.draw]\ncategory='art'\nkeywords=['pencil']\n")
	lib := filepath.Join(home, ".local/share/skillbox/skills")
	for _, name := range []string{"draw", "paint"} {
		put(t, filepath.Join(lib, "set", name, "SKILL.md"), "---\nname: "+name+"\ndescription: Make a picture\n---\nBody")
	}
	call("init")
	if got := call("search", "pencil"); !strings.Contains(got, "draw") || strings.Contains(got, "paint") {
		t.Fatal(got)
	}
	if err := run(home, []string{"pin", "paint", "unknown"}, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted missing pin")
	}
	call("pin", "draw")
	if _, err := os.Readlink(pinFile); err != nil {
		t.Fatal("lost config symlink", err)
	}
	if got := call("sync", "--dry-run"); !strings.Contains(got, "1 pinned") {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote target")
	}
	call("sync")
	if got := call("sync"); !strings.Contains(got, "0 link changes") {
		t.Fatal(got)
	}
	for _, root := range []string{".agents", ".claude"} {
		view := filepath.Join(home, root, "skills")
		if _, err := os.Stat(filepath.Join(view, "draw/SKILL.md")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(view, "paint")); !os.IsNotExist(err) {
			t.Fatal("unpinned skill visible")
		}
		body, err := os.ReadFile(filepath.Join(view, "skillbox/SKILL.md"))
		if err != nil || !strings.Contains(string(body), "art") {
			t.Fatal("missing category hints", err)
		}
	}
	call("unpin", "draw")
	call("sync")
	if _, err := os.Lstat(filepath.Join(home, ".agents/skills/draw")); !os.IsNotExist(err) {
		t.Fatal("stale pin")
	}
	if got := call("show", "draw"); !strings.Contains(got, "Body") {
		t.Fatal(got)
	}
	call("path", "paint")
	if got := call("--json", "stats"); !strings.Contains(got, `"shows":1`) || strings.Contains(got, "paint") || strings.Contains(got, home) {
		t.Fatal(got)
	}
}

func TestProjectContextStopsAtRepository(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "project/src")
	put(t, filepath.Join(root, "outer"), "")
	put(t, filepath.Join(root, "project/.git"), "")
	put(t, filepath.Join(root, "project/app.proj"), "")
	put(t, filepath.Join(dir, "file"), "")
	found, err := projectSkills(dir, []catalog.Skill{{Name: "a", Meta: catalog.Meta{PinWhen: []string{"*.proj"}}}, {Name: "b", Meta: catalog.Meta{PinWhen: []string{"outer"}}}})
	if err != nil || len(found) != 1 || found[0].Name != "a" {
		t.Fatal(found, err)
	}
}
