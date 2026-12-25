package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/agent"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
	"github.com/imranbru99/agent-zero-alternative-source-code/web"
)

func TestRules(t *testing.T) {
	rules, err := parseRules("# comment\nls *\n git   status \ncat notes.txt\ninstrument:count\ngo test ./...")
	if err != nil || len(rules) != 5 {
		t.Fatal(rules, err)
	}
	yes := []string{"ls", "ls -la src", "git status", "cat notes.txt", "go test ./...", "ls a=b"}
	no := []string{"lsof", "ls; rm x", "ls && id", "ls | sh", "ls $(id)", "ls `id`", "ls > x", "ls\nid", "ls ../..", "ls /etc", "ls --dir=/etc", "ls --dir=../x", "ls ..", "ls a/../../b", "git status -s", "git  status", "cat notes.txt x", "X=1 ls", "PATH=. ls", "ls 'a'", `ls "a"`, "ls *", "ls ~", "ls\t-l", " ls", "ls ", "ls \u00a0x", "instrument:count", "ls {a,b}", "ls a&", "ls #x", "ls \\x"}
	for _, c := range yes {
		if _, ok := allowedBy(c, rules); !ok {
			t.Errorf("%q should pass", c)
		}
	}
	for _, c := range no {
		if r, ok := allowedBy(c, rules); ok {
			t.Errorf("%q passed by %q", c, r)
		}
	}
	for _, r := range []string{"*", "sh *", "/bin/bash -c *", "python3 *", "env *", "sudo ls *", "find . *", "ls; id", "l*", "ls * x", "instrument:Bad Name", "docker run *", "$X"} {
		if _, err := parseRules(r); err == nil {
			t.Errorf("rule %q accepted", r)
		}
	}
}

