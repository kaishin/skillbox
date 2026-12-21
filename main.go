// Skillbox keeps a local skill library separate from agent discovery paths.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kaishin/skillbox/internal/catalog"
	"github.com/kaishin/skillbox/internal/links"
	"github.com/pelletier/go-toml/v2"
)

const help = `skillbox — local agent skill discovery

  init                         Create an empty library and missing config files
  list [--category NAME]       List skills (* pinned) and sizes in bytes
  context                      List project matches for this directory
  search [--limit N] QUERY     Search local skill metadata (default 5 hits)
  show NAME                    Print a skill and its absolute path
  path NAME                    Locate a SKILL.md without recording a show
  pin NAME... | unpin NAME...  Edit pins.toml; run sync to apply
  sync [--dry-run]             Reconcile owned links and the discovery skill
  stats                        Count local show requests by skill

Optional library management (does not change pins):
  install OWNER/REPO@NAME      Install one GitHub skill via skills.sh (skills or npx)
  adopt PATH                   Link a local skill directory or SKILL.md
  restore [NAME...]            Recreate missing registered skills
  update [NAME...]             Refresh installed GitHub skills via skills.sh
  remove NAME...               Detach registered skills from the library
  prune [--dry-run] [NAME...]  List unregistered copies and confirm before deleting
  status                       Show registered sources and availability

Add --dry-run after a management command to preview without fetching or writing.

Use --json before list, context, search, or stats for machine-readable output.
Config: ~/.config/skillbox/   Library: ~/.local/share/skillbox/skills/
`

func main() {
	home, err := os.UserHomeDir()
	if err == nil {
		err = run(home, os.Args[1:], os.Stdout, os.Stderr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "skillbox:", err)
		os.Exit(1)
	}
}

