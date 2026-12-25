package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

const (
	online   = 45 // seconds without a sign of life before a runner counts as offline
	lostWork = 90 // seconds before running work of a silent runner is given up
)

// runnerRoutes is the side that runner programs talk to. They connect with their own key,
// see only projects assigned to them, and get only work that was approved.
func (s *service) runnerRoutes() {
	h := func(pattern string, fresh bool, fn func(w http.ResponseWriter, r *http.Request, k Row) error) {
		s.a.Mux.HandleFunc("POST /runner/v1/"+pattern, func(w http.ResponseWriter, r *http.Request) {
			key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			k := s.runnerKey(key)
			if k == nil {
				http.Error(w, "unknown or revoked key", 401)
				return
			}
			if !fresh && k.S("instance") != r.Header.Get("X-Runner-Instance") {
				http.Error(w, "another runner uses this key", 409)
				return
			}
			_, _ = s.a.DB.Run("UPDATE runners SET last_seen=? WHERE id=?", platform.Now(), k.I("runner_id"))
			if err := fn(w, r, k); err != nil {
				code := 500
				var ue platform.UserError
				if errors.Is(err, errGone) {
					code = 409
				} else if errors.As(err, &ue) {
					code = 422
				}
				http.Error(w, err.Error(), code)
			}
		})
	}
	reply := func(w http.ResponseWriter, v any) error {
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(v)
	}
	read := func(r *http.Request, v any) error {
		if json.NewDecoder(r.Body).Decode(v) != nil {
			return platform.UserError("unreadable message")
		}
		return nil
	}
	h("hello", true, func(w http.ResponseWriter, r *http.Request, k Row) error {
		var in wire.Hello
		if err := read(r, &in); err != nil {
			return err
		}
		if in.Mode != "container" && in.Mode != "bwrap" && in.Mode != "folder" {
			return platform.UserError("unknown mode")
		}
		inst := platform.Token(12)
		s.mu.Lock()
		defer s.mu.Unlock()
		_, _ = s.a.DB.Run("UPDATE runner_keys SET instance=? WHERE id=?", inst, k.I("id"))
		_, _ = s.a.DB.Run("UPDATE runners SET mode=?,host=?,network=? WHERE id=?", in.Mode, platform.Trunc(80, visible(in.Host)), map[bool]int{true: 1}[in.Network], k.I("runner_id"))
		s.giveUp("runner_id=?", k.I("runner_id"), "the runner was started again")
		ru, _ := s.a.DB.One("SELECT name FROM runners WHERE id=?", k.I("runner_id"))
		s.changed(k.I("workspace_id"), 0, 0)
		return reply(w, wire.Welcome{Instance: inst, Name: ru.S("name")})
	})
	h("poll", false, func(w http.ResponseWriter, r *http.Request, k Row) error {
		for end := time.Now().Add(20 * time.Second); ; {
			o := s.nextOp(k)
			if o != nil {
				return reply(w, o)
			}
			select {
			case <-r.Context().Done():
				return nil
			case <-time.After(250 * time.Millisecond):
			}
			// the key may be revoked, or another runner may take over, while this one waits
			if now, _ := s.a.DB.One("SELECT instance FROM runner_keys WHERE id=? AND revoked_at=0", k.I("id")); now == nil || now.S("instance") != k.S("instance") {
				http.Error(w, "revoked", map[bool]int{true: 401, false: 409}[now == nil])
				return nil
			}
			if time.Now().After(end) {
				w.WriteHeader(204)
				return nil
			}
		}
	})
	op := func(r *http.Request, k Row) (Row, error) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		o, err := s.a.DB.One("UPDATE ops SET beat=? WHERE id=? AND runner_id=? AND workspace_id=? AND status='running' RETURNING *", platform.Now(), id, k.I("runner_id"), k.I("workspace_id"))
		if err == nil && o == nil {
			err = errGone
		}
		return o, err
	}
	h("ops/{id}/output", false, func(w http.ResponseWriter, r *http.Request, k Row) error {
		o, err := op(r, k)
		if err != nil {
			return err
		}
		var in wire.Chunk
		if err := read(r, &in); err != nil {
			return err
		}
		if in.Text != "" {
			// the offset makes a repeated report harmless
			n, err := s.a.DB.Changed("UPDATE ops SET output=output||?1 WHERE id=?2 AND status='running' AND length(CAST(output AS BLOB))=?3 AND ?3+length(CAST(?1 AS BLOB))<=?4", in.Text, o.I("id"), in.Offset, maxStored)
			if err != nil {
				return err
			}
			if n > 0 {
				s.a.Hub.Publish("ws:"+o.S("workspace_id"), "out", Row{"op": o.I("id"), "job": o.I("job_id"), "text": screen(in.Text)})
			}
		}
		return reply(w, Row{"stop": o.B("stop")})
	})
	h("ops/{id}/files", false, func(w http.ResponseWriter, r *http.Request, k Row) error {
		o, err := op(r, k)
		if err != nil {
			return err
		}
		var in wire.Manifest
		if err := read(r, &in); err != nil {
			return err
		}
		need, err := s.manifest(o, in)
		if err != nil {
			return err
		}
		return reply(w, Row{"need": need})
	})
	h("ops/{id}/file", false, func(w http.ResponseWriter, r *http.Request, k Row) error {
		o, err := op(r, k)
		if err != nil {
			return err
		}
		var in wire.File
		if err := read(r, &in); err != nil {
			return err
		}
		if err := s.store(o, in); err != nil {
			return err
		}
		return reply(w, Row{})
	})
	h("ops/{id}/done", false, func(w http.ResponseWriter, r *http.Request, k Row) error {
		o, err := op(r, k)
		if err != nil {
			return err
		}
		var in wire.Done
		if err := read(r, &in); err != nil {
			return err
		}
		s.mu.Lock()
		s.finish(o, in)
		s.mu.Unlock()
		return reply(w, Row{})
	})
}