func TestScreen(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[31mred\x1b[0m":                    "red",
		"10%\r50%\r100%\ndone":                  "100%\ndone",
		"a\r\nb":                                "a\nb",
		"\x1b]0;title\x07x":                     "x",
		"\x1b]8;;http://evil\x1b\\link":         "link",
		"safe\u202eelif":                        "safe⟨U+202E⟩elif",
		"a\x00b\x07":                            "a⟨U+0000⟩b⟨U+0007⟩",
		"zero\u200bwidth":                       "zero⟨U+200B⟩width",
		"<script>alert(1)</script>":             "<script>alert(1)</script>",
		"\x1b[2J\x1b[1;1H\x1b[?25lwiped\x1b(B!": "wiped!",
	} {
		if got := screen(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestParamsAndRunbooks(t *testing.T) {
	ps, err := parseParams("FILE: the file\nCOUNT=10: how many\nTAG?: a tag")
	if err != nil || len(ps) != 3 || ps[0].Optional || ps[1].Default != "10" || !ps[1].Optional || !ps[2].Optional {
		t.Fatalf("%+v %v", ps, err)
	}
	if v, err := values(ps, map[string]string{"FILE": "a; rm -rf /"}); err != nil || v["P_FILE"] != "a; rm -rf /" || v["P_COUNT"] != "10" {
		t.Fatal(v, err)
	}
	for _, g := range []map[string]string{{}, {"FILE": "a", "PATH": "/x"}, {"FILE": "a\x00"}} {
		if _, err := values(ps, g); err == nil {
			t.Errorf("accepted %v", g)
		}
	}
	if _, err := parseParams("lower: no"); err == nil {
		t.Error("accepted a lower-case name")
	}
	st, err := parseRunbook("First\n$ ls -la\n\n! count FILE=a.txt\nLast\n$ id")
	if err != nil || len(st) != 3 || st[0].Title != "First" || st[1].Instrument != "count" || st[1].Title != "" || st[1].Values["FILE"] != "a.txt" || st[2].Title != "Last" {
		t.Fatalf("%+v %v", st, err)
	}
	for _, x := range []string{"", "only a title", "$", "! Bad"} {
		if _, err := parseRunbook(x); err == nil {
			t.Errorf("accepted %q", x)
		}
	}
}

func TestCompare(t *testing.T) {
	d := compare("a\nb\nc\nd\ne\nf\ng\nh\n", "a\nb\nc\nd\nE\nf\ng\nh\ni\n")
	s := ""
	for _, l := range d {
		s += l.Kind + l.Text + "|"
	}
	if s != "…| b| c| d|-e|+E| f| g| h|+i|" {
		t.Fatal(s)
	}
	if compare("x\n", "x\n") != nil || len(compare("", "a\nb")) != 2 {
		t.Fatal("wrong result for equal or empty texts")
	}
}

// The web server must have no way to start a program.
func TestServerHasNoExec(t *testing.T) {
	for _, dir := range []string{"../app", "../platform", "../agent", "../wire", "../.."} {
		fs, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		if len(fs) == 0 {
			t.Fatal("nothing found in ", dir)
		}
		for _, f := range fs {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{`"os/` + `exec"`, "internal/" + "sandbox\"", "syscall." + "Exec", "os.Start" + "Process", "syscall.Fork" + "Exec"} {
				if strings.Contains(string(b), bad) {
					t.Errorf("%s uses %s", f, bad)
				}
			}
		}
	}
}

// fake answers like a language model with prepared replies.
type fake struct {
	mu      sync.Mutex
	replies map[string][]any // by a word in the first message to the agent
	seen    []string
	slow    chan struct{}
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var in struct{ Messages []agent.Message }
	_ = json.Unmarshal(b, &in)
	f.mu.Lock()
	f.seen = append(f.seen, string(b))
	var reply any = "nothing prepared"
	for k, rs := range f.replies {
		if strings.Contains(in.Messages[1].Content, k) && len(rs) > 0 {
			reply, f.replies[k] = rs[0], rs[1:]
		}
	}
	slow := f.slow
	f.mu.Unlock()
	if slow != nil {
		select {
		case <-slow:
		case <-r.Context().Done():
			return
		}
	}
	switch x := reply.(type) {
	case int:
		http.Error(w, "model is down", x)
	case string:
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}],"usage":{"total_tokens":10}}`, toJSON(x))
	case []call:
		cs := []any{}
		for _, c := range x {
			cs = append(cs, map[string]any{"id": "same", "type": "function", "function": map[string]any{"name": c.name, "arguments": toJSON(c.args)}})
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"","tool_calls":%s}}],"usage":{"total_tokens":10}}`, toJSON(cs))
	}
}

type call struct {
	name string
	args map[string]any
}

type world struct {
	*testing.T
	s           *service
	ws, user    int64
	project     Row
	runner, key int64
}

func setup(t *testing.T, f *fake) *world {
	t.Helper()
	retryPause = time.Millisecond
	cfg := platform.Config{DataDir: t.TempDir(), Secret: "test", BaseURL: "http://test"}
	if f != nil {
		srv := httptest.NewServer(f)
		t.Cleanup(srv.Close)
		cfg.LLMBase, cfg.LLMModel = srv.URL, "test-model"
	}
	a, err := platform.New(cfg, Brand, web.FS)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newService(a)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); s.think(ctx) }()
	}
	t.Cleanup(func() { cancel(); wg.Wait(); _ = a.DB.Close() })
	u, _ := a.CreateUser("A", "a@test.dev", "password-1", "user")
	ws, err := a.CreateWorkspace("W", u)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{T: t, s: s, ws: ws, user: u}
	w.runner, _ = a.DB.Insert("runners", Row{"workspace_id": ws, "name": "r", "created_at": 1})
	_, _ = a.DB.Run("UPDATE projects SET runner_id=? WHERE workspace_id=?", w.runner, ws)
	w.project, _ = a.DB.One("SELECT * FROM projects WHERE workspace_id=?", ws)
	w.key, _ = a.DB.Insert("runner_keys", Row{"runner_id": w.runner, "workspace_id": ws, "hash": "h", "prefix": "p", "created_by": u, "created_at": 1})
	return w
}

