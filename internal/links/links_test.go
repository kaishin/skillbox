package links_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kaishin/skillbox/internal/links"
)

func TestSyncLifecycle(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	other := mkdir(t, filepath.Join(root, "other"))
	state := filepath.Join(root, "state", "links.json")
	a := filepath.Join(root, "agent-a", "skills")
	b := filepath.Join(root, "agent-b", "skills")
	desired := map[string]string{"alpha": source, "beta": other}

	actions := syncOK(t, state, []string{b, a}, desired, false)
	if len(actions) != 4 {
		t.Fatalf("initial actions = %v; want four links", actions)
	}
	for _, dir := range []string{a, b} {
		assertLink(t, filepath.Join(dir, "alpha"), source)
		assertLink(t, filepath.Join(dir, "beta"), other)
	}
	if got := readOwnership(t, state); len(got) != 4 {
		t.Fatalf("ownership = %v; want four paths", got)
	}

	// A no-op must not even rewrite the state file.
	stamp := time.Unix(1000000000, 0)
	must(t, os.Chtimes(state, stamp, stamp))
	before := readBytes(t, state)
	if got := syncOK(t, state, []string{a, b}, desired, false); len(got) != 0 {
		t.Fatalf("idempotent actions = %v", got)
	}
	info, err := os.Stat(state)
	must(t, err)
	if !info.ModTime().Equal(stamp) || string(readBytes(t, state)) != string(before) {
		t.Fatal("idempotent sync rewrote state")
	}

	// A changed pin is replaced; a removed pin is unlinked in every target.
	actions = syncOK(t, state, []string{a, b}, map[string]string{"alpha": other}, false)
	if len(actions) != 6 {
		t.Fatalf("update actions = %v; want two replacements and two removals", actions)
	}
	for _, dir := range []string{a, b} {
		assertLink(t, filepath.Join(dir, "alpha"), other)
		assertAbsent(t, filepath.Join(dir, "beta"))
	}

	// Removing a target still cleans its owned links.
	syncOK(t, state, []string{b}, map[string]string{"alpha": other}, false)
	assertAbsent(t, filepath.Join(a, "alpha"))
	assertLink(t, filepath.Join(b, "alpha"), other)
	syncOK(t, state, nil, nil, false)
	assertAbsent(t, filepath.Join(b, "alpha"))
	if got := readOwnership(t, state); len(got) != 0 {
		t.Fatalf("remaining ownership = %v", got)
	}
	if info, err := os.Stat(source); err != nil || !info.IsDir() {
		t.Fatalf("source was changed: %v", err)
	}
}

func TestDirectoryAliasesShareOwnership(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	real := mkdir(t, filepath.Join(root, "shared"))
	alias := filepath.Join(root, "alias")
	must(t, os.Symlink(filepath.Base(real), alias))
	state := filepath.Join(root, "state.json")
	desired := map[string]string{"skill": source}

	if got := syncOK(t, state, []string{alias, real, alias, real + string(filepath.Separator)}, desired, false); len(got) != 1 {
		t.Fatalf("aliased actions = %v; want one link", got)
	}
	if got := readOwnership(t, state); !reflect.DeepEqual(got, map[string]string{filepath.Join(real, "skill"): source}) {
		t.Fatalf("ownership must use physical paths: %v", got)
	}
	if got := syncOK(t, state, []string{real}, desired, false); len(got) != 0 {
		t.Fatalf("switching target spelling changed links: %v", got)
	}

	// Retargeting an alias must not redirect cleanup of the previous directory.
	other := mkdir(t, filepath.Join(root, "other"))
	must(t, os.Remove(alias))
	must(t, os.Symlink(other, alias))
	syncOK(t, state, []string{alias}, desired, false)
	assertAbsent(t, filepath.Join(real, "skill"))
	assertLink(t, filepath.Join(other, "skill"), source)
}

