package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

// maxStored is the largest output the server keeps for one command.
const maxStored = 1 << 20

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// changed tells open pages that a job or project has news.
func (s *service) changed(ws, job, project int64) {
	s.a.Hub.Publish(fmt.Sprintf("ws:%d", ws), "job", Row{"job": job, "project": project})
}

// event adds a line to the transcript of a job.
func (s *service) event(ws, job, agent, user, op int64, kind, text string) {
	if job == 0 {
		return
	}
	_, _ = s.a.DB.Insert("events", Row{"workspace_id": ws, "job_id": job, "agent_id": agent, "user_id": user, "op_id": op, "kind": kind, "text": text, "created_at": platform.Now()})
	s.changed(ws, job, 0)
}

// newJob adds a job. Kinds: agent, terminal, runbook, instrument.
func (s *service) newJob(ws, user int64, project Row, kind, goal string) (int64, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" || len(goal) > 20000 {
		return 0, platform.UserError("Describe the work in up to 20,000 characters.")
	}
	return s.a.DB.Insert("jobs", Row{"workspace_id": ws, "project_id": project.I("id"), "user_id": user, "kind": kind, "goal": goal, "created_at": platform.Now()})
}

// addOp stores work that waits for a person.
func (s *service) addOp(o Row) (int64, error) {
	o["created_at"] = platform.Now()
	id, err := s.a.DB.Insert("ops", o)
	if err != nil {
		return 0, err
	}
	s.event(o.I("workspace_id"), o.I("job_id"), o.I("agent_id"), o.I("user_id"), id, "op", "")
	return id, nil
}

// release passes waiting work on to the runner. by is the person who approved it, rule the
// line of the allow list that did. The caller holds s.mu.
func (s *service) release(o Row, by int64, rule string) error {
	if o.S("status") != "pending" {
		return platform.UserError("Someone has already decided about this.")
	}
	if o.S("kind") == "exec" {
		if err := s.a.Spend(o.I("workspace_id"), "commands", 1); err != nil {
			return err
		}
	}
	n, err := s.a.DB.Changed("UPDATE ops SET status='queued',approved_by=?,rule=? WHERE id=? AND status='pending'", by, rule, o.I("id"))
	if err != nil {
		return err
	}
	if n == 0 {
		return platform.UserError("Someone has already decided about this.")
	}
	s.changed(o.I("workspace_id"), o.I("job_id"), o.I("project_id"))
	return nil
}

// approve releases an operation for a person, who may change the command first.
func (s *service) approve(ws, op, user int64, command string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.a.Record("ops", ws, op)
	if err != nil {
		return err
	}
	if o.S("status") != "pending" {
		return platform.UserError("Someone has already decided about this.")
	}
	job, _ := s.a.Record("jobs", ws, o.I("job_id"))
	if job != nil && job.S("kind") == "runbook" && s.a.DB.Int("SELECT COUNT(*) FROM ops WHERE job_id=? AND id<? AND status IN('pending','queued','running')", job.I("id"), op) > 0 {
		return platform.UserError("Finish the earlier steps of the runbook first.")
	}
	command = strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n"))
	if o.S("kind") == "exec" && o.I("instrument_id") == 0 && command != "" && command != o.S("command") {
		if len(command) > 8000 || visible(command) != command {
			return platform.UserError("The command is too long or has invisible characters.")
		}
		if _, err := s.a.DB.Run("UPDATE ops SET original=CASE WHEN original='' THEN command ELSE original END,command=? WHERE id=? AND status='pending'", command, op); err != nil {
			return err
		}
	}
	return s.release(o, user, "")
}

// reject refuses an operation and tells the agent why.
func (s *service) reject(ws, op, user int64, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.a.Record("ops", ws, op)
	if err != nil {
		return err
	}
	why = platform.Trunc(2000, why)
	n, err := s.a.DB.Changed("UPDATE ops SET status='rejected',approved_by=?,note=?,finished_at=? WHERE id=? AND status='pending'", user, why, platform.Now(), op)
	if err != nil {
		return err
	}
	if n == 0 {
		return platform.UserError("Someone has already decided about this.")
	}
	msg := "A person refused this. It was not carried out."
	if why != "" {
		msg += " Their correction: " + why
	}
	s.result(o.I("agent_id"), o.S("call_id"), msg)
	s.settle(ws, o.I("job_id"))
	s.changed(ws, o.I("job_id"), o.I("project_id"))
	return nil
}

