package catalog

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func fixtureFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func fixtureSkill(t *testing.T, root, dir, name string) string {
	t.Helper()
	return fixtureFile(t, filepath.Join(root, dir, "SKILL.md"), fmt.Sprintf("---\nname: %s\ndescription: A local skill.\n---\nBody.\n", name))
}

func fixtureLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func skillNames(skills []Skill) []string {
	names := make([]string, len(skills))
	for i, skill := range skills {
		names[i] = skill.Name
	}
	return names
}

func TestScanDeclaredNamesMetadataAndBoundaries(t *testing.T) {
	root := t.TempDir()
	fixtureSkill(t, root, "group/first-directory", "zeta")
	content := "\xef\xbb\xbf---\r\nname: alpha\r\ndescription: >-\r\n  Build café tools\r\n  with folded YAML.\r\nlicense: MIT\r\n---\r\n" + strings.Repeat("body\n", 15000)
	path := fixtureFile(t, filepath.Join(root, "group/second-directory/SKILL.md"), content)
	fixtureSkill(t, root, "group/second-directory/resources/nested", "not-a-skill")
	fixtureSkill(t, root, ".hidden/private", "hidden")
	fixtureSkill(t, root, "group/.hidden", "also-hidden")
	fixtureFile(t, filepath.Join(root, "unrelated.md"), "not a skill")
	metadata := map[string]Meta{
		"alpha":            {Category: "development", Keywords: []string{"build"}, PinWhen: []string{"coding"}},
		"second-directory": {Category: "wrong"},
	}

	skills, warnings, err := Scan(root, metadata)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("Scan: warnings=%v err=%v", warnings, err)
	}
	if got := skillNames(skills); !reflect.DeepEqual(got, []string{"alpha", "zeta"}) {
		t.Fatalf("names: %v", got)
	}
	alpha := skills[0]
	if alpha.Description != "Build café tools with folded YAML." || alpha.Path != path || !filepath.IsAbs(alpha.Path) || alpha.Size != len(content) {
		t.Fatalf("unexpected alpha: %+v", alpha)
	}
	if !reflect.DeepEqual(alpha.Meta, metadata["alpha"]) || !reflect.DeepEqual(skills[1].Meta, Meta{}) {
		t.Fatalf("metadata: %+v", skills)
	}
	alpha.Meta.Keywords[0], alpha.Meta.PinWhen[0] = "changed", "changed"
	if metadata["alpha"].Keywords[0] != "build" || metadata["alpha"].PinWhen[0] != "coding" {
		t.Fatal("Scan returned caller-owned metadata slices")
	}
}

