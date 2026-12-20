// Package catalog discovers local skills and searches their descriptive metadata.
package catalog

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Meta is optional, externally supplied metadata, keyed by declared skill name.
type Meta struct {
	Category string   `toml:"category"`
	Keywords []string `toml:"keywords"`
	PinWhen  []string `toml:"pin_when"`
}

// Skill describes a skill's complete SKILL.md file, not just its frontmatter.
// Path is absolute and Size is the file's size in bytes.
type Skill struct {
	Name, Description, Path string
	Size                    int
	Meta                    Meta
}

// Scan recursively discovers SKILL.md files under root, following directory and
// file symlinks. Hidden child directories and everything below a skill directory
// are skipped, even when that skill is invalid. Aliases of the same physical
// directory or symlink target are visited once. Paths retain their library alias.
//
// An inaccessible or non-directory root is fatal. Invalid or inaccessible child
// entries produce warnings instead. All distinct files declaring the same name
// are excluded as ambiguous. Skills and warnings are returned in lexical order.
func Scan(root string, meta map[string]Meta) ([]Skill, []string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, nil, fmt.Errorf("catalog root: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, nil, fmt.Errorf("catalog root %q: %w", root, err)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("catalog root %q is not a directory", root)
	}

	s := scanner{
		visited: make(map[string]bool),
		active:  make(map[string]bool),
		files:   make(map[string]bool),
		byName:  make(map[string][]Skill),
		meta:    meta,
	}
	if err := s.walk(root); err != nil {
		return nil, s.warnings, fmt.Errorf("catalog root %q: %w", root, err)
	}
	var skills []Skill
	for name, candidates := range s.byName {
		if len(candidates) != 1 {
			paths := make([]string, len(candidates))
			for i, candidate := range candidates {
				paths[i] = candidate.Path
			}
			sort.Strings(paths)
			s.warn("duplicate skill name %q is ambiguous; excluded: %s", name, strings.Join(paths, ", "))
			continue
		}
		skills = append(skills, candidates[0])
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].Name < skills[j].Name })
	sort.Strings(s.warnings)
	return skills, s.warnings, nil
}

type scanner struct {
	visited, active, files map[string]bool
	byName                 map[string][]Skill
	meta                   map[string]Meta
	warnings               []string
}

func (s *scanner) warn(format string, args ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf(format, args...))
}

func (s *scanner) walk(dir string) error {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if s.active[real] {
		s.warn("%s: directory symlink cycle; skipped", dir)
		return nil
	}
	if s.visited[real] {
		return nil
	}
	s.visited[real], s.active[real] = true, true
	defer delete(s.active, real)

	path := filepath.Join(dir, "SKILL.md")
	if _, err := os.Lstat(path); err == nil {
		// An invalid SKILL.md is still a boundary: its bundled resources are
		// not independent library entries.
		if err := s.add(path); err != nil {
			s.warn("%s: %v", path, err)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		isDir := entry.IsDir()
		if entry.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil {
				s.warn("%s: %v", path, err)
				continue
			}
			isDir = info.IsDir()
		}
		if isDir {
			if err := s.walk(path); err != nil {
				s.warn("%s: %v", path, err)
			}
		}
	}
	return nil
}

func (s *scanner) add(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("SKILL.md is not a regular file")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if s.files[real] {
		return nil
	}
	s.files[real] = true
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	name, description, err := frontmatter(data)
	if err != nil {
		return err
	}
	m := s.meta[name]
	// Keep returned metadata independent of the caller's backing slices.
	m.Keywords = append([]string(nil), m.Keywords...)
	m.PinWhen = append([]string(nil), m.PinWhen...)
	s.byName[name] = append(s.byName[name], Skill{
		Name: name, Description: description, Path: path, Size: len(data), Meta: m,
	})
	return nil
}

// Name reads a skill identity using the same frontmatter checks as Scan.
func Name(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	name, _, err := frontmatter(data)
	return name, err
}

func frontmatter(data []byte) (string, string, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	line, rest, _ := bytes.Cut(data, []byte("\n"))
	if strings.TrimRight(string(line), " \t\r") != "---" {
		return "", "", fmt.Errorf("missing YAML frontmatter")
	}
	header := rest
	for len(rest) > 0 {
		line, tail, found := bytes.Cut(rest, []byte("\n"))
		marker := strings.TrimRight(string(line), " \t\r")
		if marker == "---" || marker == "..." {
			var fields struct {
				Name        yaml.Node `yaml:"name"`
				Description yaml.Node `yaml:"description"`
			}
			if err := yaml.Unmarshal(header[:len(header)-len(rest)], &fields); err != nil {
				return "", "", fmt.Errorf("invalid YAML frontmatter: %w", err)
			}
			for _, field := range []struct {
				name string
				node yaml.Node
			}{{"name", fields.Name}, {"description", fields.Description}} {
				if field.node.Kind != yaml.ScalarNode || field.node.Tag != "!!str" || strings.TrimSpace(field.node.Value) == "" {
					return "", "", fmt.Errorf("frontmatter %s must be a non-empty string", field.name)
				}
			}
			return strings.TrimSpace(fields.Name.Value), strings.TrimSpace(fields.Description.Value), nil
		}
		if !found {
			break
		}
		rest = tail
	}
	return "", "", fmt.Errorf("unterminated YAML frontmatter")
}