func TestMissingTargetBelowDirectoryAlias(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	parent := mkdir(t, filepath.Join(root, "physical"))
	alias := filepath.Join(root, "alias")
	must(t, os.Symlink(parent, alias))
	target := filepath.Join(alias, "new", "skills")
	state := filepath.Join(root, "state.json")
	desired := map[string]string{"skill": source}
	preview := syncOK(t, state, []string{target}, desired, true)
	assertAbsent(t, filepath.Join(parent, "new"))
	actual := syncOK(t, state, []string{target}, desired, false)
	if !reflect.DeepEqual(preview, actual) {
		t.Fatalf("preview %v != actual %v", preview, actual)
	}
	assertLink(t, filepath.Join(parent, "new", "skills", "skill"), source)
}

func TestCollisionsPreventAllChanges(t *testing.T) {
	for _, kind := range []string{"file", "directory", "matching unowned link", "different unowned link", "dangling unowned link", "modified owned link", "owned replaced by file"} {
		t.Run(kind, func(t *testing.T) {
			root := tempRoot(t)
			source := mkdir(t, filepath.Join(root, "source"))
			other := mkdir(t, filepath.Join(root, "other"))
			target := mkdir(t, filepath.Join(root, "target"))
			state := filepath.Join(root, "state.json")
			blocked := filepath.Join(target, "z-blocked")
			initial := map[string]string{"stale": source}
			if strings.HasPrefix(kind, "modified owned") || strings.HasPrefix(kind, "owned replaced") {
				initial["z-blocked"] = source
			}
			syncOK(t, state, []string{target}, initial, false)
			if _, ok := initial["z-blocked"]; ok {
				must(t, os.Remove(blocked))
			}
			switch kind {
			case "file", "owned replaced by file":
				must(t, os.WriteFile(blocked, []byte("user data"), 0o600))
			case "directory":
				mkdir(t, blocked)
			case "matching unowned link":
				must(t, os.Symlink(source, blocked))
			case "dangling unowned link":
				must(t, os.Symlink(filepath.Join(root, "missing"), blocked))
			default:
				must(t, os.Symlink(other, blocked))
			}
			before := readBytes(t, state)
			missingTarget := filepath.Join(root, "not-created")
			for _, dryRun := range []bool{false, true} {
				_, err := links.Sync(state, []string{target, missingTarget}, map[string]string{"a-good": source, "z-blocked": source}, dryRun)
				if err == nil || !strings.Contains(err.Error(), "collision") {
					t.Fatalf("dryRun=%v: error = %v; want collision", dryRun, err)
				}
				assertAbsent(t, filepath.Join(target, "a-good"))
				assertAbsent(t, missingTarget)
				assertLink(t, filepath.Join(target, "stale"), source)
				if string(readBytes(t, state)) != string(before) {
					t.Fatal("collision changed ownership")
				}
			}
		})
	}
}

func TestStaleChangedPathsArePreservedAndForgotten(t *testing.T) {
	for _, kind := range []string{"file", "directory", "different symlink", "equivalent destination text"} {
		t.Run(kind, func(t *testing.T) {
			root := tempRoot(t)
			source := mkdir(t, filepath.Join(root, "source"))
			other := mkdir(t, filepath.Join(root, "other"))
			target := filepath.Join(root, "target")
			state := filepath.Join(root, "state.json")
			path := filepath.Join(target, "skill")
			syncOK(t, state, []string{target}, map[string]string{"skill": source}, false)
			must(t, os.Remove(path))
			switch kind {
			case "file":
				must(t, os.WriteFile(path, []byte("preserve me"), 0o600))
			case "directory":
				mkdir(t, path)
				must(t, os.WriteFile(filepath.Join(path, "data"), []byte("preserve me"), 0o600))
			case "different symlink":
				must(t, os.Symlink(other, path))
			default:
				must(t, os.Symlink(source+string(filepath.Separator)+".", path))
			}
			before, err := os.Lstat(path)
			must(t, err)
			if got := syncOK(t, state, nil, nil, false); len(got) != 1 || !strings.Contains(got[0], "forget") {
				t.Fatalf("expected a forget action, got %v", got)
			}
			after, err := os.Lstat(path)
			must(t, err)
			if !os.SameFile(before, after) {
				t.Fatal("changed stale path was replaced")
			}
			if got := readOwnership(t, state); len(got) != 0 {
				t.Fatalf("changed path is still owned: %v", got)
			}
			if got := syncOK(t, state, nil, nil, false); len(got) != 0 {
				t.Fatalf("forget was not idempotent: %v", got)
			}
		})
	}
}