// settle closes jobs without agents when nothing is left to do. The caller holds s.mu.
func (s *service) settle(ws, job int64) {
	j, _ := s.a.Record("jobs", ws, job)
	if j == nil || j.S("status") != "running" || (j.S("kind") != "runbook" && j.S("kind") != "instrument") {
		return
	}
	if s.a.DB.Int("SELECT COUNT(*) FROM ops WHERE job_id=? AND status IN('pending','queued','running')", job) > 0 {
		return
	}
	r, _ := s.a.DB.One("SELECT COUNT(*) n, SUM(status='done') ran, SUM(status='done' AND outcome='ok') ok FROM ops WHERE job_id=?", job)
	text := fmt.Sprintf("%d of %d steps ran, %d without an error.", r.I("ran"), r.I("n"), r.I("ok"))
	if j.S("kind") == "instrument" {
		text = map[bool]string{true: "The instrument finished without an error.", false: "The instrument did not finish properly."}[r.I("ok") == r.I("n")]
	}
	status := "done"
	if r.I("ok") < r.I("ran") {
		status = "failed"
	}
	s.endJob(j, status, text, "")
}

func (s *service) endJob(j Row, status, answer, problem string) {
	n, _ := s.a.DB.Changed("UPDATE jobs SET status=?,answer=?,error=?,finished_at=? WHERE id=? AND status IN('running','paused')", status, answer, problem, platform.Now(), j.I("id"))
	if n == 0 {
		return
	}
	if j.S("kind") == "agent" && j.I("user_id") > 0 && status != "stopped" {
		s.a.Notify(j.I("user_id"), map[string]string{"done": "Finished: ", "failed": "Needs a look: "}[status]+platform.Trunc(70, j.S("goal")), fmt.Sprintf("/app/jobs/%d", j.I("id")))
	}
	s.changed(j.I("workspace_id"), j.I("id"), j.I("project_id"))
}

// halt stops everything that agent and its sub-agents still do. The caller holds s.mu.
func (s *service) halt(agent int64) {
	kids, _ := s.a.DB.All("SELECT id FROM agents WHERE parent_id=? AND status IN('ready','thinking','waiting')", agent)
	n, _ := s.a.DB.Changed("UPDATE agents SET status='stopped',finished_at=? WHERE id=? AND status IN('ready','thinking','waiting')", platform.Now(), agent)
	if n > 0 {
		if f := s.cancel[agent]; f != nil {
			f()
		}
	}
	s.dropOps("agent_id=?", agent)
	for _, k := range kids {
		s.halt(k.I("id"))
	}
}

// dropOps cancels work that has not started and asks the runner to end what is running.
func (s *service) dropOps(where string, arg any) {
	_, _ = s.a.DB.Run("UPDATE ops SET status='cancelled',finished_at=? WHERE "+where+" AND status IN('pending','queued')", platform.Now(), arg)
	_, _ = s.a.DB.Run("UPDATE ops SET stop=1 WHERE "+where+" AND status='running'", arg)
}

