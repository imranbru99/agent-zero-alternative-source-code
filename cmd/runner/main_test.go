package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/sandbox"
)

func TestSetup(t *testing.T) {
	root := t.TempDir()
	kf := filepath.Join(root, "key")
	if err := os.WriteFile(kf, []byte("hr_abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	try := func(server, key, dir, mode string, accept bool, maps ...string) string {
		_, err := setup(&sandbox.Config{Mode: mode}, server, key, dir, maps, accept)
		if err != nil {
			return err.Error()
		}
		return ""
	}
	if e := try("http://127.0.0.1:8080", kf, root, "bwrap", false, "3="+root); e != "" {
		t.Fatal(e)
	}
	for name, e := range map[string]string{
		"https":     try("http://example.com", kf, root, "bwrap", false),
		"key":       try("https://example.com", "", root, "bwrap", false),
		"isolation": try("https://example.com", kf, root, "folder", false),
		"choose":    try("https://example.com", kf, root, "", false),
		"wide":      try("https://example.com", kf, home, "bwrap", false),
		"too wide":  try("https://example.com", kf, "/", "bwrap", false),
		"-map":      try("https://example.com", kf, root, "bwrap", false, "x=/tmp"),
		"-root":     try("https://example.com", kf, "", "bwrap", false),
	} {
		if !strings.Contains(e, name) {
			t.Errorf("%s: %q", name, e)
		}
	}
}
