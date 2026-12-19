// Package links synchronizes explicitly owned skill symlinks.
package links

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// The state contains canonical absolute link paths and the exact text passed to
// os.Symlink. In particular, destinations must not be resolved before comparison.
type ownership struct {
	Version int               `json:"version"`
	Links   map[string]string `json:"links"`
}

type change struct {
	path   string
	before string // Empty means that the path must be absent.
	after  string // Empty means removal.
}

// Sync installs each desired skill in every target and removes obsolete links
// owned by stateFile. Missing target and state directories are created as needed.
// Targets may be directory symlinks; ownership uses their physical paths so that
// aliases share one link and changing an alias cannot redirect later cleanup.
//
// All inputs, ownership records, and collisions are checked before any writes.
// An unowned link is a collision even if its destination is already correct.
// Stale records for missing or changed paths are forgotten without touching them.
// State is versioned JSON: {"version":1,"links":{"absolute path":"destination"}}.
//
// Action lines are deterministic. In dry-run mode they describe the proposed
// changes, with no writes (including directory or state creation). Dry runs also
// permit not-yet-created source directories, for previews of generated skills.
// Otherwise an error rolls back link changes; empty directories may remain. If
// rollback itself fails, the error describes it and recovery ownership is saved
// when possible.
// Callers must serialize calls sharing state and must not concurrently change
// directory ancestors. This is not a defense against hostile filesystem races.
func Sync(stateFile string, targets []string, desired map[string]string, dryRun bool) ([]string, error) {
	statePath, err := resolveStatePath(stateFile)
	if err != nil {
		return nil, err
	}
	old, err := loadState(statePath)
	if err != nil {
		return nil, err
	}

	for _, name := range sortedKeys(desired) {
		if !safeName(name) {
			return nil, fmt.Errorf("invalid skill name %q: expected one safe path component", name)
		}
		dest := desired[name]
		if !filepath.IsAbs(dest) || strings.ContainsRune(dest, 0) {
			return nil, fmt.Errorf("skill %q: destination must be an absolute directory", name)
		}
		info, err := os.Stat(dest)
		if err != nil {
			// Generated skills may not have been written yet during a preview.
			if dryRun && os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("skill %q: %w", name, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("skill %q: destination %q is not a directory", name, dest)
		}
	}

	wanted := make(map[string]string)
	var dirs []string
	for _, target := range targets {
		dir, err := resolveDirectory(target)
		if err != nil {
			return nil, fmt.Errorf("target %q: %w", target, err)
		}
		// EvalSymlinks handles directory aliases. SameFile also handles distinct
		// spellings of an existing directory on case-insensitive filesystems.
		for _, prior := range dirs {
			a, errA := os.Stat(dir)
			b, errB := os.Stat(prior)
			if dir == prior || (errA == nil && errB == nil && os.SameFile(a, b)) {
				dir = prior
				break
			}
		}
		dirs = append(dirs, dir)
		for name, dest := range desired {
			wanted[filepath.Join(dir, name)] = dest
		}
	}

	// The state file must not be a link being managed, or live below one.
	// Also reject overlapping planned links (for example target and target/skill).
	paths := make(map[string]string)
	for path := range old.Links {
		paths[path] = ""
	}
	for path := range wanted {
		paths[path] = ""
	}
	for _, path := range sortedKeys(paths) {
		if within(path, statePath) {
			return nil, fmt.Errorf("state file %q overlaps managed path %q", statePath, path)
		}
		for _, dir := range dirs {
			if within(path, dir) {
				return nil, fmt.Errorf("target %q overlaps managed path %q", dir, path)
			}
		}
	}

	next := ownership{Version: 1, Links: make(map[string]string)}
	var changes []change
	var lines []string
	for _, path := range sortedKeys(paths) {
		before, owned := old.Links[path]
		after, want := wanted[path]
		actual, exists, err := inspectLink(path)
		if err != nil {
			return nil, err
		}
		matches := owned && exists && actual == before
		if want {
			if exists && !matches {
				return nil, fmt.Errorf("collision at %q: not an unchanged owned symlink", path)
			}
			next.Links[path] = after
			if matches && before == after {
				continue
			}
			c := change{path: path, after: after}
			if matches {
				c.before = before
				lines = append(lines, fmt.Sprintf("unlink %s", path))
			}
			changes = append(changes, c)
			lines = append(lines, fmt.Sprintf("link %s -> %s", path, after))
		} else if matches {
			changes = append(changes, change{path: path, before: before})
			lines = append(lines, fmt.Sprintf("unlink %s", path))
		} else if owned {
			lines = append(lines, fmt.Sprintf("forget %s (missing or changed; left untouched)", path))
		}
	}
	if dryRun || (len(changes) == 0 && maps.Equal(old.Links, next.Links)) {
		return lines, nil
	}

	// Stage the complete next state before changing any links. A failed state
	// write must not leave new links without ownership. Rename is the commit.
	temp, err := stageState(statePath, next)
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp)

	var applied []change
	fail := func(cause error) ([]string, error) {
		recovery := ownership{Version: 1, Links: make(map[string]string)}
		for path, dest := range old.Links {
			recovery.Links[path] = dest
		}
		var rollbackErrors []error
		for i := len(applied) - 1; i >= 0; i-- {
			c := applied[i]
			if err := undo(c); err != nil {
				rollbackErrors = append(rollbackErrors, err)
				// Retain ownership of any new link that could not be removed.
				if actual, exists, e := inspectLink(c.path); e == nil && exists && c.after != "" && actual == c.after {
					recovery.Links[c.path] = c.after
				}
			}
		}
		if len(rollbackErrors) != 0 {
			if err := saveState(statePath, recovery); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("save recovery ownership: %w", err))
			}
			return nil, errors.Join(append([]error{cause}, rollbackErrors...)...)
		}
		return nil, cause
	}

	for _, c := range changes {
		if c.after != "" {
			if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
				return fail(err)
			}
		}
		if err := checkParent(c.path); err != nil {
			return fail(err)
		}
		if c.before != "" {
			if err := unlinkExact(c.path, c.before); err != nil {
				return fail(err)
			}
			// Register the removal before attempting a replacement, so a failed
			// symlink creation still restores the original link.
			applied = append(applied, change{path: c.path, before: c.before})
		}
		if c.after != "" {
			if err := os.Symlink(c.after, c.path); err != nil {
				return fail(fmt.Errorf("link %q: %w", c.path, err))
			}
			if c.before != "" {
				applied[len(applied)-1].after = c.after
			} else {
				applied = append(applied, c)
			}
		}
	}
	if err := os.Rename(temp, statePath); err != nil {
		return fail(fmt.Errorf("commit ownership: %w", err))
	}
	return lines, nil
}