var errGone = errors.New("this work is no longer wanted")

func (s *service) runnerKey(key string) Row {
	if !strings.HasPrefix(key, "hr_") {
		return nil
	}
	k, _ := s.a.DB.One("SELECT k.* FROM runner_keys k JOIN workspaces w ON w.id=k.workspace_id JOIN runners r ON r.id=k.runner_id WHERE k.hash=? AND k.revoked_at=0 AND w.status='active'", platform.Hash(key))
	return k
}

// nextOp hands the oldest approved work of the projects of a runner to it. Work of a paused
// job waits, except what a person runs by hand. One runner does one thing at a time.
func (s *service) nextOp(k Row) *wire.Op {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := platform.Now()
	o, _ := s.a.DB.One(`UPDATE ops SET status='running',runner_id=?1,started_at=?2,beat=?2 WHERE status='queued' AND id=(
		SELECT o.id FROM ops o JOIN projects p ON p.id=o.project_id AND p.workspace_id=o.workspace_id LEFT JOIN jobs j ON j.id=o.job_id
		WHERE o.status='queued' AND o.workspace_id=?3 AND p.runner_id=?1 AND (o.agent_id=0 OR j.status='running')
		AND NOT EXISTS(SELECT 1 FROM ops x WHERE x.runner_id=?1 AND x.status='running') ORDER BY o.id LIMIT 1) RETURNING *`, k.I("runner_id"), now, k.I("workspace_id"))
	if o == nil {
		return nil
	}
	p, _ := s.a.DB.One("SELECT * FROM projects WHERE id=?", o.I("project_id"))
	w := &wire.Op{ID: o.I("id"), Project: o.I("project_id"), Kind: o.S("kind"), Command: o.S("command"), Seconds: max(1, p.I("seconds")), MaxOutput: min(maxStored, max(1, p.I("output_kb"))<<10)}
	if o.S("params") != "" {
		_ = json.Unmarshal([]byte(o.S("params")), &w.Params)
	}
	if o.S("files") != "" {
		_ = json.Unmarshal([]byte(o.S("files")), &w.Files)
	}
	s.changed(o.I("workspace_id"), o.I("job_id"), o.I("project_id"))
	return w
}

// giveUp closes running work that will not be reported any more. The caller holds s.mu.
func (s *service) giveUp(where string, arg any, why string) {
	os, _ := s.a.DB.All("SELECT * FROM ops WHERE status='running' AND "+where, arg)
	for _, o := range os {
		s.finish(o, wire.Done{Exit: -1, Stopped: o.B("stop"), Error: why + ", so the outcome is unknown", Millis: (platform.Now() - o.I("started_at")) * 1000})
	}
}

// reap closes the work of runners that went silent.
func (s *service) reap() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.giveUp("beat<?", platform.Now()-lostWork, "the runner went silent")
}

// revoke ends every key of a runner. Its running work ends when the runner reports next.
func (s *service) revoke(ws, runner int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.a.DB.Run("UPDATE runner_keys SET revoked_at=? WHERE runner_id=? AND workspace_id=? AND revoked_at=0", platform.Now(), runner, ws); err != nil {
		return err
	}
	s.giveUp("runner_id=?", runner, "the key of the runner was revoked")
	_, err := s.a.DB.Run("UPDATE runners SET last_seen=0 WHERE id=? AND workspace_id=?", runner, ws)
	s.changed(ws, 0, 0)
	return err
}
