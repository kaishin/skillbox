package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type pruneItem struct {
	path string
	info os.FileInfo
}

// Unlike remove, prune has no ownership record. Only offer standalone copies
// whose directory and declared name agree. Never follow a provider or RCM link.
func prunePlan(home string, names []string) ([]pruneItem, error) {
	b, err := openBox(home)
	if err != nil {
		return nil, err
	}
	if err := b.checkTargets(); err != nil {
		return nil, err
	}
	file := filepath.Join(b.dir, "registry.json")
	if _, err := os.Stat(file); err != nil {
		return nil, fmt.Errorf("prune requires a readable registry: %w", err)
	}
	r, err := readRegistry(file)
	if err != nil {
		return nil, err
	}
	protected := make(map[string]bool)
	for name := range r.Skills {
		if _, err := r.entry(name); err != nil {
			return nil, err
		}
		protected[strings.ToLower(name)] = true
	}
	for _, name := range b.Names {
		protected[strings.ToLower(name)] = true
	}
	root, err := filepath.EvalSymlinks(b.Library)
	if err != nil {
		return nil, err
	}
	// A library checked into Git can contain native skills with no symlinks.
	for dir := root; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return nil, fmt.Errorf("refusing to prune inside Git checkout %s", dir)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var plan []pruneItem
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !safeID(name) || protected[strings.ToLower(name)] || len(names) > 0 && !slices.Contains(names, name) {
			continue
		}
		path := filepath.Join(root, name)
		manifest, err := os.Lstat(filepath.Join(path, "SKILL.md"))
		if err != nil || !manifest.Mode().IsRegular() {
			continue
		}
		if err := checkTree(path, name); err != nil {
			continue
		}
		// An unpin does not remove the agent link until the next sync.
		visible := false
		for _, dir := range b.Targets {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				visible = true
				break
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		}
		if !visible {
			info, err := entry.Info()
			if err != nil {
				return nil, err
			}
			plan = append(plan, pruneItem{path, info})
		}
	}
	for _, name := range names {
		if !slices.ContainsFunc(plan, func(p pruneItem) bool { return p.info.Name() == name }) {
			return nil, fmt.Errorf("%q is not an eligible unregistered copy; run skillbox prune --dry-run", name)
		}
	}
	return plan, nil
}

func prune(home string, names []string, dry bool, in io.Reader, out io.Writer) error {
	plan, err := prunePlan(home, names)
	if err != nil {
		return err
	}
	if len(plan) == 0 {
		_, err := fmt.Fprintln(out, "No unregistered skill copies eligible for removal.")
		return err
	}
	var preview strings.Builder
	fmt.Fprintln(&preview, "Unregistered skill directories (including all contents):")
	for _, item := range plan {
		fmt.Fprintf(&preview, "  %s  %q\n", item.info.Name(), item.path)
	}
	if dry {
		fmt.Fprintln(&preview, "Dry run. Nothing deleted.")
	} else {
		fmt.Fprint(&preview, "Permanently delete everything listed above? [y/N] ")
	}
	if _, err := io.WriteString(out, preview.String()); err != nil || dry {
		return err
	}
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	if err != nil || (answer != "y" && answer != "yes") {
		_, err := fmt.Fprintln(out, "Cancelled. Nothing deleted.")
		return err
	}

	// Do not block writes while the user is reading. Recheck the whole plan
	// under the writer lock so confirmation never covers new or replaced skills.
	f, err := lock(home)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := prunePlan(home, names)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(plan, current, func(a, b pruneItem) bool {
		return a.path == b.path && os.SameFile(a.info, b.info) && a.info.ModTime().Equal(b.info.ModTime())
	}) {
		return errors.New("prune candidates changed; nothing deleted, review again")
	}
	for _, item := range plan {
		if err := os.RemoveAll(item.path); err != nil {
			return err
		}
		fmt.Fprintln(out, "Deleted", item.info.Name())
	}
	return nil
}
