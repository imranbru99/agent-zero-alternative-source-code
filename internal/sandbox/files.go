// Package sandbox runs approved work for the runner program. The web server
// never imports it.
package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

// Modes of isolation, from the weakest to the strongest.
const (
	Folder    = "folder"    // a working folder only: no isolation
	Bwrap     = "bwrap"     // bubblewrap: own file system view, processes and network
	Container = "container" // a Docker or Podman container per command
)

// Config is chosen by the person who starts the runner.
type Config struct {
	Root      string           // parent of the project folders
	Map       map[int64]string // projects that use an existing folder
	Mode      string
	Engine    string // docker or podman
	Image     string
	Network   bool
	ReadOnly  []string // extra read-only paths for bwrap and container
	Search    string   // PATH of commands
	Seconds   int64    // upper limits, whatever the server asks for
	MaxOutput int64
	Procs     int64
	MemoryMB  int64
	FileMB    int64 // largest file a command may write
}

// Dirs of one project.
type Dirs struct{ Files, Home, Tmp string }

// Prepare creates the folders of a project.
func (c Config) Prepare(project int64) (Dirs, error) {
	if project <= 0 {
		return Dirs{}, errors.New("unknown project")
	}
	base := filepath.Join(c.Root, "p"+strconv.FormatInt(project, 10))
	d := Dirs{filepath.Join(base, "files"), filepath.Join(base, "home"), filepath.Join(base, "tmp")}
	if m := c.Map[project]; m != "" {
		d.Files = m
	}
	for _, p := range []string{base, d.Files, d.Home, d.Tmp} {
		if p != c.Map[project] {
			if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return d, err
			}
		}
		// a command could have replaced a folder with a link to another place
		if st, err := os.Lstat(p); err != nil || !st.IsDir() {
			return d, fmt.Errorf("%s is not a folder", p)
		}
	}
	return d, nil
}

// Apply writes and deletes files. Every path is resolved inside the project folder.
func (c Config) Apply(project int64, files []wire.File) error {
	d, err := c.Prepare(project)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(d.Files)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		p, err := wire.CleanPath(f.Path)
		if err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
		st, err := root.Lstat(p)
		switch {
		case err == nil && !st.Mode().IsRegular():
			return fmt.Errorf("%s is not a normal file", p)
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return err
		case f.Delete:
			if err == nil {
				if err := root.Remove(p); err != nil {
					return err
				}
			}
			continue
		}
		if int64(len(f.Content)) > wire.MaxText {
			return fmt.Errorf("%s is larger than %d KB", p, wire.MaxText>>10)
		}
		mode := fs.FileMode(0o644)
		if err == nil {
			mode = st.Mode().Perm()
		}
		if dir := path.Dir(p); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := root.WriteFile(p, []byte(f.Content), mode); err != nil {
			return err
		}
	}
	return nil
}

// Snapshot lists the project folder. Links, devices, skipped folders and files
// that usually hold secrets are left out.
func (c Config) Snapshot(project int64) (wire.Manifest, error) {
	m := wire.Manifest{Files: []wire.Seen{}}
	d, err := c.Prepare(project)
	if err != nil {
		return m, err
	}
	root, err := os.OpenRoot(d.Files)
	if err != nil {
		return m, err
	}
	defer root.Close()
	err = fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			m.Partial = true
			if e != nil && e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			if p != "." && wire.SkipDirs[e.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if cp, err := wire.CleanPath(p); !e.Type().IsRegular() || wire.Private(p) || err != nil || cp != p {
			return nil
		}
		if len(m.Files) >= wire.MaxFiles {
			m.Partial = true
			return fs.SkipAll
		}
		s, err := look(root, p)
		if err != nil {
			m.Partial = true
			return nil
		}
		m.Files = append(m.Files, s)
		return nil
	})
	return m, err
}

func look(root *os.Root, p string) (wire.Seen, error) {
	st, err := root.Lstat(p)
	if err != nil {
		return wire.Seen{}, err
	}
	s := wire.Seen{Path: p, Size: st.Size()}
	if st.Size() > wire.MaxText {
		s.Hash = fmt.Sprintf("%d:%d", st.Size(), st.ModTime().UnixNano())
		return s, nil
	}
	b, err := read(root, p)
	if err != nil {
		return s, err
	}
	h := sha256.Sum256(b)
	s.Hash, s.Size, s.Text = hex.EncodeToString(h[:]), int64(len(b)), utf8.Valid(b) && !strings.ContainsRune(string(b), 0)
	return s, nil
}

func read(root *os.Root, p string) ([]byte, error) {
	f, err := root.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, wire.MaxText))
}

// Read returns the text of one listed file.
func (c Config) Read(project int64, p string) (string, error) {
	d, err := c.Prepare(project)
	if err != nil {
		return "", err
	}
	if p, err = wire.CleanPath(p); err != nil {
		return "", err
	}
	if wire.Private(p) {
		return "", errors.New("this file stays on the runner")
	}
	root, err := os.OpenRoot(d.Files)
	if err != nil {
		return "", err
	}
	defer root.Close()
	st, err := root.Lstat(p)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("not a normal file")
	}
	b, err := read(root, p)
	return string(b), err
}
