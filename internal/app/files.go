package app

import (
	"fmt"
	"strings"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

// current lists the newest version of every file that exists. until limits it to an
// earlier state: only versions with a smaller id count.
func (s *service) current(project, until int64, content bool) ([]Row, error) {
	cols := "v.id,v.name,v.hash,v.size,v.stored,v.op_id,v.created_at"
	if content {
		cols += ",v.content"
	}
	if until <= 0 {
		until = 1 << 62
	}
	return s.a.DB.All("SELECT "+cols+" FROM versions v JOIN(SELECT MAX(id) m FROM versions WHERE project_id=? AND id<? GROUP BY name) x ON x.m=v.id WHERE v.deleted=0 ORDER BY v.name", project, until)
}

// file returns the newest version of one file, or nil.
func (s *service) file(project int64, name string) Row {
	v, _ := s.a.DB.One("SELECT * FROM versions WHERE project_id=? AND name=? ORDER BY id DESC LIMIT 1", project, name)
	if v == nil || v.B("deleted") {
		return nil
	}
	return v
}

// manifest compares the folder on the runner with the stored versions. It records
// what was deleted or cannot be stored, and returns the files whose text is needed.
func (s *service) manifest(o Row, m wire.Manifest) ([]string, error) {
	if len(m.Files) > wire.MaxFiles {
		return nil, platform.UserError("too many files")
	}
	have, err := s.current(o.I("project_id"), 0, false)
	if err != nil {
		return nil, err
	}
	old := map[string]Row{}
	for _, v := range have {
		old[v.S("name")] = v
	}
	need := []string{}
	for _, f := range m.Files {
		p, err := wire.CleanPath(f.Path)
		if err != nil || p != f.Path || wire.Private(p) || len(f.Hash) > 128 {
			continue
		}
		v := old[p]
		delete(old, p)
		if v != nil && v.S("hash") == f.Hash {
			continue
		}
		if f.Text && f.Size <= wire.MaxText {
			need = append(need, p)
			continue
		}
		if err := s.addVersion(o, Row{"name": p, "hash": f.Hash, "size": max(f.Size, 0)}); err != nil {
			return nil, err
		}
	}
	if !m.Partial {
		for name := range old {
			if err := s.addVersion(o, Row{"name": name, "hash": "", "deleted": 1}); err != nil {
				return nil, err
			}
		}
	}
	return need, nil
}

// store keeps the text of a changed file.
func (s *service) store(o Row, f wire.File) error {
	p, err := wire.CleanPath(f.Path)
	if err != nil || p != f.Path || wire.Private(p) || len(f.Content) > wire.MaxText {
		return platform.UserError("this file cannot be stored")
	}
	h := platform.Hash(f.Content)
	if v := s.file(o.I("project_id"), p); v != nil && v.S("hash") == h {
		return nil // the same report arrived twice
	}
	return s.addVersion(o, Row{"name": p, "hash": h, "size": len(f.Content), "stored": 1, "content": f.Content})
}

func (s *service) addVersion(o Row, v Row) error {
	v["workspace_id"], v["project_id"], v["op_id"], v["created_at"] = o.I("workspace_id"), o.I("project_id"), o.I("id"), platform.Now()
	if s.a.DB.Int("SELECT COUNT(*) FROM versions WHERE project_id=? AND name=?", o.I("project_id"), v.S("name")) == 0 {
		v["oldest"] = 1 // proves that nothing came before
	}
	if _, err := s.a.DB.Insert("versions", v); err != nil {
		return err
	}
	// keep the 50 newest versions of a file
	_, err := s.a.DB.Run("DELETE FROM versions WHERE project_id=?1 AND name=?2 AND id<(SELECT MIN(id) FROM(SELECT id FROM versions WHERE project_id=?1 AND name=?2 ORDER BY id DESC LIMIT 50))", o.I("project_id"), v.S("name"))
	return err
}

// fileOp adds approved file work for a person.
func (s *service) fileOp(ws, user int64, project Row, title string, files []wire.File) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := Row{"workspace_id": ws, "project_id": project.I("id"), "user_id": user, "kind": "write", "title": title, "files": toJSON(files), "status": "queued", "approved_by": user}
	id, err := s.addOp(o)
	s.changed(ws, 0, project.I("id"))
	return id, err
}

