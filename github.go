package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kaishin/skillbox/internal/catalog"
)

const maxSkillBytes = 64 << 20

var (
	githubRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)
	githubRef  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@+/-]*$`)

	// Downloads go straight to GitHub, including after a redirect. Tests replace
	// the transport.
	github = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.Host != "github.com" && req.URL.Host != "codeload.github.com" {
			return fmt.Errorf("refusing redirect to %s", req.URL.Host)
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}}
)

// location is a skill directory in a public GitHub repository. Ref HEAD means
// the default branch. An empty Dir means the repository root.
type location struct{ Repo, Ref, Dir string }

// parseURL accepts the folder and SKILL.md addresses shown by the GitHub site.
// The site does not mark where a ref ends, so a slash in one must be %2F.
func parseURL(raw string) (location, error) {
	var loc location
	bad := fmt.Errorf("expected a public GitHub folder or SKILL.md URL such as https://github.com/OWNER/REPO/tree/REF/path/to/skill, got %q", raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return loc, bad
	}
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	for i, part := range parts {
		if parts[i], err = url.PathUnescape(part); err != nil || !safeSegment(parts[i], i == 3) {
			return loc, bad
		}
	}
	if len(parts) < 2 || len(parts) == 3 {
		return loc, bad
	}
	loc = location{Repo: parts[0] + "/" + parts[1], Ref: "HEAD"}
	if len(parts) > 3 {
		loc.Ref = parts[3]
		dir := parts[4:]
		if parts[2] == "blob" && len(dir) > 0 && dir[len(dir)-1] == "SKILL.md" {
			dir = dir[:len(dir)-1]
		} else if parts[2] != "tree" {
			return loc, bad
		}
		loc.Dir = strings.Join(dir, "/")
	}
	if !githubRepo.MatchString(loc.Repo) || !githubRef.MatchString(loc.Ref) || path.Clean(loc.Ref) != loc.Ref {
		return loc, bad
	}
	return loc, nil
}

func safeSegment(s string, slash bool) bool {
	return s != "" && s != "." && s != ".." && (slash || !strings.Contains(s, "/")) &&
		!strings.ContainsFunc(s, func(r rune) bool { return r == '\\' || r < ' ' || r == 0x7f })
}

func (l location) String() string {
	s := "https://github.com/" + l.Repo
	if l.Ref == "HEAD" && l.Dir == "" {
		return s
	}
	s += "/tree/" + url.PathEscape(l.Ref)
	if l.Dir != "" {
		s += (&url.URL{Path: "/" + l.Dir}).EscapedPath()
	}
	return s
}

// parseSpec reads OWNER/REPO@NAME, which older registries used. New installs
// record a URL instead.
func parseSpec(spec string) (string, string, error) {
	repo, name, ok := strings.Cut(spec, "@")
	if !ok || !githubRepo.MatchString(repo) || path.Clean(repo) != repo || !safeID(name) {
		return "", "", fmt.Errorf("expected a GitHub URL or OWNER/REPO@NAME, got %q", spec)
	}
	return repo, name, nil
}

// location finds the folder to download. Older entries name no folder in their
// spec, but usually recorded one in skillPath; never guess if it is absent.
func (s source) location() (location, error) {
	if strings.HasPrefix(s.Spec, "https://") {
		return parseURL(s.Spec)
	}
	if s.SkillPath == "" {
		return location{}, fmt.Errorf("%s has no recorded folder; remove it, then install it from its GitHub URL", s.Spec)
	}
	return parseURL("https://github.com/" + s.Package + "/blob/HEAD" + (&url.URL{Path: "/" + s.SkillPath}).EscapedPath())
}

// download extracts one folder from GitHub's archive of the repository. It runs
// no other program and sends no credentials.
func download(stage string, loc location) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	address := (&url.URL{Scheme: "https", Host: "github.com", Path: "/" + loc.Repo + "/archive/" + loc.Ref + ".tar.gz"}).String()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "skillbox")
	res, err := github.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("%s: no public repository or ref found; write a slash in a branch name as %%2F", loc)
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: GitHub returned %s", loc, res.Status)
	}
	next := filepath.Join(stage, "skill")
	if err := extract(res.Body, loc.Dir, next); err != nil {
		return "", fmt.Errorf("%s: %w", loc, err)
	}
	return next, nil
}

func extract(archive io.Reader, dir, dest string) error {
	if err := os.Mkdir(dest, 0700); err != nil {
		return err
	}
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	remaining := int64(maxSkillBytes)
	found := false
	files := tar.NewReader(gz)
	for {
		h, err := files.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		// GitHub puts everything in one REPO-REF directory.
		_, name, _ := strings.Cut(strings.TrimSuffix(h.Name, "/"), "/")
		if dir != "" {
			if name == dir && h.Typeflag != tar.TypeDir {
				return fmt.Errorf("%s is not a folder", dir)
			}
			var inside bool
			if name, inside = strings.CutPrefix(name, dir+"/"); !inside {
				continue
			}
		}
		if name == "" {
			continue
		}
		found = true
		for _, part := range strings.Split(name, "/") {
			if !safeSegment(part, false) {
				return fmt.Errorf("refusing unsafe path %q", h.Name)
			}
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			if remaining -= h.Size; remaining < 0 {
				return fmt.Errorf("skill is larger than %d MiB", maxSkillBytes>>20)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			mode := os.FileMode(0644)
			if h.Mode&0100 != 0 {
				mode = 0755
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, files)
			if err := errors.Join(err, f.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("refusing link or special file %s", name)
		}
	}
	// Read to the end so that gzip verifies its checksum.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("folder %q not found", dir)
	}
	return nil
}

// A remote skill must be a self-contained directory. Apply the same rule to
// replacements so a registry entry can never take over RCM-linked source files.
func checkTree(root, expected string) error {
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" || !d.IsDir() && !d.Type().IsRegular() {
			return fmt.Errorf("refusing link, checkout or special file %s", path)
		}
		return nil
	}); err != nil {
		return err
	}
	name, err := catalog.Name(filepath.Join(root, "SKILL.md"))
	if err != nil {
		return err
	}
	if name != expected {
		return fmt.Errorf("expected %q, found %q in %s", expected, name, root)
	}
	return nil
}