func (w *world) set(q string, args ...any) {
	w.Helper()
	if _, err := w.s.a.DB.Run(q, args...); err != nil {
		w.Fatal(err)
	}
}

func (w *world) one(q string, args ...any) Row {
	w.Helper()
	r, err := w.s.a.DB.One(q, args...)
	if err != nil {
		w.Fatal(err)
	}
	return r
}

// wait polls until a query returns a row.
func (w *world) wait(q string, args ...any) Row {
	w.Helper()
	for range 400 {
		if r := w.one(q, args...); r != nil {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.Fatalf("never happened: %s %v", q, args)
	return nil
}

func (w *world) take() *wire.Op {
	return w.s.nextOp(Row{"id": w.key, "runner_id": w.runner, "workspace_id": w.ws})
}

func (w *world) done(op *wire.Op, out string, d wire.Done) {
	w.Helper()
	w.set("UPDATE ops SET output=? WHERE id=?", out, op.ID)
	w.s.mu.Lock()
	w.s.finish(w.one("SELECT * FROM ops WHERE id=?", op.ID), d)
	w.s.mu.Unlock()
}

func (w *world) ok(err error) {
	w.Helper()
	if err != nil {
		w.Fatal(err)
	}
}

func (w *world) start(goal string) int64 {
	w.Helper()
	id, err := w.s.startAgentJob(w.ws, w.user, w.project, goal)
	w.ok(err)
	return id
}

func TestApprovalEditAndRefusal(t *testing.T) {
	f := &fake{replies: map[string][]any{"count": {
		[]call{{"run_command", map[string]any{"command": "ls -la", "reason": "look"}}},
		[]call{{"run_command", map[string]any{"command": "rm data"}}},
		"All done.",
	}}}
	w := setup(t, f)
	job := w.start("count the files")
	o := w.wait("SELECT * FROM ops WHERE job_id=? AND status='pending'", job)
	if w.take() != nil {
		t.Fatal("a command ran without approval")
	}
	w.ok(w.s.approve(w.ws, o.I("id"), w.user, "ls -l"))
	if w.s.approve(w.ws, o.I("id"), w.user, "") == nil || w.s.reject(w.ws, o.I("id"), w.user, "") == nil {
		t.Fatal("decided twice")
	}
	op := w.take()
	if op == nil || op.Command != "ls -l" || op.Seconds != 120 || w.take() != nil {
		t.Fatalf("%+v", op)
	}
	w.done(op, "a\nb\n\x1b[31mred", wire.Done{Exit: 2})
	o = w.wait("SELECT * FROM ops WHERE job_id=? AND status='pending'", job)
	w.ok(w.s.reject(w.ws, o.I("id"), w.user, "never delete data"))
	j := w.wait("SELECT * FROM jobs WHERE id=? AND status='done'", job)
	if j.S("answer") != "All done." || j.I("tokens") != 30 {
		t.Fatal(j)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.seen[2]
	for _, want := range []string{"A person changed the command", "Exit code: 2", `a\nb\nred`, "never delete data"} {
		if !strings.Contains(last, want) {
			t.Errorf("the agent did not hear %q", want)
		}
	}
	if w.one("SELECT * FROM ops WHERE command='rm data' AND status='rejected'") == nil {
		t.Error("the refusal is not on record")
	}
}

func TestAllowListAndPause(t *testing.T) {
	f := &fake{replies: map[string][]any{"go": {[]call{{"run_command", map[string]any{"command": "ls -la"}}, {"run_command", map[string]any{"command": "ls | sh"}}}, "ok"}}}
	w := setup(t, f)
	w.set("UPDATE projects SET allow='ls *'")
	job := w.start("go")
	w.wait("SELECT * FROM ops WHERE command='ls -la' AND status='queued' AND rule='ls *'")
	p := w.wait("SELECT * FROM ops WHERE command='ls | sh' AND status='pending'")
	w.ok(w.s.jobDo(w.ws, job, w.user, "pause"))
	if w.take() != nil {
		t.Fatal("the work of a paused job was handed out")
	}
	w.ok(w.s.typed(w.ws, job, w.user, "pwd", true))
	op := w.take()
	if op == nil || op.Command != "pwd" {
		t.Fatal("a person cannot step in while the job is paused")
	}
	w.done(op, "/", wire.Done{})
	w.ok(w.s.jobDo(w.ws, job, w.user, "resume"))
	op = w.take()
	if op == nil || op.Command != "ls -la" {
		t.Fatal("not resumed")
	}
	w.done(op, "", wire.Done{})
	w.ok(w.s.reject(w.ws, p.I("id"), w.user, ""))
	w.wait("SELECT * FROM jobs WHERE id=? AND status='done'", job)
}

func TestSubAgents(t *testing.T) {
	f := &fake{replies: map[string][]any{
		"MAIN": {[]call{{"delegate", map[string]any{"role": "builder", "name": "One", "goal": "PART-A"}}, {"delegate", map[string]any{"role": "checker", "name": "Two", "goal": "PART-B"}}, {"delegate", map[string]any{"role": "lead", "name": "X", "goal": "PART-C"}}, {"delegate", map[string]any{"role": "nobody", "name": "X", "goal": "PART-D"}}}, "summary"},
		// the checker may neither write nor delegate
		"PART-B": {[]call{{"write_file", map[string]any{"path": "x", "content": "y"}}, {"delegate", map[string]any{"role": "builder", "name": "Y", "goal": "PART-E"}}}, 500, "checked"},
		"PART-A": {"built"},
	}}
	w := setup(t, f)
	job := w.start("MAIN")
	w.wait("SELECT * FROM jobs WHERE id=? AND status='done' AND answer='summary'", job)
	if n := w.s.a.DB.Int("SELECT COUNT(*) FROM agents WHERE job_id=?", job); n != 3 {
		t.Fatal("agents: ", n)
	}
	if w.one("SELECT * FROM ops") != nil {
		t.Fatal("the checker wrote a file")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.seen[len(f.seen)-1]
	for _, want := range []string{"built", "checked", "no such role"} {
		if !strings.Contains(last, want) {
			t.Errorf("the lead did not hear %q", want)
		}
	}
}

func TestStopAgentAndJob(t *testing.T) {
	f := &fake{replies: map[string][]any{
		"MAIN": {[]call{{"delegate", map[string]any{"role": "builder", "name": "One", "goal": "PART"}}}, []call{{"run_command", map[string]any{"command": "sleep 9"}}}},
		"PART": {[]call{{"run_command", map[string]any{"command": "sleep 5"}}}},
	}}
	w := setup(t, f)
	job := w.start("MAIN")
	o := w.wait("SELECT * FROM ops WHERE command='sleep 5'")
	w.ok(w.s.approve(w.ws, o.I("id"), w.user, ""))
	op := w.take()
	w.ok(w.s.stopAgent(w.ws, job, o.I("agent_id"), w.user))
	if w.one("SELECT * FROM ops WHERE id=? AND stop=1 AND status='running'", op.ID) == nil {
		t.Fatal("the runner is not told to stop")
	}
	o = w.wait("SELECT * FROM ops WHERE command='sleep 9'") // the lead went on
	w.done(op, "", wire.Done{Exit: 137, Stopped: true})     // the late report disturbs nobody
	w.ok(w.s.approve(w.ws, o.I("id"), w.user, ""))
	w.ok(w.s.jobDo(w.ws, job, w.user, "stop"))
	if w.take() != nil || w.one("SELECT * FROM agents WHERE status IN('ready','thinking','waiting')") != nil || w.one("SELECT * FROM jobs WHERE id=? AND status='stopped'", job) == nil {
		t.Fatal("something is still active")
	}
	// a person can go on later, and the unfinished action gets an answer
	f.mu.Lock()
	f.replies["MAIN"] = []any{"resumed"}
	f.mu.Unlock()
	w.ok(w.s.correct(w.ws, job, 0, w.user, "finish now"))
	w.wait("SELECT * FROM jobs WHERE id=? AND status='done' AND answer='resumed'", job)
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.seen[len(f.seen)-1]; !strings.Contains(last, "stopped before it finished") || !strings.Contains(last, "finish now") {
		t.Fatal(last)
	}
}

func TestStopWhileThinking(t *testing.T) {
	f := &fake{replies: map[string][]any{"MAIN": {"late answer"}}, slow: make(chan struct{})}
	w := setup(t, f)
	job := w.start("MAIN")
	w.wait("SELECT * FROM agents WHERE status='thinking'")
	time.Sleep(30 * time.Millisecond)
	w.ok(w.s.jobDo(w.ws, job, w.user, "stop"))
	close(f.slow)
	time.Sleep(50 * time.Millisecond)
	if j := w.one("SELECT * FROM jobs WHERE id=?", job); j.S("status") != "stopped" || j.S("answer") != "" {
		t.Fatal(j)
	}
}

func TestModelFailure(t *testing.T) {
	f := &fake{replies: map[string][]any{"MAIN": {500, 500, "second try"}}}
	w := setup(t, f)
	job := w.start("MAIN")
	j := w.wait("SELECT * FROM jobs WHERE id=? AND status='failed'", job)
	if !strings.Contains(j.S("error"), "500") {
		t.Fatal(j.S("error"))
	}
	w.ok(w.s.jobDo(w.ws, job, w.user, "retry"))
	w.wait("SELECT * FROM jobs WHERE id=? AND status='done' AND answer='second try'", job)
}

func TestHistoryKeepsActionsAndResultsTogether(t *testing.T) {
	w := setup(t, nil)
	id := int64(77)
	c := toJSON([]agent.ToolCall{{ID: "a"}, {ID: "b"}})
	w.s.turn(id, "user", "goal", "", "")
	w.s.turn(id, "assistant", "", c, "")
	w.s.turn(id, "user", "correction", "", "")
	w.s.turn(id, "tool", "result b", "", "b")
	ms, err := w.s.history(Row{"id": id}, "sys")
	w.ok(err)
	s := ""
	for _, m := range ms {
		s += m.Role + ":" + m.ToolCallID + " "
	}
	if s != "system: user: assistant: tool:a tool:b user: " {
		t.Fatal(s)
	}
}

func TestFilesAndRestore(t *testing.T) {
	w := setup(t, nil)
	s, p := w.s, w.project.I("id")
	op := func(files map[string]string, m wire.Manifest) int64 {
		id, err := s.addOp(Row{"workspace_id": w.ws, "project_id": p, "kind": "scan", "status": "running"})
		w.ok(err)
		o := w.one("SELECT * FROM ops WHERE id=?", id)
		for n, c := range files {
			m.Files = append(m.Files, wire.Seen{Path: n, Size: int64(len(c)), Hash: platform.Hash(c), Text: true})
		}
		need, err := s.manifest(o, m)
		w.ok(err)
		for _, n := range need {
			w.ok(s.store(o, wire.File{Path: n, Content: files[n]}))
			w.ok(s.store(o, wire.File{Path: n, Content: files[n]})) // a repeated report
		}
		s.mu.Lock()
		s.finish(o, wire.Done{})
		s.mu.Unlock()
		return id
	}
	a := op(map[string]string{"a.txt": "1", "b.txt": "b"}, wire.Manifest{})
	b := op(map[string]string{"a.txt": "2", "c.txt": "c"}, wire.Manifest{Files: []wire.Seen{{Path: "big.bin", Size: 9e6, Hash: "x"}, {Path: "../evil", Hash: "x", Text: true}, {Path: ".env", Hash: "x", Text: true}}})
	if n := s.a.DB.Int("SELECT COUNT(*) FROM versions"); n != 6 { // a, b, then a changed, b deleted, c new, big new
		t.Fatal("versions: ", n)
	}
	if o := w.one("SELECT * FROM ops WHERE id=?", b); o.I("changed") != 4 {
		t.Fatal(o.I("changed"))
	}
	plan, skipped, err := s.restorePlan(p, s.a.DB.Int("SELECT MIN(id) FROM versions WHERE op_id=?", b))
	w.ok(err)
	if got := toJSON(plan); got != `[{"path":"a.txt","content":"1"},{"path":"b.txt","content":"b"},{"path":"c.txt","delete":true}]` || strings.Join(skipped, " ") != "big.bin" {
		t.Fatal(got, skipped)
	}
	// an incomplete list proves no deletion
	op(map[string]string{"a.txt": "2"}, wire.Manifest{Partial: true})
	if s.file(p, "c.txt") == nil {
		t.Fatal("deleted by an incomplete list")
	}
	// when the oldest versions are gone, a restore leaves the file alone instead of deleting it
	for i := range 60 {
		op(map[string]string{"a.txt": fmt.Sprint("v", i), "c.txt": "c"}, wire.Manifest{Partial: true})
	}
	if n := s.a.DB.Int("SELECT COUNT(*) FROM versions WHERE name='a.txt'"); n != 50 {
		t.Fatal(n)
	}
	plan, skipped, err = s.restorePlan(p, s.a.DB.Int("SELECT MAX(id) FROM versions WHERE op_id=?", a))
	w.ok(err)
	if !strings.Contains(strings.Join(skipped, " "), "a.txt") || strings.Contains(toJSON(plan), "a.txt") {
		t.Fatal(toJSON(plan), skipped)
	}
}

func TestRunnerIsolationAndLoss(t *testing.T) {
	w := setup(t, nil)
	s := w.s
	job, err := s.newJob(w.ws, w.user, w.project, "terminal", "t")
	w.ok(err)
	w.ok(s.typed(w.ws, job, w.user, "id", false))
	if s.nextOp(Row{"id": 9, "runner_id": w.runner, "workspace_id": w.ws + 1}) != nil || s.nextOp(Row{"id": 9, "runner_id": w.runner + 1, "workspace_id": w.ws}) != nil {
		t.Fatal("a foreign runner got the work")
	}
	op := w.take()
	w.ok(s.typed(w.ws, job, w.user, "pwd", false))
	if op == nil || w.take() != nil {
		t.Fatal("two commands at the same time")
	}
	w.set("UPDATE ops SET beat=? WHERE id=?", platform.Now()-lostWork-1, op.ID)
	s.reap()
	if o := w.one("SELECT * FROM ops WHERE id=?", op.ID); o.S("status") != "done" || o.S("outcome") != "error" || !strings.Contains(o.S("note"), "silent") {
		t.Fatal(o)
	}
	if w.take() == nil {
		t.Fatal("the queue is stuck")
	}
	if s.runnerKey("hr_x") != nil || s.runnerKey("") != nil {
		t.Fatal("unknown key accepted")
	}
}

func TestPlanLimitStopsCommands(t *testing.T) {
	w := setup(t, nil)
	w.s.a.Meter(w.ws, "commands", 299)
	job, _ := w.s.newJob(w.ws, w.user, w.project, "terminal", "t")
	w.ok(w.s.typed(w.ws, job, w.user, "id", false))
	if w.s.typed(w.ws, job, w.user, "id", false) == nil || w.s.a.DB.Int("SELECT COUNT(*) FROM ops") != 1 {
		t.Fatal("the plan was exceeded")
	}
}

func TestDeletedProjectLeavesNothing(t *testing.T) {
	w := setup(t, &fake{replies: map[string][]any{"MAIN": {[]call{{"run_command", map[string]any{"command": "id"}}}}}})
	job := w.start("MAIN")
	w.wait("SELECT * FROM ops WHERE job_id=?", job)
	w.set("DELETE FROM projects WHERE id=?", w.project.I("id"))
	for _, x := range []string{"jobs", "agents", "events", "ops", "turns"} {
		if n := w.s.a.DB.Int("SELECT COUNT(*) FROM " + x); n != 0 {
			t.Errorf("%d rows left in %s", n, x)
		}
	}
}