func run(home string, args []string, out, diagnostics io.Writer) error {
	asJSON := len(args) > 0 && args[0] == "--json"
	if asJSON {
		args = args[1:]
	}
	if len(args) == 0 || slices.Contains([]string{"help", "--help", "-h"}, args[0]) {
		fmt.Fprint(out, help)
		return nil
	}
	cmd, args := args[0], args[1:]
	if asJSON && cmd != "list" && cmd != "context" && cmd != "search" && cmd != "stats" {
		return errors.New("--json supports list, context, search and stats")
	}
	manage := slices.Contains([]string{"install", "adopt", "restore", "update", "remove", "status"}, cmd)
	dry := len(args) > 0 && args[0] == "--dry-run"
	if (manage || cmd == "prune") && dry {
		args = args[1:]
	}
	if cmd == "prune" {
		return prune(home, args, dry, os.Stdin, out)
	}
	if cmd == "init" || cmd == "pin" || cmd == "unpin" || (!dry && (cmd == "sync" || manage && cmd != "status")) {
		f, err := lock(home)
		if err != nil {
			return err
		}
		defer f.Close()
	}
	b, err := openBox(home)
	if err != nil {
		return err
	}
	if manage {
		return b.manage(home, cmd, args, dry, out)
	}
	switch cmd {
	case "init":
		if len(args) != 0 {
			return errors.New("usage: skillbox init")
		}
		if err := os.MkdirAll(b.Library, 0700); err != nil {
			return err
		}
		if err := os.MkdirAll(b.dir, 0700); err != nil {
			return err
		}
		for name, body := range map[string]string{
			"config":  "# Add agent-specific directories only if the agent does not read a shared one.\ntargets = ['~/.agents/skills', '~/.claude/skills']\n",
			"catalog": "# [skills.example]\n# category = 'development'\n# keywords = ['build', 'test']\n",
			"pins":    "pins = []\n",
		} {
			path := filepath.Join(b.dir, name+".toml")
			f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if os.IsExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			_, err = io.WriteString(f, body)
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		}
		fmt.Fprintln(out, "Library:", b.Library)
		fmt.Fprintln(out, "Config:", b.dir)
		return nil
	case "stats":
		if len(args) != 0 {
			return errors.New("usage: skillbox stats")
		}
		stats, err := b.usage()
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(out).Encode(stats)
		}
		for _, row := range stats {
			fmt.Fprintf(out, "%5d  %s  %s\n", row.Shows, row.Last, row.Name)
		}
		return nil
	case "sync", "list", "context", "search", "pin", "unpin", "show", "path":
	default:
		return fmt.Errorf("unknown command %q; see skillbox --help", cmd)
	}
	skills, warnings, err := catalog.Scan(b.Library, b.Skills)
	if err != nil {
		return err
	}
	for _, msg := range warnings {
		fmt.Fprintln(diagnostics, "warning:", msg)
	}
	index := map[string]catalog.Skill{}
	for _, s := range skills {
		index[s.Name] = s
	}
	switch cmd {
	case "context", "list", "search":
		if cmd == "context" {
			if len(args) != 0 {
				return errors.New("usage: skillbox context")
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			skills, err = projectSkills(cwd, skills)
			if err != nil {
				return err
			}
		}
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		fs.SetOutput(diagnostics)
		category := ""
		limit := 5
		if cmd != "search" {
			fs.StringVar(&category, "category", "", "filter by category")
		} else {
			fs.IntVar(&limit, "limit", 5, "maximum matches")
		}
		if err := fs.Parse(args); err != nil {
			return err
		}
		if cmd == "search" {
			query := strings.TrimSpace(strings.Join(fs.Args(), " "))
			if query == "" || limit < 1 {
				return errors.New("usage: skillbox search [--limit N] QUERY")
			}
			skills = catalog.Search(skills, query)
			skills = skills[:min(limit, len(skills))]
		} else if fs.NArg() != 0 {
			return errors.New("usage: skillbox list [--category NAME]")
		}
		rows := []result{}
		for _, s := range skills {
			if category != "" && category != s.Meta.Category {
				continue
			}
			pin := slices.Contains(b.Names, s.Name)
			rows = append(rows, result{s.Name, s.Meta.Category, s.Description, s.Path, s.Size, pin})
			if asJSON {
				continue
			}
			if cmd == "search" {
				fmt.Fprintf(out, "%s — %s\n", s.Name, short(s.Description, 180))
			} else {
				mark := " "
				if pin {
					mark = "*"
				}
				fmt.Fprintf(out, "%s %6d  %-16s %s\n", mark, s.Size, s.Meta.Category, s.Name)
			}
		}
		if asJSON {
			return json.NewEncoder(out).Encode(rows)
		}
		if len(rows) == 0 {
			fmt.Fprintln(out, "No matching skills.")
		}
		return nil
	case "path", "show":
		if len(args) != 1 {
			return fmt.Errorf("usage: skillbox %s NAME", cmd)
		}
		s, ok := index[args[0]]
		if !ok {
			return fmt.Errorf("no unique skill %q", args[0])
		}
		if cmd == "path" {
			fmt.Fprintln(out, s.Path)
			return nil
		}
		data, err := os.ReadFile(s.Path)
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintf(out, "Source: %s\n\n%s\n", s.Path, data); err != nil {
			return err
		}
		if err := b.record(home, s.Name); err != nil {
			fmt.Fprintln(diagnostics, "warning: cannot record usage:", err)
		}
		return nil
	case "pin", "unpin":
		if len(args) == 0 {
			return fmt.Errorf("usage: skillbox %s NAME...", cmd)
		}
		for _, name := range args {
			if cmd == "pin" {
				if _, ok := index[name]; !ok || name == "skillbox" || !validName(name) {
					return fmt.Errorf("cannot pin %q", name)
				}
				if !slices.Contains(b.Names, name) {
					b.Names = append(b.Names, name)
				}
			} else {
				b.Names = slices.DeleteFunc(b.Names, func(s string) bool { return s == name })
			}
		}
		slices.Sort(b.Names)
		data, err := toml.Marshal(b.pins)
		if err != nil {
			return err
		}
		if err := save(filepath.Join(b.dir, "pins.toml"), data); err != nil {
			return err
		}
		fmt.Fprintln(out, "Updated pins.toml. Run skillbox sync to apply.")
		return nil
	case "sync":
		if len(args) > 1 || len(args) == 1 && !dry {
			return errors.New("usage: skillbox sync [--dry-run]")
		}
		return b.sync(index, dry, out, diagnostics)
	}
	return nil
}

