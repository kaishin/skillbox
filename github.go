package main

import (
	"context"
	"encoding/json"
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

// Run skills.sh against an empty home, never the live agent directories. Use
// add even for updates: the registry, not a global CLI lock, owns the selection.
func download(stage string, src source) (string, error) {
	args := []string{"add", src.Package, "--skill", src.Skill, "--global", "--yes", "--agent", "universal", "--copy"}
	bin, err := exec.LookPath("skills")
	if err != nil {
		bin, err = exec.LookPath("npx")
		if err != nil {
			return "", fmt.Errorf("GitHub installs require the skills.sh CLI (skills) or npx on PATH")
		}
		args = append([]string{"--yes", "skills@1.8.1"}, args...)
	}
	tmp := filepath.Join(stage, "tmp")
	if err := os.Mkdir(tmp, 0700); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = stage
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + stage, "TMPDIR=" + tmp,
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"DISABLE_TELEMETRY=1", "NO_COLOR=1",
	}
	cmd.WaitDelay = 5 * time.Second
	if output, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("skills.sh add %s: %w: %s", src.Spec, err, strings.TrimSpace(string(output)))
	}
	return stagedSkill(stage, src)
}

func stagedSkill(stage string, src source) (string, error) {
	agents := filepath.Join(stage, ".agents")
	root := filepath.Join(agents, "skills")
	lock := filepath.Join(agents, ".skill-lock.json")
	for _, dir := range []string{agents, root} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return "", fmt.Errorf("expected a real skills.sh directory at %s", dir)
		}
	}
	if info, err := os.Lstat(lock); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("skills.sh did not write a regular installer lock")
	}
	data, err := os.ReadFile(lock)
	if err != nil {
		return "", err
	}
	var receipt struct {
		Skills map[string]struct{ Source, SourceType, SkillPath string }
	}
	if err := json.Unmarshal(data, &receipt); err != nil {
		return "", fmt.Errorf("invalid skills.sh lock: %w", err)
	}
	entry := receipt.Skills[src.Skill]
	if len(receipt.Skills) != 1 || entry.SourceType != "github" || !strings.EqualFold(entry.Source, src.Package) {
		return "", fmt.Errorf("skills.sh lock does not match %s", src.Spec)
	}
	if src.SkillPath != "" && entry.SkillPath != src.SkillPath {
		return "", fmt.Errorf("skills.sh selected %q instead of registered path %q", entry.SkillPath, src.SkillPath)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	if len(entries) != 1 || !entries[0].IsDir() {
		return "", fmt.Errorf("expected exactly one copied skill from skills.sh for %s", src.Spec)
	}
	return filepath.Join(root, entries[0].Name()), nil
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
