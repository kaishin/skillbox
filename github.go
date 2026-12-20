package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kaishin/skillbox/internal/catalog"
)

var githubRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)

func parseSpec(spec string) (string, string, error) {
	repo, name, ok := strings.Cut(spec, "@")
	if !ok || !githubRepo.MatchString(repo) || filepath.Clean(repo) != repo || !safeID(name) {
		return "", "", fmt.Errorf("expected OWNER/REPO@NAME, got %q", spec)
	}
	return repo, name, nil
}

// Only public GitHub HTTPS sources are supported. Don't inherit Git environment
// overrides, credential helpers, rewrite rules, checkout filters or hook templates.
func download(stage string, src source) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	dir := filepath.Join(stage, "checkout")
	url := "https://github.com/" + src.Package + ".git"
	cmd := exec.CommandContext(ctx, "git", "clone", "--quiet", "--template=", "--depth=1", "--no-tags", "--no-recurse-submodules", "--", url, dir)
	cmd.Dir = stage
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + stage, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("fetch %s: %w: %s", src.Package, err, strings.TrimSpace(string(output)))
	}
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		return "", err
	}
	return selectSkill(dir, src)
}

// Search hidden skill roots too (for example .agents/skills). WalkDir does
// not follow repository symlinks. Never use an unchecked registry path to copy.
func selectSkill(root string, src source) (string, error) {
	var matches []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() != "SKILL.md" || !d.Type().IsRegular() {
			return nil
		}
		name, err := catalog.Name(path)
		if err != nil || name != src.Skill {
			return nil
		}
		matches = append(matches, path)
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no valid SKILL.md declaring %q in %s", src.Skill, src.Package)
	}
	if len(matches) > 1 {
		for _, path := range matches {
			rel, err := filepath.Rel(root, path)
			if err == nil && filepath.ToSlash(rel) == src.SkillPath {
				return filepath.Dir(path), nil
			}
		}
		return "", fmt.Errorf("ambiguous skill %q: %d matching files", src.Skill, len(matches))
	}
	return filepath.Dir(matches[0]), nil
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