func TestScanSymlinkDirectoriesFilesAliasesAndCycles(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "library")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(base, "external")
	fixtureSkill(t, external, "real", "linked-directory")
	fixtureLink(t, filepath.Join("..", "external", "real"), filepath.Join(root, "a-dir"))
	fixtureLink(t, filepath.Join("..", "external", "real"), filepath.Join(root, "b-dir-alias"))
	// RCM may symlink SKILL.md to a source file with an unrelated name.
	source := fixtureFile(t, filepath.Join(base, ".sources", "skill-source"), "---\nname: linked-file\ndescription: From a file symlink.\n---\n")
	fixtureLink(t, source, filepath.Join(root, "c-file", "SKILL.md"))
	fixtureLink(t, source, filepath.Join(root, "d-file-alias", "SKILL.md"))
	if err := os.MkdirAll(filepath.Join(root, "group"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureLink(t, "..", filepath.Join(root, "group", "back"))
	fixtureLink(t, "missing", filepath.Join(root, "broken"))
	fixtureLink(t, "self", filepath.Join(root, "self"))
	fixtureLink(t, external, filepath.Join(root, ".hidden-link"))

	skills, warnings, err := Scan(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := skillNames(skills); !reflect.DeepEqual(got, []string{"linked-directory", "linked-file"}) {
		t.Fatalf("names: %v", got)
	}
	if skills[0].Path != filepath.Join(root, "a-dir", "SKILL.md") || skills[1].Path != filepath.Join(root, "c-file", "SKILL.md") {
		t.Fatalf("paths do not retain library aliases: %+v", skills)
	}
	if len(warnings) != 3 || !strings.Contains(strings.Join(warnings, "\n"), "cycle") || !sort.StringsAreSorted(warnings) {
		t.Fatalf("warnings: %v", warnings)
	}
	// An explicitly supplied root may itself be a directory symlink.
	fixtureLink(t, root, filepath.Join(base, "root-alias"))
	aliased, _, err := Scan(filepath.Join(base, "root-alias"), nil)
	if err != nil || !reflect.DeepEqual(skillNames(aliased), skillNames(skills)) {
		t.Fatalf("symlink root: skills=%v err=%v", aliased, err)
	}
}

func TestScanExcludesEveryAmbiguousDuplicate(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"one", "two", "three"} {
		fixtureSkill(t, root, dir, "duplicate")
	}
	fixtureSkill(t, root, "four", "unique")
	skills, warnings, err := Scan(root, nil)
	if err != nil || !reflect.DeepEqual(skillNames(skills), []string{"unique"}) {
		t.Fatalf("skills=%v err=%v", skills, err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "duplicate") || !strings.Contains(warnings[0], "ambiguous") {
		t.Fatalf("warnings: %v", warnings)
	}
	for _, dir := range []string{"one", "two", "three"} {
		if !strings.Contains(warnings[0], filepath.Join(root, dir, "SKILL.md")) {
			t.Fatalf("duplicate warning omits %q: %v", dir, warnings)
		}
	}
}

func TestScanInvalidSkillsWarnAndStopAtTheirBoundary(t *testing.T) {
	cases := map[string]string{
		"no-frontmatter":   "name: invalid\ndescription: Not frontmatter.\n",
		"unclosed":         "---\nname: invalid\ndescription: No closing delimiter.\n",
		"bad-yaml":         "---\nname: [\n---\n",
		"no-name":          "---\ndescription: Missing a name.\n---\n",
		"no-description":   "---\nname: invalid\n---\n",
		"blank-name":       "---\nname: '  '\ndescription: Empty name.\n---\n",
		"null-description": "---\nname: invalid\ndescription: null\n---\n",
		"numeric-name":     "---\nname: 42\ndescription: Wrong type.\n---\n",
		"list-description": "---\nname: invalid\ndescription: [not, a, string]\n---\n",
		"duplicate-keys":   "---\nname: first\nname: second\ndescription: Duplicate YAML keys.\n---\n",
		"non-mapping":      "---\n- name\n- description\n---\n",
	}
	root := t.TempDir()
	for dir, content := range cases {
		fixtureFile(t, filepath.Join(root, dir, "SKILL.md"), content)
		fixtureSkill(t, root, filepath.Join(dir, "resources"), "must-not-leak")
	}
	fixtureLink(t, "missing-source", filepath.Join(root, "broken-file", "SKILL.md"))
	fixtureSkill(t, root, "broken-file/resources", "also-must-not-leak")
	if err := os.MkdirAll(filepath.Join(root, "directory-file", "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureSkill(t, root, "directory-file/resources", "still-must-not-leak")
	fixtureSkill(t, root, "valid", "valid")
	skills, warnings, err := Scan(root, nil)
	if err != nil || !reflect.DeepEqual(skillNames(skills), []string{"valid"}) {
		t.Fatalf("skills=%v err=%v", skills, err)
	}
	if len(warnings) != len(cases)+2 {
		t.Fatalf("wanted one warning per invalid entry; got %v", warnings)
	}
}

func TestScanRootErrorsAndEmptyLibrary(t *testing.T) {
	root := t.TempDir()
	file := fixtureFile(t, filepath.Join(root, "file"), "ordinary file")
	for _, path := range []string{file, filepath.Join(root, "missing")} {
		if _, _, err := Scan(path, nil); err == nil {
			t.Errorf("Scan(%q) should fail", path)
		}
	}
	skills, warnings, err := Scan(root, nil)
	if err != nil || len(skills) != 0 || len(warnings) != 0 {
		t.Fatalf("empty library: skills=%v warnings=%v err=%v", skills, warnings, err)
	}
	fixtureSkill(t, root, ".", "root-skill")
	fixtureSkill(t, root, "resources/child", "not-independent")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, root)
	if err != nil {
		t.Fatal(err)
	}
	skills, warnings, err = Scan(relative, nil)
	if err != nil || len(warnings) != 0 || !reflect.DeepEqual(skillNames(skills), []string{"root-skill"}) || !filepath.IsAbs(skills[0].Path) {
		t.Fatalf("relative skill root: skills=%v warnings=%v err=%v", skills, warnings, err)
	}
}

func TestScanLiteralDescriptionContainingDelimiter(t *testing.T) {
	root := t.TempDir()
	fixtureFile(t, filepath.Join(root, "SKILL.md"), "---\nname: literal\ndescription: |-\n  First line\n  ---\n  Last line\n...\nBody\n")
	skills, warnings, err := Scan(root, nil)
	if err != nil || len(warnings) != 0 || len(skills) != 1 {
		t.Fatalf("skills=%v warnings=%v err=%v", skills, warnings, err)
	}
	if skills[0].Description != "First line\n---\nLast line" {
		t.Fatalf("literal description: %q", skills[0].Description)
	}
}