func TestMissingOwnedLinkIsRecreatedAndDanglingOwnedLinkIsRemoved(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	target := filepath.Join(root, "target")
	state := filepath.Join(root, "state.json")
	path := filepath.Join(target, "skill")
	desired := map[string]string{"skill": source}
	syncOK(t, state, []string{target}, desired, false)
	must(t, os.Remove(path))
	syncOK(t, state, []string{target}, desired, false)
	assertLink(t, path, source)
	must(t, os.Remove(source))
	syncOK(t, state, nil, nil, false)
	assertAbsent(t, path)
}

func TestRemovedMissingTargetIsForgottenWithoutRecreation(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	target := filepath.Join(root, "target")
	state := filepath.Join(root, "state.json")
	syncOK(t, state, []string{target}, map[string]string{"skill": source}, false)
	must(t, os.RemoveAll(target))
	syncOK(t, state, nil, nil, false)
	assertAbsent(t, target)
	if got := readOwnership(t, state); len(got) != 0 {
		t.Fatalf("missing target remains owned: %v", got)
	}
}

func TestDryRunAllowsGeneratedSourceWithoutWriting(t *testing.T) {
	root := tempRoot(t)
	source := filepath.Join(root, "generated", "router")
	target := filepath.Join(root, "agent", "skills")
	state := filepath.Join(root, "state", "links.json")
	desired := map[string]string{"router": source}
	preview := syncOK(t, state, []string{target}, desired, true)
	if len(preview) != 1 || !strings.Contains(preview[0], "router") {
		t.Fatalf("preview = %v", preview)
	}
	for _, path := range []string{filepath.Dir(source), filepath.Dir(target), filepath.Dir(state)} {
		assertAbsent(t, path)
	}
	if _, err := links.Sync(state, []string{target}, desired, false); err == nil {
		t.Fatal("non-dry-run accepted nonexistent source")
	}
	mkdir(t, source)
	actual := syncOK(t, state, []string{target}, desired, false)
	if !reflect.DeepEqual(preview, actual) {
		t.Fatalf("preview %v != actual %v", preview, actual)
	}
}

func TestDryRunDoesNotUpdateOrUnlinkExistingLinks(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	other := mkdir(t, filepath.Join(root, "other"))
	target := filepath.Join(root, "target")
	state := filepath.Join(root, "state.json")
	syncOK(t, state, []string{target}, map[string]string{"keep": source, "remove": source}, false)
	before := readBytes(t, state)
	desired := map[string]string{"keep": other}
	preview := syncOK(t, state, []string{target}, desired, true)
	assertLink(t, filepath.Join(target, "keep"), source)
	assertLink(t, filepath.Join(target, "remove"), source)
	if string(before) != string(readBytes(t, state)) {
		t.Fatal("dry-run changed ownership")
	}
	actual := syncOK(t, state, []string{target}, desired, false)
	if !reflect.DeepEqual(preview, actual) {
		t.Fatalf("preview %v != actual %v", preview, actual)
	}
}

