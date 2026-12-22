package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kaishin/skillbox/internal/catalog"
)

// Keep existing records as raw JSON so a change to one skill does not discard
// other installers' provenance fields or put machine-specific paths into Git.
type registry struct {
	Version int                        `json:"version"`
	Skills  map[string]json.RawMessage `json:"skills"`
}
type source struct {
	Spec       string `json:"spec"`
	Package    string `json:"package,omitempty"`
	Skill      string `json:"skill,omitempty"`
	SourceType string `json:"sourceType"`
	Target     string `json:"target,omitempty"`
	SkillPath  string `json:"skillPath,omitempty"`
	AddedAt    string `json:"addedAt,omitempty"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func safeID(name string) bool {
	return identifier.MatchString(name) && !strings.EqualFold(name, "skillbox") && !strings.EqualFold(name, "synced")
}

func readRegistry(path string) (registry, error) {
	var r registry
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if _, e := os.Lstat(path); os.IsNotExist(e) {
			return registry{1, make(map[string]json.RawMessage)}, nil
		}
	}
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(data, &r); err != nil {
		return r, err
	}
	if r.Version != 1 || r.Skills == nil {
		return r, errors.New("expected version 1 registry with a skills object")
	}
	return r, nil
}

func (r registry) entry(name string) (source, error) {
	var src source
	if !safeID(name) {
		return src, fmt.Errorf("invalid registry name %q", name)
	}
	data, ok := r.Skills[name]
	if !ok {
		return src, fmt.Errorf("%q is not registered", name)
	}
	if err := json.Unmarshal(data, &src); err != nil {
		return src, err
	}
	switch src.SourceType {
	case "github":
		var repo, id string
		if strings.HasPrefix(src.Spec, "https://") {
			loc, err := parseURL(src.Spec)
			if err != nil {
				return src, err
			}
			repo, id = loc.Repo, name
		} else {
			var err error
			if repo, id, err = parseSpec(src.Spec); err != nil {
				return src, err
			}
		}
		if id != name || src.Package != "" && src.Package != repo || src.Skill != "" && src.Skill != id {
			return src, fmt.Errorf("inconsistent source for %q", name)
		}
		src.Package, src.Skill = repo, id
	case "local":
		if !filepath.IsAbs(src.Target) && !strings.HasPrefix(src.Target, "~/") {
			return src, fmt.Errorf("invalid local target for %q", name)
		}
	default:
		return src, fmt.Errorf("unsupported source type %q for %s", src.SourceType, name)
	}
	return src, nil
}

func (r registry) write(path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return save(path, append(data, '\n'))
}

func (s source) localPath(home string) string {
	if rest, ok := strings.CutPrefix(s.Target, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return filepath.Clean(s.Target)
}

func localSource(home, path string) (source, string, error) {
	var src source
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[2:])
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return src, "", err
	}
	if filepath.Base(path) == "SKILL.md" {
		path = filepath.Dir(path)
	}
	name, err := catalog.Name(filepath.Join(path, "SKILL.md"))
	if err != nil {
		return src, "", err
	}
	if !safeID(name) {
		return src, "", fmt.Errorf("unsupported skill name %q", name)
	}
	if rel, err := filepath.Rel(home, path); err == nil && filepath.IsLocal(rel) {
		path = "~/" + rel
	}
	return source{Spec: "local:" + path, SourceType: "local", Target: path}, name, nil
}

type manager struct {
	*box
	home, file string
	registry   registry
	out        io.Writer
	dry        bool
	fetched    string // Staged download for install, which learns the name from it.
}

func (b *box) manage(home, cmd string, args []string, dry bool, out io.Writer) error {
	if err := b.checkTargets(); err != nil {
		return err
	}
	file := filepath.Join(b.dir, "registry.json")
	r, err := readRegistry(file)
	if err != nil {
		return err
	}
	m := manager{box: b, home: home, file: file, registry: r, out: out, dry: dry}
	if cmd == "install" || cmd == "adopt" {
		if len(args) != 1 {
			return fmt.Errorf("%s requires one source", cmd)
		}
		var name string
		var src source
		if cmd == "install" {
			loc, err := parseURL(args[0])
			if err != nil {
				return err
			}
			if dry {
				fmt.Fprintf(out, "would install %s (name and conflicts are checked after download)\n", loc)
				return nil
			}
			if err := os.MkdirAll(b.Library, 0700); err != nil {
				return err
			}
			stage, err := os.MkdirTemp(b.Library, ".skillbox-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(stage)
			if m.fetched, err = download(stage, loc); err != nil {
				return err
			}
			if name, err = catalog.Name(filepath.Join(m.fetched, "SKILL.md")); err != nil {
				return fmt.Errorf("%s: %w", loc, err)
			}
			if !safeID(name) {
				return fmt.Errorf("unsupported skill name %q", name)
			}
			src = source{Spec: loc.String(), SourceType: "github", Package: loc.Repo, Skill: name}
		} else {
			src, name, err = localSource(home, args[0])
			if err != nil {
				return err
			}
		}
		if _, ok := r.Skills[name]; ok {
			return fmt.Errorf("%s already registered; use restore or update", name)
		}
		src.AddedAt = time.Now().UTC().Format(time.RFC3339)
		return m.apply(cmd, name, src, false)
	}
	if cmd == "status" && len(args) > 0 {
		return errors.New("usage: skillbox status")
	}
	if cmd == "remove" && len(args) == 0 {
		return errors.New("usage: skillbox remove NAME...")
	}
	all := len(args) == 0
	if all {
		for name := range r.Skills {
			args = append(args, name)
		}
		slices.Sort(args)
		if len(args) == 0 {
			fmt.Fprintln(out, "No registered skills.")
			return nil
		}
	}
	// Preflight requested names before starting a batch. Each entry then commits
	// independently, so a failed network download can be retried with restore.
	for _, name := range args {
		if _, err := r.entry(name); err != nil {
			return err
		}
	}
	var failures []error
	for _, name := range args {
		src, err := m.registry.entry(name)
		if err == nil {
			err = m.apply(cmd, name, src, all)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(failures...)
}

func (m *manager) apply(cmd, name string, src source, all bool) error {
	dest := filepath.Join(m.Library, name)
	info, err := os.Lstat(dest)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	exists := err == nil
	local := src.SourceType == "local"
	target := src.localPath(m.home)
	sameLink := false
	if exists && local && info.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(dest)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(m.Library, link)
		}
		sameLink = filepath.Clean(link) == target
	}
	if cmd == "status" {
		state := "missing"
		if exists {
			state = "present"
			if local && !sameLink || !local && !info.IsDir() {
				state = "conflict"
			} else if _, err := os.Stat(filepath.Join(dest, "SKILL.md")); err != nil {
				state = "broken"
			}
		}
		fmt.Fprintf(m.out, "%-9s %-25s %s\n", state, name, src.Spec)
		return nil
	}
	if cmd == "update" && local {
		if !all {
			fmt.Fprintf(m.out, "skip %s: update its local provider instead\n", name)
		}
		return nil
	}
	if cmd == "update" && !exists {
		if !all {
			return fmt.Errorf("not installed; run skillbox restore %s", name)
		}
		fmt.Fprintf(m.out, "skip %s: not installed; use restore\n", name)
		return nil
	}
	if exists {
		if local && !sameLink || !local && !info.IsDir() {
			return fmt.Errorf("refusing to replace %s", dest)
		}
		if cmd == "install" {
			return fmt.Errorf("unregistered destination exists: %s", dest)
		}
		if !local {
			if err := checkTree(dest, name); err != nil {
				return err
			}
		}
		if cmd == "restore" {
			if _, err := os.Stat(filepath.Join(dest, "SKILL.md")); err != nil {
				if local && all && os.IsNotExist(err) {
					fmt.Fprintf(m.out, "skip %s: local provider unavailable\n", name)
					return nil
				}
				return err
			}
			return nil
		}
	}
	declared := name
	if local && (exists || cmd != "remove") {
		declared, err = catalog.Name(filepath.Join(target, "SKILL.md"))
		if cmd == "remove" && os.IsNotExist(err) {
			declared, err = name, nil
		}
		if err != nil {
			if all && os.IsNotExist(err) {
				fmt.Fprintf(m.out, "skip %s: local provider unavailable\n", name)
				return nil
			}
			return err
		}
		if !safeID(declared) {
			return fmt.Errorf("invalid declared name %q", declared)
		}
		real, err := physical(target)
		if err != nil {
			return err
		}
		for _, root := range append(slices.Clone(m.Targets), m.Library) {
			base, err := physical(root)
			if err != nil {
				return err
			}
			if strings.HasPrefix(real+"/", base+"/") || strings.HasPrefix(base+"/", real+"/") {
				return fmt.Errorf("local provider overlaps %s", root)
			}
		}
	}
	if cmd == "remove" {
		if slices.Contains(m.Names, declared) || slices.Contains(m.Names, name) {
			return fmt.Errorf("unpin %s and sync before removing", declared)
		}
		for _, dir := range m.Targets {
			if link, err := os.Readlink(filepath.Join(dir, declared)); err == nil && link == dest {
				return fmt.Errorf("run sync before removing %s", name)
			}
		}
	} else if !exists {
		skills, _, err := catalog.Scan(m.Library, nil)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, s := range skills {
			if s.Name == declared {
				return fmt.Errorf("skill %q already provided by %s", declared, s.Path)
			}
		}
	}
	if !local && cmd != "remove" {
		if _, err := src.location(); err != nil {
			return err
		}
	}
	if m.dry {
		fmt.Fprintf(m.out, "would %s %s (%s)\n", cmd, name, src.Spec)
		return nil
	}
	if err := os.MkdirAll(m.Library, 0700); err != nil {
		return err
	}
	return m.commit(cmd, name, src, info, sameLink)
}

func (m *manager) commit(cmd, name string, src source, before os.FileInfo, sameLink bool) error {
	dest := filepath.Join(m.Library, name)
	nextRegistry := registry{Version: 1, Skills: maps.Clone(m.registry.Skills)}
	if cmd == "adopt" || cmd == "install" {
		entry, err := json.Marshal(src)
		if err != nil {
			return err
		}
		nextRegistry.Skills[name] = entry
		if sameLink {
			if err := nextRegistry.write(m.file); err != nil {
				return err
			}
			fmt.Fprintln(m.out, "registered existing link:", name)
			return nil
		}
	}
	if cmd == "remove" {
		delete(nextRegistry.Skills, name)
	}
	stage, err := os.MkdirTemp(m.Library, ".skillbox-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	next := filepath.Join(stage, "link")
	if cmd != "remove" {
		if src.SourceType == "local" {
			err = os.Symlink(src.localPath(m.home), next)
		} else {
			next = m.fetched
			if next == "" {
				var loc location
				if loc, err = src.location(); err == nil {
					next, err = download(stage, loc)
				}
			}
			if err == nil {
				err = checkTree(next, name)
			}
		}
		if err != nil {
			return err
		}
	}
	// A download may take a while. Do not replace a path that appeared or
	// changed ownership after preflight.
	now, statErr := os.Lstat(dest)
	if before == nil && !os.IsNotExist(statErr) || before != nil && (statErr != nil || !os.SameFile(before, now)) {
		return fmt.Errorf("destination changed during operation: %s", dest)
	}
	// Never discard a replaced directory. Its hidden backup is on the same
	// filesystem as the library, outside discovery and independent of staging.
	var backup string
	if before != nil {
		dir, err := os.MkdirTemp(m.Library, ".previous-*")
		if err != nil {
			return err
		}
		backup = filepath.Join(dir, name)
		if err = os.Rename(dest, backup); err != nil {
			return err
		}
	}
	if cmd != "remove" {
		err = os.Rename(next, dest)
	}
	if err == nil && (cmd == "remove" || cmd == "install" || cmd == "adopt") {
		err = nextRegistry.write(m.file)
		if err != nil && cmd != "remove" {
			err = errors.Join(err, os.Rename(dest, next))
		}
	}
	if err != nil {
		if backup != "" {
			err = errors.Join(err, os.Rename(backup, dest))
		}
		return err
	}
	m.registry = nextRegistry
	if backup != "" {
		fmt.Fprintln(m.out, "previous:", backup)
	}
	fmt.Fprintf(m.out, "%s %s (%s)\n", cmd, name, src.Spec)
	return nil
}