func safeName(name string) bool {
	return filepath.IsLocal(name) && name != "." && name != ".." &&
		!strings.ContainsAny(name, "/\\:") && !strings.ContainsFunc(name, unicode.IsControl)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func within(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

// resolveDirectory resolves existing ancestors, but also permits missing tails.
// A dangling directory symlink is an error, not a missing directory to create.
func resolveDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("directory %q must be absolute", path)
	}
	path = filepath.Clean(path)
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		info, err := os.Stat(real)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%q is not a directory", path)
		}
		return real, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	if _, e := os.Lstat(path); e == nil {
		return "", fmt.Errorf("directory %q is a dangling symlink", path)
	} else if !os.IsNotExist(e) {
		return "", e
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	realParent, err := resolveDirectory(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(realParent, filepath.Base(path)), nil
}

func checkParent(path string) error {
	parent := filepath.Dir(path)
	real, err := resolveDirectory(parent)
	if err != nil {
		return err
	}
	if real != parent {
		return fmt.Errorf("refusing redirected ownership path %q", path)
	}
	return nil
}

func resolveStatePath(path string) (string, error) {
	if path == "" {
		return "", errors.New("state file is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, err := resolveDirectory(filepath.Dir(abs))
	if err != nil {
		return "", fmt.Errorf("state directory: %w", err)
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}

func loadState(path string) (ownership, error) {
	s := ownership{Version: 1, Links: make(map[string]string)}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if !info.Mode().IsRegular() {
		return s, fmt.Errorf("state file %q must be a regular file, not a symlink or directory", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	// Decode into a zero value so that a missing version cannot pass validation.
	var decoded ownership
	if err := dec.Decode(&decoded); err != nil {
		return s, fmt.Errorf("read ownership: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return s, errors.New("ownership must contain exactly one JSON object")
	}
	if decoded.Version != 1 || decoded.Links == nil {
		return s, errors.New("ownership requires version 1 and a links object")
	}
	for _, path := range sortedKeys(decoded.Links) {
		dest := decoded.Links[path]
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || !safeName(filepath.Base(path)) || strings.ContainsRune(path, 0) {
			return s, fmt.Errorf("unsafe ownership path %q", path)
		}
		if !filepath.IsAbs(dest) || strings.ContainsRune(dest, 0) {
			return s, fmt.Errorf("invalid ownership destination for %q", path)
		}
		if err := checkParent(path); err != nil {
			return s, err
		}
	}
	return decoded, nil
}

// An existing non-symlink has an empty actual destination, so it never matches
// a valid ownership entry (all recorded destinations are absolute).
func inspectLink(path string) (actual string, exists bool, err error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return "", true, nil
	}
	actual, err = os.Readlink(path)
	return actual, true, err
}

func unlinkExact(path, dest string) error {
	if err := checkParent(path); err != nil {
		return err
	}
	actual, exists, err := inspectLink(path)
	if err != nil {
		return err
	}
	if !exists || actual != dest {
		return fmt.Errorf("refusing to unlink changed path %q", path)
	}
	return os.Remove(path)
}

func undo(c change) error {
	if err := checkParent(c.path); err != nil {
		return fmt.Errorf("rollback %q: %w", c.path, err)
	}
	if c.after != "" {
		if err := unlinkExact(c.path, c.after); err != nil {
			return fmt.Errorf("rollback %q: %w", c.path, err)
		}
	}
	if c.before != "" {
		if err := os.Symlink(c.before, c.path); err != nil {
			return fmt.Errorf("restore %q: %w", c.path, err)
		}
	}
	return nil
}

func stageState(path string, s ownership) (name string, err error) {
	if err := checkParent(path); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("create state directory: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".links-*")
	if err != nil {
		return "", fmt.Errorf("stage ownership: %w", err)
	}
	name = f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(name)
		}
	}()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err = enc.Encode(s); err != nil {
		return name, err
	}
	if err = f.Sync(); err != nil {
		return name, err
	}
	err = f.Close()
	return name, err
}

func saveState(path string, s ownership) error {
	temp, err := stageState(path, s)
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	return os.Rename(temp, path)
}