func TestInvalidInputsDoNotWrite(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../escape", "a/b", `a\b`, "/absolute", "a:b", "a\x00b", "a\nb"} {
		t.Run("name="+name, func(t *testing.T) {
			root := tempRoot(t)
			source := mkdir(t, filepath.Join(root, "source"))
			state := filepath.Join(root, "state.json")
			target := filepath.Join(root, "target")
			if _, err := links.Sync(state, []string{target}, map[string]string{name: source}, false); err == nil {
				t.Fatal("invalid name accepted")
			}
			assertAbsent(t, state)
			assertAbsent(t, target)
		})
	}
	for _, kind := range []string{"relative target", "file target", "dangling target", "relative source", "file source", "missing source", "empty state"} {
		t.Run(kind, func(t *testing.T) {
			root := tempRoot(t)
			source := mkdir(t, filepath.Join(root, "source"))
			target := filepath.Join(root, "target")
			state := filepath.Join(root, "state.json")
			file := filepath.Join(root, "file")
			must(t, os.WriteFile(file, []byte("data"), 0o600))
			switch kind {
			case "relative target":
				target = "relative"
			case "file target":
				target = file
			case "dangling target":
				must(t, os.Symlink(filepath.Join(root, "missing"), target))
			case "relative source":
				source = "relative"
			case "file source":
				source = file
			case "missing source":
				source = filepath.Join(root, "missing")
			case "empty state":
				state = ""
			}
			if _, err := links.Sync(state, []string{target}, map[string]string{"skill": source}, false); err == nil {
				t.Fatal("invalid input accepted")
			}
			assertAbsent(t, filepath.Join(root, "state.json"))
		})
	}
}

func TestInvalidOwnershipDoesNotTouchLinks(t *testing.T) {
	for _, kind := range []string{"relative path", "parent traversal", "dot component", "relative destination", "bad version", "missing version", "null", "trailing JSON", "malformed", "unknown field"} {
		t.Run(kind, func(t *testing.T) {
			root := tempRoot(t)
			source := mkdir(t, filepath.Join(root, "source"))
			victim := filepath.Join(root, "victim")
			must(t, os.Symlink(source, victim))
			state := filepath.Join(root, "state.json")
			target := filepath.Join(root, "not-created")
			path, dest := victim, source
			version := 1
			switch kind {
			case "relative path":
				path = "victim"
			case "parent traversal":
				path = root + "/target/../victim"
			case "dot component":
				path = root + "/./victim"
			case "relative destination":
				dest = "source"
			case "bad version":
				version = 2
			}
			data, err := json.Marshal(map[string]any{"version": version, "links": map[string]string{path: dest}})
			must(t, err)
			switch kind {
			case "missing version":
				data = []byte(`{"links":{}}`)
			case "null":
				data = []byte(`null`)
			case "trailing JSON":
				data = append(data, []byte(` {}`)...)
			case "malformed":
				data = []byte(`{"version":1,"links":`)
			case "unknown field":
				data = []byte(`{"version":1,"links":{},"unexpected":true}`)
			}
			must(t, os.WriteFile(state, data, 0o600))
			if _, err := links.Sync(state, []string{target}, map[string]string{"skill": source}, false); err == nil {
				t.Fatal("invalid ownership accepted")
			}
			assertLink(t, victim, source)
			assertAbsent(t, target)
			if string(readBytes(t, state)) != string(data) {
				t.Fatal("invalid state was rewritten")
			}
		})
	}
}

func TestRedirectedRecordedParentIsRejected(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	parent := filepath.Join(root, "owned")
	state := filepath.Join(root, "state.json")
	syncOK(t, state, []string{parent}, map[string]string{"skill": source}, false)
	moved := filepath.Join(root, "moved")
	must(t, os.Rename(parent, moved))
	foreign := mkdir(t, filepath.Join(root, "foreign"))
	must(t, os.Symlink(source, filepath.Join(foreign, "skill")))
	must(t, os.Symlink(foreign, parent))
	if _, err := links.Sync(state, nil, nil, false); err == nil {
		t.Fatal("redirected recorded parent accepted")
	}
	assertLink(t, filepath.Join(moved, "skill"), source)
	assertLink(t, filepath.Join(foreign, "skill"), source)
}

func TestStateSymlinkIsNotFollowed(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	state := filepath.Join(root, "state.json")
	foreign := filepath.Join(root, "foreign.json")
	must(t, os.WriteFile(foreign, []byte(`{"version":1,"links":{}}`), 0o600))
	must(t, os.Symlink(foreign, state))
	target := filepath.Join(root, "target")
	if _, err := links.Sync(state, []string{target}, map[string]string{"skill": source}, false); err == nil {
		t.Fatal("symlink state file accepted")
	}
	assertAbsent(t, target)
	assertLink(t, state, foreign)
}