// jobDo handles pause, resume, stop, finish and retry.
func (s *service) jobDo(ws, job, user int64, do string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.a.Record("jobs", ws, job)
	if err != nil {
		return err
	}
	st, live := j.S("status"), j.S("status") == "running" || j.S("status") == "paused"
	set := func(status, text string) error {
		_, err := s.a.DB.Run("UPDATE jobs SET status=?,error='' WHERE id=?", status, job)
		s.event(ws, job, 0, user, 0, "state", text)
		return err
	}
	switch {
	case do == "pause" && st == "running" && j.S("kind") == "agent":
		return set("paused", "paused the job")
	case do == "resume" && st == "paused":
		defer s.poke()
		return set("running", "let the job continue")
	case do == "stop" && live:
		as, _ := s.a.DB.All("SELECT id FROM agents WHERE job_id=? AND parent_id=0", job)
		for _, a := range as {
			s.halt(a.I("id"))
		}
		s.dropOps("job_id=?", job)
		s.event(ws, job, 0, user, 0, "state", "stopped the job")
		s.endJob(j, "stopped", "", "")
		return nil
	case do == "finish" && live && j.S("kind") == "terminal":
		s.dropOps("job_id=?", job)
		s.event(ws, job, 0, user, 0, "state", "closed the terminal")
		s.endJob(j, "done", "The terminal was closed.", "")
		return nil
	case do == "retry" && !live && j.S("kind") == "agent":
		return s.wakeRoot(j, user, "")
	}
	return platform.UserError("That is not possible while the job is " + st + ".")
}

// wakeRoot lets the main agent of a finished job go on. The caller holds s.mu.
func (s *service) wakeRoot(j Row, user int64, note string) error {
	root, _ := s.a.DB.One("SELECT * FROM agents WHERE job_id=? AND parent_id=0", j.I("id"))
	if root == nil {
		return platform.UserError("This job has no agent.")
	}
	if !s.model(j.I("workspace_id")).Ready() {
		return platform.UserError("Connect a language model in Settings first.")
	}
	if note == "" {
		s.event(j.I("workspace_id"), j.I("id"), root.I("id"), user, 0, "state", "let the agent try again")
	} else {
		s.note(root, user, note)
	}
	p, _ := s.a.Record("projects", j.I("workspace_id"), j.I("project_id"))
	_, _ = s.a.DB.Run("UPDATE agents SET status='ready',open=0,answer='',finished_at=0,max_steps=steps+? WHERE id=?", steps(p), root.I("id"))
	_, err := s.a.DB.Run("UPDATE jobs SET status='running',answer='',error='',finished_at=0 WHERE id=?", j.I("id"))
	s.changed(j.I("workspace_id"), j.I("id"), 0)
	s.poke()
	return err
}

// note gives an agent a message from a person. The caller holds s.mu.
func (s *service) note(agent Row, user int64, text string) {
	s.turn(agent.I("id"), "user", "Correction from a person: "+text, "", "")
	s.event(agent.I("workspace_id"), agent.I("job_id"), agent.I("id"), user, 0, "note", text)
}

