# Skillbox

Keep a large local collection of `SKILL.md` files without advertising every skill to every coding agent. Skillbox links a small set of pins and one generated discovery skill into your agents' skill directories. Everything else stays searchable on disk.

Skillbox is a CLI for macOS and Linux. It does not install third-party skills, start a server, or call a model. Use your existing installer or dotfile manager to populate the library.

## Quick start

With Go 1.23 or later and your Go bin directory on `PATH`:

```sh
go install github.com/kaishin/skillbox@latest
skillbox init
```

Place trusted skills in `~/.local/share/skillbox/skills/`. For example, put this in `review/SKILL.md` inside that directory:

```md
---
name: review
description: Check a change for regressions before review.
---
Read the changed files. Report the most important regression first.
```

```sh
skillbox list
skillbox search regressions
skillbox pin review
skillbox sync --dry-run
skillbox sync
```

Restart your agent or reload its skills. The default targets are `~/.agents/skills` (shared by Pi and other agents) and `~/.claude/skills` (Claude Code). Aliases of the same directory are deduplicated. For Antigravity CLI, use the shared directory if supported by your version, or add `~/.gemini/antigravity-cli/skills` to `targets`. Avoid registering the same skills twice. Agents need shell access and `skillbox` on `PATH` to use the discovery skill.

**Existing collections:** back up first. Keep the library outside every directory the agent scans. Move your own skills, preserving their supporting files and fixing any relative symlinks, or retarget your installer. Skillbox does not migrate files, take over existing links, or hide skills left in other discovery paths. A name collision stops sync. Use `sync --dry-run` first.

## Discovery

- `skillbox list [--category NAME]` marks pins with `*` and shows `SKILL.md` sizes in bytes.
- `skillbox search [--limit N] 'keywords'` ranks case-insensitive matches across names, categories, keywords, and descriptions. All words must match. Default: five results.
- `skillbox context` lists project matches based on file and directory names from the current directory up to the nearest `.git` boundary, or the filesystem root. It never changes global pins.
- `skillbox show NAME` prints the absolute source path and full instructions. Resolve references relative to the source file. `skillbox path NAME` prints only its path.
- `skillbox stats` counts successful `show` requests, not executions or direct reads of pinned files. Only names, counts, and the last UTC date are stored locally. No prompts or query history.
- Use `--json` before `list`, `context`, `search`, or `stats`, for example `skillbox --json search review`.

Each lookup scans the current library. Skillbox follows symlinks, skips hidden subdirectories and stops at each `SKILL.md`. It uses the declared YAML `name`, not the containing directory's name. Malformed files and ambiguous duplicate names produce warnings and are excluded. Review skills before adding them: their instructions and supporting scripts may be acted on by your agent.

## Portable configuration

Keep these three files under `~/.config/skillbox/` in version control if you want to share preferences across machines. Individual file symlinks are supported.

`config.toml` — optional path overrides, absolute or starting with `~/`:

```toml
library = '~/.local/share/skillbox/skills'
targets = ['~/.agents/skills', '~/.claude/skills']
```

`pins.toml` — managed by `skillbox pin NAME...` and `skillbox unpin NAME...`. These commands rewrite the file; keep comments and other settings elsewhere.

```toml
pins = ['review']
```

`catalog.toml` — optional per-skill search hints, independent of upstream skill files:

```toml
[skills.review]
category = 'development'
keywords = ['feedback', 'pull request']
pin_when = ['go.mod', '*.sln'] # contextual suggestion, not a global link
```

Run `skillbox sync` after changing pins, categories, or targets. Missing pins are skipped with a warning but stay in the config. `skillbox` is reserved for the generated discovery skill, whose description includes a compact list of available categories.

Local state under `~/.local/share/skillbox/` includes `router/`, `usage.json`, and `links.json`. Do not sync these across machines. Keep `links.json` private and intact: it records which symlinks Skillbox owns, including links under previous targets. Unpinning removes only recorded symlinks whose destination text still matches. Skillbox leaves modified paths alone. To detach all pins, unpin them and sync; to remove the discovery skill as well, manually unlink its verified symlink in each target before removing local state.

## Development

```sh
go test ./...
go vet ./...
go build .
```
