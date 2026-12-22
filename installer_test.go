package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
	t.Setenv("PATH", t.TempDir()) // Local providers must work without other programs.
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

const sketchURL = "https://github.com/team/tools/tree/main/custom/sketch"

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// remoteRepo serves GitHub archives from memory.
type remoteRepo struct {
	files map[string]string
	links map[string]string
	urls  []string
}

func fixtureRepo(t *testing.T) *remoteRepo {
	t.Helper()
	t.Setenv("PATH", t.TempDir()) // GitHub installs must not run other programs.
	repo := &remoteRepo{links: map[string]string{"elsewhere": "README.md"}, files: map[string]string{
		"README.md":                    "not part of the skill",
		"custom/sketch-other/SKILL.md": "sibling with the same prefix",
		"custom/sketch/SKILL.md":       sample + "v1",
		"custom/sketch/tools/run.sh":   "resource",
	}}
	old := github.Transport
	t.Cleanup(func() { github.Transport = old })
	github.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		repo.urls = append(repo.urls, r.URL.String())
		if r.Header.Get("Authorization") != "" {
			t.Error("sent credentials")
		}
		res := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(repo.archive(t))), Request: r}
		if !strings.HasPrefix(r.URL.String(), "https://github.com/team/tools/archive/") {
			res.StatusCode, res.Status = 404, "404 Not Found"
		}
		return res, nil
	})
	return repo
}