// correct sends a person's message to an agent of a job, or to the main agent when it has ended.
func (s *service) correct(ws, job, agent, user int64, text string) error {
	if text = strings.TrimSpace(text); text == "" || len(text) > 8000 {
		return platform.UserError("Write a message of up to 8,000 characters.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.a.Record("jobs", ws, job)
	if err != nil {
		return err
	}
	if j.S("kind") != "agent" {
		return platform.UserError("No agent works on this job.")
	}
	if j.S("status") != "running" && j.S("status") != "paused" {
		return s.wakeRoot(j, user, text)
	}
	a, _ := s.a.DB.One("SELECT * FROM agents WHERE job_id=? AND id=? AND workspace_id=?", job, agent, ws)
	if agent == 0 {
		a, _ = s.a.DB.One("SELECT * FROM agents WHERE job_id=? AND parent_id=0", job)
	}
	if a == nil {
		return platform.ErrNotFound
	}
	if !active(a) {
		return platform.UserError("This agent has ended. Write to an agent that is still at work.")
	}
	s.note(a, user, text)
	return nil
}

func active(a Row) bool {
	return a.S("status") == "ready" || a.S("status") == "thinking" || a.S("status") == "waiting"
}

// stopAgent ends one sub-agent. Its parent hears about it and goes on.
func (s *service) stopAgent(ws, job, agent, user int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.a.Record("agents", ws, agent)
	if err != nil {
		return err
	}
	if a.I("job_id") != job {
		return platform.ErrNotFound
	}
	if a.I("parent_id") == 0 {
		return platform.UserError("This is the main agent. Stop the job instead.")
	}
	if !active(a) {
		return platform.UserError("This agent has already ended.")
	}
	s.halt(agent)
	s.event(ws, job, agent, user, 0, "state", "stopped this agent")
	s.result(a.I("parent_id"), a.S("call_id"), "A person stopped the sub-agent "+a.S("name")+" before it finished.")
	return nil
}

// stopOp ends one operation, whatever its state.
func (s *service) stopOp(ws, op, user int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.a.Record("ops", ws, op)
	if err != nil {
		return err
	}
	switch o.S("status") {
	case "running":
		_, err = s.a.DB.Run("UPDATE ops SET stop=1 WHERE id=? AND status='running'", op)
	case "queued":
		_, err = s.a.DB.Run("UPDATE ops SET status='cancelled',finished_at=? WHERE id=? AND status='queued'", platform.Now(), op)
		s.result(o.I("agent_id"), o.S("call_id"), "A person withdrew this before it started.")
		s.settle(ws, o.I("job_id"))
	default:
		return platform.UserError("This has already ended.")
	}
	s.changed(ws, o.I("job_id"), o.I("project_id"))
	return err
}

// finish records the outcome of an operation and informs whoever waits for it. The caller holds s.mu.
func (s *service) finish(o Row, d wire.Done) {
	outcome, notes := "ok", []string{}
	if d.Exit != 0 || d.Error != "" {
		outcome = "error"
	}
	switch {
	case d.Stopped:
		outcome, notes = "stopped", append(notes, "stopped by a person")
	case d.TimedOut:
		outcome, notes = "timeout", append(notes, "ended at the time limit")
	case d.TooMany:
		outcome, notes = "error", append(notes, "ended at the process limit")
	}
	if d.Dropped > 0 {
		notes = append(notes, fmt.Sprintf("%s bytes above the output limit were left out", platform.Big(d.Dropped)))
	}
	if d.Leftovers > 0 {
		notes = append(notes, "background processes were ended")
	}
	if d.Error != "" {
		notes = append(notes, platform.Trunc(400, d.Error))
	}
	id := o.I("id")
	changedFiles := s.a.DB.Int("SELECT COUNT(*) FROM versions WHERE op_id=?", id)
	n, err := s.a.DB.Changed("UPDATE ops SET status='done',outcome=?,exit_code=?,millis=?,note=?,changed=?,finished_at=? WHERE id=? AND status='running'", outcome, d.Exit, d.Millis, strings.Join(notes, ", "), changedFiles, platform.Now(), id)
	if err != nil || n == 0 {
		return
	}
	o, _ = s.a.DB.One("SELECT * FROM ops WHERE id=?", id)
	if o.I("test") == 1 {
		s.testDone(o)
	}
	if o.I("agent_id") > 0 {
		s.result(o.I("agent_id"), o.S("call_id"), s.told(o))
	}
	s.settle(o.I("workspace_id"), o.I("job_id"))
	s.changed(o.I("workspace_id"), o.I("job_id"), o.I("project_id"))
}

// told is what an agent reads about finished work.
func (s *service) told(o Row) string {
	var b strings.Builder
	if o.S("original") != "" {
		fmt.Fprintf(&b, "A person changed the command before it ran. This ran instead: %s\n", o.S("command"))
	}
	if o.S("kind") == "exec" {
		fmt.Fprintf(&b, "Exit code: %d\n", o.I("exit_code"))
	} else if o.S("outcome") == "ok" {
		b.WriteString("The file was saved.\n")
	}
	if o.S("note") != "" {
		b.WriteString("Note: " + o.S("note") + "\n")
	}
	if n := o.I("changed"); n > 0 {
		vs, _ := s.a.DB.All("SELECT name,deleted FROM versions WHERE op_id=? ORDER BY name LIMIT 30", o.I("id"))
		names := []string{}
		for _, v := range vs {
			names = append(names, v.S("name")+map[bool]string{true: " (deleted)"}[v.B("deleted")])
		}
		fmt.Fprintf(&b, "Changed files (%d): %s\n", n, strings.Join(names, ", "))
	}
	if o.S("kind") == "exec" {
		if out := middle(screen(o.S("output")), 9000); strings.TrimSpace(out) == "" {
			b.WriteString("Output: none\n")
		} else {
			b.WriteString("Output:\n" + out)
		}
	}
	return b.String()
}

// middle shortens a long text and keeps its start and end.
func middle(s string, n int) string {
	if len(s) <= n {
		return s
	}
	a, b := n/3, len(s)-n*2/3
	for a > 0 && !utf8.RuneStart(s[a]) {
		a--
	}
	for b < len(s) && !utf8.RuneStart(s[b]) {
		b++
	}
	return fmt.Sprintf("%s\n[%d characters left out]\n%s", s[:a], b-a, s[b:])
}

// testDone records the outcome of an instrument test for the version that ran.
func (s *service) testDone(o Row) {
	in, _ := s.a.Record("instruments", o.I("workspace_id"), o.I("instrument_id"))
	if in == nil || in.I("version") != o.I("instrument_version") {
		return
	}
	passed := o.S("outcome") == "ok" && strings.Contains(screen(o.S("output")), in.S("test_expect"))
	word := "failed"
	if passed {
		word = "passed"
	}
	_, _ = s.a.DB.Run("UPDATE instruments SET tested=? WHERE id=? AND version=?", word, in.I("id"), in.I("version"))
}

// prepare builds the operation for an instrument call.
func (s *service) prepare(ws int64, in Row, given map[string]string) (Row, error) {
	ps, err := parseParams(in.S("params"))
	if err != nil {
		return nil, err
	}
	v, err := values(ps, given)
	if err != nil {
		return nil, err
	}
	shown := in.S("name")
	for _, p := range ps {
		shown += " " + p.Name + "=" + quote(v["P_"+p.Name])
	}
	return Row{"workspace_id": ws, "instrument_id": in.I("id"), "instrument_version": in.I("version"), "kind": "exec", "title": shown, "command": strings.ReplaceAll(in.S("script"), "\r\n", "\n"), "params": toJSON(v)}, nil
}

func quote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

// approvedInstrument finds an instrument that may be used.
func (s *service) approvedInstrument(ws int64, name string) (Row, error) {
	in, err := s.a.DB.One("SELECT * FROM instruments WHERE workspace_id=? AND name=? AND status='approved'", ws, name)
	if err != nil {
		return nil, err
	}
	if in == nil {
		return nil, platform.UserError("There is no approved instrument named " + platform.Trunc(60, name) + ".")
	}
	return in, nil
}

// useInstrument runs an approved instrument for a person.
func (s *service) useInstrument(ws, user int64, in, project Row, given map[string]string, test bool) (int64, error) {
	o, err := s.prepare(ws, in, given)
	if err != nil {
		return 0, platform.UserError(upper(err.Error()) + ".")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o["project_id"], o["user_id"] = project.I("id"), user
	job := int64(0)
	if test {
		if s.a.DB.Int("SELECT COUNT(*) FROM ops WHERE instrument_id=? AND test=1 AND status IN('queued','running')", in.I("id")) > 0 {
			return 0, platform.UserError("A test of this instrument is already waiting.")
		}
		o["test"] = 1
	} else {
		if job, err = s.newJob(ws, user, project, "instrument", "Use the instrument "+o.S("title")); err != nil {
			return 0, err
		}
		o["job_id"] = job
	}
	id, err := s.addOp(o)
	if err != nil {
		return 0, err
	}
	o["id"], o["status"] = id, "pending"
	if err := s.release(o, user, ""); err != nil {
		_, _ = s.a.DB.Run("DELETE FROM ops WHERE id=?", id)
		_, _ = s.a.DB.Run("DELETE FROM events WHERE op_id=?", id)
		_, _ = s.a.DB.Run("DELETE FROM jobs WHERE id=?", job)
		return 0, err
	}
	return job, nil
}

// typed runs a command that a person entered in the terminal of a job.
func (s *service) typed(ws, job, user int64, command string, tell bool) error {
	command = strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n"))
	if command == "" || len(command) > 8000 || visible(command) != command {
		return platform.UserError("Enter a command of up to 8,000 characters, without invisible ones.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.a.Record("jobs", ws, job)
	if err != nil {
		return err
	}
	if j.S("status") != "running" && j.S("status") != "paused" {
		return platform.UserError("This job has ended. Open a new terminal in the project.")
	}
	o := Row{"workspace_id": ws, "project_id": j.I("project_id"), "job_id": job, "user_id": user, "kind": "exec", "command": command}
	id, err := s.addOp(o)
	if err != nil {
		return err
	}
	o["id"], o["status"] = id, "pending"
	if err := s.release(o, user, ""); err != nil {
		_, _ = s.a.DB.Run("DELETE FROM ops WHERE id=?", id)
		_, _ = s.a.DB.Run("DELETE FROM events WHERE op_id=?", id)
		return err
	}
	if tell && j.S("kind") == "agent" {
		if root, _ := s.a.DB.One("SELECT * FROM agents WHERE job_id=? AND parent_id=0 AND status IN('ready','thinking','waiting')", job); root != nil {
			s.turn(root.I("id"), "user", "A person is running this command in the same project: "+command, "", "")
		}
	}
	return nil
}

// startRunbook turns the steps of a runbook into work that waits for a person.
func (s *service) startRunbook(ws, user int64, rb, project Row) (int64, error) {
	stages, err := parseRunbook(rb.S("steps"))
	if err != nil {
		return 0, err
	}
	ops := []Row{}
	for i, st := range stages {
		o := Row{"workspace_id": ws, "kind": "exec", "command": st.Command}
		if st.Instrument != "" {
			in, err := s.approvedInstrument(ws, st.Instrument)
			if err != nil {
				return 0, err
			}
			if o, err = s.prepare(ws, in, st.Values); err != nil {
				return 0, platform.UserError(fmt.Sprintf("Step %d: %s.", i+1, err.Error()))
			}
		}
		o["reason"], o["project_id"], o["user_id"] = st.Title, project.I("id"), user
		ops = append(ops, o)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	job, err := s.newJob(ws, user, project, "runbook", rb.S("name"))
	if err != nil {
		return 0, err
	}
	for _, o := range ops {
		o["job_id"] = job
		if _, err := s.addOp(o); err != nil {
			return 0, err
		}
	}
	return job, nil
}

// saveRunbook writes the commands of a job that worked into a new runbook.
func (s *service) saveRunbook(ws, user, job int64, name string) (int64, error) {
	j, err := s.a.Record("jobs", ws, job)
	if err != nil {
		return 0, err
	}
	if name = strings.TrimSpace(name); name == "" || len(name) > 200 {
		return 0, platform.UserError("Name the runbook.")
	}
	ops, err := s.a.DB.All("SELECT * FROM ops WHERE job_id=? AND kind='exec' AND outcome='ok' ORDER BY started_at,id", job)
	if err != nil {
		return 0, err
	}
	var b strings.Builder
	n := 0
	for _, o := range ops {
		if n == 40 {
			break
		}
		l := "$ " + o.S("command")
		if o.I("instrument_id") > 0 {
			l = "! " + o.S("title")
		}
		if strings.Contains(l, "\n") || strings.Contains(l, `="`) && o.I("instrument_id") > 0 {
			continue // a step is one line
		}
		if r := strings.TrimLeft(strings.Join(strings.Fields(o.S("reason")), " "), "$! "); r != "" {
			b.WriteString(platform.Trunc(200, r) + "\n")
		}
		b.WriteString(l + "\n\n")
		n++
	}
	if n == 0 {
		return 0, platform.UserError("No command of one line has worked in this job yet.")
	}
	return s.a.DB.Insert("runbooks", Row{"workspace_id": ws, "created_by": user, "created_at": platform.Now(), "updated_at": platform.Now(), "name": name, "purpose": "Saved from job " + j.S("id") + ": " + platform.Trunc(200, j.S("goal")), "steps": strings.TrimSpace(b.String())})
}

func upper(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s) // a message can begin with a quotation mark or a letter such as é
	return strings.ToUpper(string(r[:1])) + string(r[1:])
}
