package platform

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Deleted text must not stay readable in the free parts of the database file.
func TestDeletedTextIsOverwritten(t *testing.T) {
	dir := t.TempDir()
	d, err := OpenDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	const word = "zebrafinchword"
	for _, q := range []string{
		"CREATE TABLE notes(id INTEGER PRIMARY KEY, text TEXT)",
		"INSERT INTO notes(text) VALUES('" + strings.Repeat(word+" ", 2000) + "'),('stays')",
		"PRAGMA wal_checkpoint(TRUNCATE)",
		"DELETE FROM notes WHERE id=1",
		"PRAGMA wal_checkpoint(TRUNCATE)",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "app.db"))
	if err != nil || bytes.Contains(b, []byte(word)) || !bytes.Contains(b, []byte("stays")) {
		t.Error("the deleted text is still in the file", err)
	}
	_ = d.Close()
}