// scan asks the runner to list the project folder.
func (s *service) scan(ws, user, project int64) {
	if s.a.DB.Int("SELECT COUNT(*) FROM ops WHERE project_id=? AND kind='scan' AND status='queued'", project) == 0 {
		_, _ = s.addOp(Row{"workspace_id": ws, "project_id": project, "user_id": user, "kind": "scan", "title": "Read the project folder", "status": "queued"})
	}
}

// restorePlan returns the file work that brings a project back to the state before a version.
// Files whose earlier text was not stored are named in skipped.
func (s *service) restorePlan(project, before int64) (plan []wire.File, skipped []string, err error) {
	then, err := s.current(project, before, true)
	if err != nil {
		return nil, nil, err
	}
	now, err := s.current(project, 0, false)
	if err != nil {
		return nil, nil, err
	}
	have := map[string]string{}
	for _, v := range now {
		have[v.S("name")] = v.S("hash")
	}
	for _, v := range then {
		n := v.S("name")
		h, ok := have[n]
		delete(have, n)
		if ok && h == v.S("hash") {
			continue
		}
		if !v.B("stored") {
			skipped = append(skipped, n)
			continue
		}
		plan = append(plan, wire.File{Path: n, Content: v.S("content")})
	}
	for _, v := range now {
		n := v.S("name")
		if _, extra := have[n]; !extra {
			continue
		}
		// Deleting needs two proofs: the file can be brought back, and it did not exist at that
		// time. Without the oldest version, the record may simply no longer reach back that far.
		if !v.B("stored") || s.a.DB.Int("SELECT COUNT(*) FROM versions WHERE project_id=?1 AND name=?2 AND (oldest=1 OR id<?3)", project, n, before) == 0 {
			skipped = append(skipped, n)
			continue
		}
		plan = append(plan, wire.File{Path: n, Delete: true})
	}
	return plan, skipped, nil
}

// changes returns the comparison of every file that an operation changed.
func (s *service) changes(ws, op int64) ([]Row, error) {
	vs, err := s.a.DB.All("SELECT * FROM versions WHERE workspace_id=? AND op_id=? ORDER BY name,id LIMIT 200", ws, op)
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		s.withDiff(v)
	}
	return vs, nil
}

// withDiff adds the comparison with the version before.
func (s *service) withDiff(v Row) {
	prev, _ := s.a.DB.One("SELECT * FROM versions WHERE project_id=? AND name=? AND id<? ORDER BY id DESC LIMIT 1", v.I("project_id"), v.S("name"), v.I("id"))
	before, comparable := "", v.B("stored") || v.B("deleted")
	v["Word"] = "changed"
	switch {
	case v.B("deleted"):
		v["Word"] = "deleted"
	case prev == nil || prev.B("deleted"):
		v["Word"] = "new"
	}
	if prev != nil && !prev.B("deleted") {
		before = prev.S("content")
		comparable = comparable && prev.B("stored")
	}
	v["Prev"] = prev
	if comparable {
		v["Diff"] = compare(before, v.S("content"))
	} else {
		v["Plain"] = fmt.Sprintf("The text is not stored (%s bytes, or not a text file).", platform.Big(v.I("size")))
	}
}

// listing is the file list as an agent sees it.
func (s *service) listing(project int64) string {
	fs, err := s.current(project, 0, false)
	if err != nil || len(fs) == 0 {
		return "The project folder is empty."
	}
	var b strings.Builder
	for i, f := range fs {
		if i == 400 {
			fmt.Fprintf(&b, "and %d more\n", len(fs)-i)
			break
		}
		fmt.Fprintf(&b, "%s (%d bytes)\n", f.S("name"), f.I("size"))
	}
	return b.String()
}
