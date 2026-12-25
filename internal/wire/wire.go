// Package wire holds the messages between the server and a runner, and the
// rules for file names that both sides apply.
package wire

import (
	"errors"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits that both sides know.
const (
	MaxText  = 256 << 10 // largest file whose text is stored on the server
	MaxFiles = 2000      // files listed per project
)

// Hello introduces a runner after it starts.
type Hello struct {
	Mode    string `json:"mode"`
	Host    string `json:"host"`
	Version string `json:"version"`
	Network bool   `json:"network"`
}

// Welcome answers a Hello. The token identifies this start of the runner.
type Welcome struct {
	Instance string `json:"instance"`
	Name     string `json:"name"`
}

// File is a file to write or delete.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

// Op is one approved piece of work.
type Op struct {
	ID        int64             `json:"id"`
	Project   int64             `json:"project"`
	Kind      string            `json:"kind"` // exec, write, scan
	Command   string            `json:"command,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
	Files     []File            `json:"files,omitempty"`
	Seconds   int64             `json:"seconds,omitempty"`
	MaxOutput int64             `json:"max_output,omitempty"`
}

// Chunk carries new output. Offset is the number of bytes sent before.
type Chunk struct {
	Offset int64  `json:"offset"`
	Text   string `json:"text"`
}

// Seen describes one file found in the project folder.
type Seen struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Hash string `json:"hash"`
	Text bool   `json:"text"` // the content can be stored
}

// Manifest lists a project folder. Partial means that files were left out,
// so a missing entry does not prove that a file was deleted.
type Manifest struct {
	Files   []Seen `json:"files"`
	Partial bool   `json:"partial"`
}

// Done is the outcome of an Op.
type Done struct {
	Exit      int    `json:"exit"`
	Millis    int64  `json:"millis"`
	Dropped   int64  `json:"dropped"` // output bytes above the limit
	TimedOut  bool   `json:"timed_out"`
	Stopped   bool   `json:"stopped"`
	TooMany   bool   `json:"too_many"` // process limit reached
	Error     string `json:"error,omitempty"`
	Leftovers int    `json:"leftovers"` // background processes that were ended
}

// SkipDirs are folders that are never listed and never written by file work.
var SkipDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true, "venv": true, "__pycache__": true, ".cache": true}

// Private reports whether a file name usually holds secrets. Such files stay on the runner.
func Private(p string) bool {
	b := strings.ToLower(path.Base(p))
	return b == ".env" || strings.HasPrefix(b, ".env.") && b != ".env.example" || strings.HasPrefix(b, "id_rsa") || strings.HasPrefix(b, "id_ed25519") || strings.HasPrefix(b, "id_ecdsa") ||
		strings.HasSuffix(b, ".pem") || strings.HasSuffix(b, ".key") || strings.HasSuffix(b, ".p12") || strings.HasSuffix(b, ".pfx") || b == ".netrc" || b == ".npmrc" || b == ".pypirc" || b == "credentials"
}

// CleanPath returns a safe path relative to the project folder.
func CleanPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	switch {
	case p == "" || len(p) > 300 || !utf8.ValidString(p):
		return "", errors.New("use a file name of up to 300 characters")
	case strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.Contains(p, `\`):
		return "", errors.New("use a path inside the project, with forward slashes")
	}
	for _, r := range p {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return "", errors.New("the file name has an invisible character")
		}
	}
	for _, s := range strings.Split(p, "/") {
		if s == ".." {
			return "", errors.New("the path leaves the project folder")
		}
		if SkipDirs[s] {
			return "", errors.New("the folder " + s + " cannot be changed as a file")
		}
	}
	p = path.Clean(p)
	if p == "." {
		return "", errors.New("name a file, not the folder")
	}
	return p, nil
}
