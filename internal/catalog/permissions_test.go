package catalog

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestScanUnreadableEntriesWarnButUnreadableRootFails(t *testing.T) {
	root := t.TempDir()
	lockedFile := fixtureSkill(t, root, "unreadable-file", "unreadable")
	lockedDir := filepath.Join(root, "unreadable-directory")
	fixtureSkill(t, lockedDir, "child", "unreachable")
	fixtureSkill(t, root, "valid", "valid")
	if err := os.Chmod(lockedFile, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedFile, 0o644) })
	if err := os.Chmod(lockedDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })
	if _, err := os.ReadFile(lockedFile); err == nil {
		t.Skip("current user can read permission-restricted fixtures")
	}
	skills, warnings, err := Scan(root, nil)
	if err != nil || len(warnings) != 2 || !reflect.DeepEqual(skillNames(skills), []string{"valid"}) {
		t.Fatalf("skills=%v warnings=%v err=%v", skills, warnings, err)
	}
	if _, _, err := Scan(lockedDir, nil); err == nil {
		t.Fatal("an unreadable root should be fatal")
	}
}