func TestOverlappingTargetsAndStateAreRejectedBeforeWrites(t *testing.T) {
	for _, stateOverlap := range []bool{false, true} {
		t.Run(map[bool]string{false: "targets", true: "state"}[stateOverlap], func(t *testing.T) {
			root := tempRoot(t)
			source := mkdir(t, filepath.Join(root, "source"))
			target := filepath.Join(root, "target")
			state := filepath.Join(root, "state.json")
			targets := []string{target, filepath.Join(target, "skill")}
			if stateOverlap {
				state = filepath.Join(target, "skill", "state.json")
				targets = []string{target}
			}
			if _, err := links.Sync(state, targets, map[string]string{"skill": source}, false); err == nil {
				t.Fatal("overlapping paths accepted")
			}
			assertAbsent(t, target)
			assertAbsent(t, state)
		})
	}
}

func TestPartialFailureRollsBackReplacementAndOwnership(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	other := mkdir(t, filepath.Join(root, "other"))
	a := filepath.Join(root, "a-target")
	z := mkdir(t, filepath.Join(root, "z-target"))
	state := filepath.Join(root, "state.json")
	syncOK(t, state, []string{a}, map[string]string{"skill": source}, false)
	before := readBytes(t, state)
	makeUnwritable(t, z)
	_, err := links.Sync(state, []string{a, z}, map[string]string{"skill": other}, false)
	if err == nil {
		t.Fatal("expected second target to fail")
	}
	assertLink(t, filepath.Join(a, "skill"), source)
	assertAbsent(t, filepath.Join(z, "skill"))
	if string(before) != string(readBytes(t, state)) {
		t.Fatal("failed sync changed ownership")
	}
	matches, err := filepath.Glob(filepath.Join(root, ".links-*"))
	must(t, err)
	if len(matches) != 0 {
		t.Fatalf("temporary state files leaked: %v", matches)
	}
	must(t, os.Chmod(z, 0o755))
	syncOK(t, state, []string{a, z}, map[string]string{"skill": other}, false)
	assertLink(t, filepath.Join(a, "skill"), other)
	assertLink(t, filepath.Join(z, "skill"), other)
}

func TestStateWriteFailureDoesNotCreateLinks(t *testing.T) {
	root := tempRoot(t)
	source := mkdir(t, filepath.Join(root, "source"))
	locked := mkdir(t, filepath.Join(root, "locked"))
	makeUnwritable(t, locked)
	target := filepath.Join(root, "target")
	if _, err := links.Sync(filepath.Join(locked, "state.json"), []string{target}, map[string]string{"skill": source}, false); err == nil {
		t.Fatal("expected state write failure")
	}
	assertAbsent(t, target)
}

func tempRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	return root
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	must(t, os.MkdirAll(path, 0o755))
	return path
}

func syncOK(t *testing.T, state string, targets []string, desired map[string]string, dryRun bool) []string {
	t.Helper()
	actions, err := links.Sync(state, targets, desired, dryRun)
	must(t, err)
	return actions
}

func assertLink(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.Readlink(path)
	must(t, err)
	if got != want {
		t.Fatalf("Readlink(%q) = %q; want %q", path, got, want)
	}
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%q should be absent; error = %v", path, err)
	}
}

func readBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return data
}

func readOwnership(t *testing.T, path string) map[string]string {
	t.Helper()
	var state struct {
		Version int               `json:"version"`
		Links   map[string]string `json:"links"`
	}
	must(t, json.Unmarshal(readBytes(t, path), &state))
	if state.Version != 1 || state.Links == nil {
		t.Fatalf("invalid state: %+v", state)
	}
	return state.Links
}

func makeUnwritable(t *testing.T, path string) {
	t.Helper()
	must(t, os.Chmod(path, 0o500))
	t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
	probe := filepath.Join(path, "permission-probe")
	f, err := os.Create(probe)
	if err == nil {
		f.Close()
		os.Remove(probe)
		t.Skip("filesystem/user does not enforce directory write permissions")
	}
	if !os.IsPermission(err) {
		t.Fatalf("permission probe: %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
