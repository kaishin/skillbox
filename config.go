package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kaishin/skillbox/internal/catalog"
	"github.com/pelletier/go-toml/v2"
)

type config struct {
	Targets []string `toml:"targets"`
	Library string   `toml:"library"`
}

type pins struct {
	Names []string `toml:"pins"`
}
type metadata struct {
	Skills map[string]catalog.Meta `toml:"skills"`
}

type box struct {
	config
	pins
	metadata
	dir, data string
}

func readConfig(path string, into any) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if _, e := os.Lstat(path); os.IsNotExist(e) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if err := toml.NewDecoder(bytes.NewReader(b)).DisallowUnknownFields().Decode(into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func openBox(home string) (*box, error) {
	b := &box{dir: filepath.Join(home, ".config/skillbox"), data: filepath.Join(home, ".local/share/skillbox")}
	b.Library = filepath.Join(b.data, "skills")
	b.Targets = []string{"~/.agents/skills", "~/.claude/skills"}
	for _, f := range []struct {
		name string
		v    any
	}{{"config", &b.config}, {"pins", &b.pins}, {"catalog", &b.metadata}} {
		if err := readConfig(filepath.Join(b.dir, f.name+".toml"), f.v); err != nil {
			return nil, err
		}
	}
	if len(b.Targets) == 0 {
		return nil, fmt.Errorf("configure at least one target")
	}
	expand := func(s string) (string, error) {
		if strings.HasPrefix(s, "~/") {
			s = filepath.Join(home, s[2:])
		}
		if !filepath.IsAbs(s) || filepath.Clean(s) == "/" {
			return "", fmt.Errorf("expected an absolute directory or ~/ path, got %q", s)
		}
		return filepath.Clean(s), nil
	}
	var err error
	if b.Library, err = expand(b.Library); err != nil {
		return nil, err
	}
	for i, t := range b.Targets {
		if b.Targets[i], err = expand(t); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// Resolve the file, not just its parent: dotfile managers commonly link
// individual config files back to a checkout. Rename inside that checkout.
func save(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() && filepath.Base(path) != "pins.toml" && filepath.Base(path) != "registry.json" {
			return fmt.Errorf("refusing to overwrite %s", path)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		if target, err := os.Stat(resolved); err != nil || !target.Mode().IsRegular() {
			return fmt.Errorf("expected regular file at %s", resolved)
		}
		path = resolved
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".skillbox-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Resolve aliases even when the last part of the target does not exist yet.
func physical(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if !os.IsNotExist(err) || filepath.Dir(path) == path {
		return real, err
	}
	parent, err := physical(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func (b *box) checkTargets() error {
	library, err := physical(b.Library)
	if err != nil {
		return err
	}
	for _, target := range b.Targets {
		t, err := physical(target)
		if err != nil {
			return err
		}
		if strings.HasPrefix(t+"/", library+"/") || strings.HasPrefix(library+"/", t+"/") {
			return fmt.Errorf("target %s overlaps library %s", target, b.Library)
		}
	}
	return nil
}

// Serialize local writers, including the read-modify-write of the pin list.
func lock(home string) (*os.File, error) {
	dir := filepath.Join(home, ".local/share/skillbox")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