func (r *remoteRepo) archive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	add := func(h *tar.Header, body string) {
		h.Size = int64(len(body))
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	add(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": "sha"}}, "")
	add(&tar.Header{Typeflag: tar.TypeDir, Name: "tools-main/", Mode: 0755}, "")
	for name, body := range r.files {
		mode := int64(0644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0755
		}
		add(&tar.Header{Typeflag: tar.TypeReg, Name: "tools-main/" + name, Mode: mode}, body)
	}
	for name, target := range r.links {
		add(&tar.Header{Typeflag: tar.TypeSymlink, Name: "tools-main/" + name, Linkname: target}, "")
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGitHubLifecycle(t *testing.T) {
	home := t.TempDir()
	remote := fixtureRepo(t)
	cli(t, home, "init")
	cli(t, home, "install", "https://github.com/team/tools/blob/main/custom/sketch/SKILL.md")
	file := filepath.Join(home, ".local/share/skillbox/skills/sketch/SKILL.md")
	script := filepath.Join(filepath.Dir(file), "tools/run.sh")
	if text(t, file) != sample+"v1" || text(t, script) != "resource" {
		t.Fatal("incomplete install")
	}
	if info, err := os.Stat(script); err != nil || info.Mode()&0100 == 0 {
		t.Fatal("lost executable bit", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(file)); err != nil || len(entries) != 2 {
		t.Fatal("copied files from outside the folder", entries, err)
	}
	if data := text(t, filepath.Join(home, ".config/skillbox/registry.json")); !strings.Contains(data, `"spec": "`+sketchURL+`"`) {
		t.Fatal(data)
	}
	rejected(t, home, "install", sketchURL)
	remote.files["custom/sketch/SKILL.md"] = sample + "v2"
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
	for _, url := range remote.urls {
		if url != "https://github.com/team/tools/archive/main.tar.gz" {
			t.Fatal("unexpected request", url)
		}
	}
	remote.links["custom/sketch/link"] = "outside"
	remote.files["custom/sketch/SKILL.md"] = sample + "v3"
	rejected(t, home, "update", "sketch")
	if text(t, file) != sample+"v2" {
		t.Fatal("failed update changed installation")
	}
	cli(t, home, "remove", "sketch")
	if strings.Contains(cli(t, home, "list"), "sketch") {
		t.Fatal("backup leaked into discovery")
	}
}

func TestOlderRegistryEntries(t *testing.T) {
	home := t.TempDir()
	remote := fixtureRepo(t)
	reg := filepath.Join(home, ".config/skillbox/registry.json")
	put(t, reg, `{"version":1,"skills":{"sketch":{"sourceType":"github","spec":"team/tools@sketch","skillPath":"custom/sketch/SKILL.md"}}}`)
	cli(t, home, "restore")
	if text(t, filepath.Join(home, ".local/share/skillbox/skills/sketch/SKILL.md")) != sample+"v1" {
		t.Fatal("not restored")
	}
	if len(remote.urls) != 1 || remote.urls[0] != "https://github.com/team/tools/archive/HEAD.tar.gz" {
		t.Fatal(remote.urls)
	}
	for _, field := range []string{"", `,"skillPath":"../SKILL.md"`, `,"skillPath":"custom/sketch"`} {
		put(t, reg, `{"version":1,"skills":{"sketch":{"sourceType":"github","spec":"team/tools@sketch"`+field+`}}}`)
		rejected(t, home, "update", "sketch")
		rejected(t, home, "update", "--dry-run", "sketch")
		cli(t, home, "status")
	}
	if len(remote.urls) != 1 {
		t.Fatal("fetched without a valid folder", remote.urls)
	}
	cli(t, home, "remove", "sketch")
}

func TestUnsafeDownloadsLeaveNoTrace(t *testing.T) {
	for name, change := range map[string]func(*remoteRepo){
		"missing folder":  func(r *remoteRepo) { r.files = map[string]string{"README.md": ""} },
		"missing skill":   func(r *remoteRepo) { delete(r.files, "custom/sketch/SKILL.md") },
		"unsafe name":     func(r *remoteRepo) { r.files["custom/sketch/SKILL.md"] = strings.Replace(sample, "sketch", "../x", 1) },
		"path traversal":  func(r *remoteRepo) { r.files["custom/sketch/../../../escape"] = "" },
		"symlink":         func(r *remoteRepo) { r.links["custom/sketch/link"] = "/etc" },
		"symlinked skill": func(r *remoteRepo) { r.files = nil; r.links["custom/sketch"] = "other" },
		"nested checkout": func(r *remoteRepo) { r.files["custom/sketch/.git/config"] = "" },
		"too large":       func(r *remoteRepo) { r.files["custom/sketch/big"] = strings.Repeat("x", maxSkillBytes) },
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			change(fixtureRepo(t))
			rejected(t, home, "install", sketchURL)
			if _, err := os.Lstat(filepath.Join(home, ".config/skillbox/registry.json")); !os.IsNotExist(err) {
				t.Fatal("registered rejected download")
			}
			if entries, err := os.ReadDir(filepath.Join(home, ".local/share/skillbox/skills")); err != nil || len(entries) != 0 {
				t.Fatal("left staged content in library", entries, err)
			}
		})
	}
}

func TestParseURL(t *testing.T) {
	for raw, want := range map[string]location{
		"https://github.com/a/b":                                 {"a/b", "HEAD", ""},
		"https://github.com/a/b/":                                {"a/b", "HEAD", ""},
		"https://github.com/a/b/tree/main":                       {"a/b", "main", ""},
		"https://github.com/a/b/blob/main/SKILL.md?plain=1#L3":   {"a/b", "main", ""},
		"https://github.com/a/b/tree/feat%2Fx/my%20skills/.x/y/": {"a/b", "feat/x", "my skills/.x/y"},
		"https://github.com/a/b/tree/pkg@1.2.0/s":                {"a/b", "pkg@1.2.0", "s"},
	} {
		got, err := parseURL(raw)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v", raw, got, err)
		}
		if again, err := parseURL(got.String()); err != nil || again != got {
			t.Errorf("%s does not round-trip: %+v, %v", got, again, err)
		}
	}
	for _, raw := range []string{
		"http://github.com/a/b", "https://skills.sh/a/b/c", "https://github.com.evil.test/a/b", "https://user@github.com/a/b",
		"https://github.com/a", "https://github.com/a/..", "https://github.com/a/b/tree", "https://github.com/a/b/issues/1",
		"https://github.com/a/b/blob/main/README.md", "https://github.com/a/b/tree/main/../x", "https://github.com/a/b/tree/main/%2e%2e/x",
		"https://github.com/a/b/tree/main/x%2Fy", "https://github.com/a/b/tree/..%2Fx/y", "https://github.com/a/b/tree/main//x",
	} {
		if got, err := parseURL(raw); err == nil {
			t.Errorf("accepted %s as %+v", raw, got)
		}
	}
}

func TestRedirectsStayOnGitHub(t *testing.T) {
	fixtureRepo(t)
	asked := 0
	github.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		asked++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://example.test/x"}}, Body: http.NoBody, Request: r}, nil
	})
	rejected(t, t.TempDir(), "install", sketchURL)
	if asked != 1 {
		t.Fatal("followed redirect to another host")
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
	fixtureRepo(t)
	for _, spec := range []string{"--help", "team/tools", "team/tools@sketch", "https://skills.sh/team/tools/sketch"} {
		rejected(t, home, "install", "--dry-run", spec)
	}
	cli(t, home, "install", "--dry-run", sketchURL)
	if e, err := os.ReadDir(home); err != nil || len(e) > 0 {
		t.Fatal("dry run wrote state", e, err)
	}
	cli(t, home, "init")
	root := filepath.Join(home, ".local/share/skillbox/skills/sketch")
	put(t, filepath.Join(root, "SKILL.md"), sample)
	rejected(t, home, "install", sketchURL)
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
