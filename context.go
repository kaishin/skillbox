package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kaishin/skillbox/internal/catalog"
)

// A project hint never writes to the global view. Two agents in different
// worktrees can ask for context concurrently without changing each other's pins.
func projectSkills(dir string, skills []catalog.Skill) ([]catalog.Skill, error) {
	var files []string
	for {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		root := false
		for _, entry := range entries {
			files = append(files, entry.Name())
			if entry.Name() == ".git" {
				root = true
			}
		}
		if root || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir)
	}
	var matches []catalog.Skill
nextSkill:
	for _, s := range skills {
		for _, pattern := range s.Meta.PinWhen {
			if strings.ContainsRune(pattern, filepath.Separator) {
				return nil, fmt.Errorf("%s: pin_when requires a filename glob, got %q", s.Name, pattern)
			}
			for _, name := range files {
				match, err := filepath.Match(pattern, name)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", s.Name, err)
				}
				if match {
					matches = append(matches, s)
					continue nextSkill
				}
			}
		}
	}
	return matches, nil
}