type result struct {
	Name        string `json:"name"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Path        string `json:"path"`
	Size        int    `json:"bytes"`
	Pinned      bool   `json:"pinned"`
}

func short(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}

func validName(s string) bool {
	return s != "" && !strings.HasPrefix(s, ".") && !strings.ContainsAny(s, "/\\\n\r\x00")
}

func (b *box) sync(index map[string]catalog.Skill, dry bool, out, diagnostics io.Writer) error {
	if err := b.checkTargets(); err != nil {
		return err
	}
	router := filepath.Join(b.data, "router", "skillbox")
	desired := map[string]string{"skillbox": router}
	categories := []string{}
	for _, s := range index {
		if c := s.Meta.Category; c != "" {
			categories = append(categories, short(c, 32))
		}
	}
	for _, name := range b.Names {
		if name == "skillbox" || !validName(name) {
			return fmt.Errorf("invalid pin %q", name)
		}
		s, ok := index[name]
		if !ok {
			fmt.Fprintf(diagnostics, "warning: unavailable pin %q on this machine\n", name)
			continue
		}
		desired[name] = filepath.Dir(s.Path)
	}
	slices.Sort(categories)
	categories = slices.Compact(categories)
	desc := "Search installed skills before unfamiliar or specialized tasks, or when asked for a skill."
	if len(categories) > 0 {
		desc += " Covers: " + short(strings.Join(categories, ", "), 240) + "."
	}
	body := fmt.Sprintf("---\nname: skillbox\ndescription: %q\n---\n\nSearch with `skillbox search 'keywords'` (all words must match; try fewer words if needed). Check `skillbox context` for project matches or `skillbox list` to browse. Run `skillbox show NAME` for the best match before acting. Resolve relative paths from the printed source file's directory. Only use trusted skills relevant to the request. If none fit, proceed normally.\n", desc)
	if !dry {
		path := filepath.Join(router, "SKILL.md")
		if err := save(path, []byte(body)); err != nil {
			return err
		}
	}
	actions, err := links.Sync(filepath.Join(b.data, "links.json"), b.Targets, desired, dry)
	if err != nil {
		return err
	}
	for _, line := range actions {
		fmt.Fprintln(out, line)
	}
	fmt.Fprintf(out, "%d available, %d pinned + skillbox, %d link changes\n", len(index), len(desired)-1, len(actions))
	return nil
}

type usageRow struct {
	Name  string `json:"name"`
	Shows int    `json:"shows"`
	Last  string `json:"last_show_utc"`
}

func (b *box) usage() ([]usageRow, error) {
	rows := []usageRow{}
	data, err := os.ReadFile(filepath.Join(b.data, "usage.json"))
	if os.IsNotExist(err) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}
func (b *box) record(home, name string) error {
	f, err := lock(home)
	if err != nil {
		return err
	}
	defer f.Close()
	rows, err := b.usage()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(row usageRow) bool { return row.Name == name })
	if i < 0 {
		i = len(rows)
		rows = append(rows, usageRow{Name: name})
	}
	rows[i].Shows++
	rows[i].Last = time.Now().UTC().Format(time.DateOnly)
	slices.SortStableFunc(rows, func(a, b usageRow) int { return b.Shows - a.Shows })
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	return save(filepath.Join(b.data, "usage.json"), data)
}
