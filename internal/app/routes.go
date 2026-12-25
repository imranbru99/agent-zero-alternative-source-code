package app

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

// runnerState describes the runner of a project for the pages.
func (s *service) runnerState(id int64) Row {
	r, _ := s.a.DB.One("SELECT * FROM runners WHERE id=?", id)
	if r == nil {
		return Row{"State": "none"}
	}
	r["State"] = "offline"
	if r.I("last_seen") > platform.Now()-online {
		r["State"] = "online"
	}
	return r
}

// project loads the project of a request.
func (s *service) project(c *Ctx) (Row, error) { return s.a.Record("projects", c.WSID(), c.ID("id")) }

func (s *service) projects(ws int64) []Row {
	ps, _ := s.a.DB.All("SELECT id,name,runner_id FROM projects WHERE workspace_id=? ORDER BY name", ws)
	return ps
}

const jobList = "SELECT j.*,p.name AS project,u.name AS person,(SELECT COUNT(*) FROM ops WHERE job_id=j.id AND status='pending') AS waiting,(SELECT COUNT(*) FROM agents WHERE job_id=j.id) AS agents FROM jobs j LEFT JOIN projects p ON p.id=j.project_id LEFT JOIN users u ON u.id=j.user_id WHERE j.workspace_id=?"

func (s *service) dashboard(c *Ctx) (string, Row, error) {
	ws := c.WSID()
	live, err := s.a.DB.All(jobList+" AND j.status IN('running','paused') ORDER BY waiting>0 DESC,j.id DESC LIMIT 30", ws)
	if err != nil {
		return "", nil, err
	}
	for _, j := range live {
		j["Agents"] = s.tree(j.I("id"), 0)
	}
	recent, _ := s.a.DB.All(jobList+" AND j.status NOT IN('running','paused') ORDER BY j.finished_at DESC,j.id DESC LIMIT 8", ws)
	asks, err := s.a.DB.All("SELECT o.*,j.goal,j.kind AS job_kind,a.name AS agent FROM ops o JOIN jobs j ON j.id=o.job_id LEFT JOIN agents a ON a.id=o.agent_id WHERE o.workspace_id=? AND o.status='pending' AND j.kind='agent' ORDER BY o.id LIMIT 12", ws)
	if err != nil {
		return "", nil, err
	}
	for _, o := range asks {
		s.dress(o)
	}
	rs, _ := s.a.DB.All("SELECT * FROM runners WHERE workspace_id=? ORDER BY name", ws)
	for _, r := range rs {
		r["State"] = s.runnerState(r.I("id"))["State"]
	}
	return "dash", Row{"Title": "Control room", "Live": live, "Recent": recent, "Asks": asks, "Runners": rs, "Projects": s.projects(ws), "Model": s.model(ws).Ready(),
		"Proposed": s.a.DB.Int("SELECT COUNT(*) FROM instruments WHERE workspace_id=? AND status='proposed'", ws)}, nil
}

// tree lists the agents of a job from the top down.
func (s *service) tree(job, selected int64) []Row {
	as, _ := s.a.DB.All("SELECT a.*,(SELECT COUNT(*) FROM ops WHERE agent_id=a.id AND status='pending') AS asks,(SELECT COUNT(*) FROM ops WHERE agent_id=a.id AND status='running') AS runs FROM agents a WHERE job_id=? ORDER BY id", job)
	kids := map[int64][]Row{}
	for i, a := range as {
		a["Tone"] = i % 6
		a["Active"] = active(a)
		a["On"] = a.I("id") == selected
		a["Word"] = map[string]string{"ready": "next in line", "thinking": "thinking", "waiting": "waits", "done": "finished", "failed": "failed", "stopped": "stopped"}[a.S("status")]
		switch {
		case a.I("asks") > 0:
			a["Word"] = "asks for approval"
		case a.I("runs") > 0:
			a["Word"] = "runs a command"
		case a.S("status") == "waiting" && s.a.DB.Int("SELECT COUNT(*) FROM agents WHERE parent_id=? AND status IN('ready','thinking','waiting')", a.I("id")) > 0:
			a["Word"] = "waits for its agents"
		}
		kids[a.I("parent_id")] = append(kids[a.I("parent_id")], a)
	}
	out := []Row{}
	var walk func(int64)
	walk = func(p int64) {
		for _, a := range kids[p] {
			out = append(out, a)
			walk(a.I("id"))
		}
	}
	walk(0)
	return out
}

// dress adds what the pages show about an operation. Text from commands is made visible here
// and escaped by the templates.
func (s *service) dress(o Row) Row {
	o["Cmd"] = visible(o.S("command"))
	if o.S("title") != "" {
		o["Head"] = visible(o.S("title"))
	}
	if o.S("original") != "" {
		o["Before"] = visible(o.S("original"))
	}
	o["Reason"] = visible(o.S("reason"))
	if _, known := o["person"]; !known && o.I("user_id") > 0 {
		u, _ := s.a.DB.One("SELECT name FROM users WHERE id=?", o.I("user_id"))
		o["person"] = u.S("name")
	}
	out := screen(o.S("output"))
	if len(out) > 7000 {
		out = out[len(out)-7000:]
		for !utf8.RuneStart(out[0]) {
			out = out[1:]
		}
		o["Cut"] = true
	}
	o["Out"], o["Word"], o["Took"] = out, opWord(o), ""
	if o.S("status") == "done" {
		o["Took"] = seconds(o.I("millis"))
	}
	if o.S("kind") == "write" && o.S("status") == "pending" {
		var fs []wire.File
		_ = json.Unmarshal([]byte(o.S("files")), &fs)
		for _, f := range fs {
			old := ""
			if v := s.file(o.I("project_id"), f.Path); v != nil {
				old = v.S("content")
			}
			o["Diff"] = compare(old, f.Content)
		}
	}
	return o
}

func (s *service) routes() {
	a := s.a
	int64of := func(v string) int64 { return Row{"n": v}.I("n") }
	a.Member("GET /app/jobs", "viewer", func(c *Ctx) error {
		q, args := jobList, []any{c.WSID()}
		if v := c.F("status"); v != "" {
			q, args = q+" AND j.status=?", append(args, v)
		}
		if v := c.F("q"); v != "" {
			q, args = q+" AND j.goal LIKE ?", append(args, "%"+v+"%")
		}
		if v := int64of(c.F("project")); v > 0 {
			q, args = q+" AND j.project_id=?", append(args, v)
		}
		rs, err := a.DB.All(q+" ORDER BY j.created_at DESC,j.id DESC LIMIT 100", args...)
		if err != nil {
			return err
		}
		return c.Render("jobs", Row{"Title": "Jobs", "Rows": rs, "Q": c.F("q"), "Status": c.F("status"), "Statuses": []string{"running", "paused", "done", "failed", "stopped"}})
	})
	a.Member("GET /app/jobs/{id}", "viewer", s.showJob)
	a.Member("POST /app/projects/{id}/start", "editor", func(c *Ctx) error {
		p, err := s.project(c)
		if err != nil {
			return err
		}
		id, err := s.startAgentJob(c.WSID(), c.UID(), p, c.F("goal"))
		if err != nil {
			return err
		}
		c.Audit("job.start", fmt.Sprint(id))
		return c.Go(fmt.Sprintf("/app/jobs/%d", id), "")
	})
	a.Member("POST /app/start", "editor", func(c *Ctx) error {
		p, err := a.Record("projects", c.WSID(), int64of(c.F("project")))
		if err != nil {
			return platform.UserError("Choose a project.")
		}
		if c.F("do") == "terminal" {
			return s.openTerminal(c, p)
		}
		id, err := s.startAgentJob(c.WSID(), c.UID(), p, c.F("goal"))
		if err != nil {
			return err
		}
		c.Audit("job.start", fmt.Sprint(id))
		return c.Go(fmt.Sprintf("/app/jobs/%d", id), "")
	})
	a.Member("POST /app/projects/{id}/terminal", "editor", func(c *Ctx) error {
		p, err := s.project(c)
		if err != nil {
			return err
		}
		return s.openTerminal(c, p)
	})
	job := func(c *Ctx) string { return "/app/jobs/" + c.R.PathValue("id") }
	a.Member("POST /app/jobs/{id}/do/{do}", "editor", func(c *Ctx) error {
		if err := s.jobDo(c.WSID(), c.ID("id"), c.UID(), c.R.PathValue("do")); err != nil {
			return err
		}
		c.Audit("job."+platform.Trunc(20, c.R.PathValue("do")), c.R.PathValue("id"))
		return c.Go(job(c), "")
	})
	a.Member("POST /app/jobs/{id}/note", "editor", func(c *Ctx) error {
		if err := s.correct(c.WSID(), c.ID("id"), int64of(c.F("agent")), c.UID(), c.F("text")); err != nil {
			return err
		}
		return c.Go(job(c), "")
	})
	a.Member("POST /app/jobs/{id}/run", "editor", func(c *Ctx) error {
		if err := s.typed(c.WSID(), c.ID("id"), c.UID(), c.F("command"), c.F("tell") == "1"); err != nil {
			return err
		}
		c.Audit("command.run", platform.Trunc(200, c.F("command")))
		return c.Go(job(c), "")
	})
	a.Member("POST /app/jobs/{id}/runbook", "editor", func(c *Ctx) error {
		id, err := s.saveRunbook(c.WSID(), c.UID(), c.ID("id"), c.F("name"))
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("/app/runbooks/%d", id), "Saved. Look through the steps before you use it.")
	})
	a.Member("POST /app/jobs/{id}/agents/{agent}/stop", "editor", func(c *Ctx) error {
		if err := s.stopAgent(c.WSID(), c.ID("id"), c.ID("agent"), c.UID()); err != nil {
			return err
		}
		return c.Go(job(c), "")
	})
	a.Member("GET /app/agents/{id}", "viewer", s.showAgent)

	op := func(c *Ctx) (Row, string, error) {
		o, err := a.Record("ops", c.WSID(), c.ID("id"))
		if err != nil {
			return nil, "", err
		}
		back := fmt.Sprintf("/app/jobs/%d", o.I("job_id"))
		if o.I("job_id") == 0 {
			back = fmt.Sprintf("/app/projects/%d", o.I("project_id"))
			if o.I("instrument_id") > 0 {
				back = fmt.Sprintf("/app/instruments/%d", o.I("instrument_id"))
			}
		}
		if c.F("back") == "room" {
			back = "/app"
		}
		return o, back, nil
	}
	a.Member("POST /app/ops/{id}/approve", "editor", func(c *Ctx) error {
		o, back, err := op(c)
		if err != nil {
			return err
		}
		if c.F("always") != "" && !c.Can("manager") {
			return platform.ErrForbidden
		}
		if err := s.approve(c.WSID(), o.I("id"), c.UID(), c.F("command")); err != nil {
			return err
		}
		c.Audit("command.approve", fmt.Sprintf("%d: %s", o.I("id"), platform.Trunc(200, o.S("title")+o.S("command"))))
		if c.F("always") != "" {
			return s.always(c, o, back)
		}
		return c.Go(back, "")
	})
	a.Member("POST /app/ops/{id}/reject", "editor", func(c *Ctx) error {
		o, back, err := op(c)
		if err != nil {
			return err
		}
		if err := s.reject(c.WSID(), o.I("id"), c.UID(), c.F("why")); err != nil {
			return err
		}
		c.Audit("command.refuse", o.S("id"))
		return c.Go(back, "")
	})
	a.Member("POST /app/ops/{id}/stop", "editor", func(c *Ctx) error {
		o, back, err := op(c)
		if err != nil {
			return err
		}
		if err := s.stopOp(c.WSID(), o.I("id"), c.UID()); err != nil {
			return err
		}
		c.Audit("command.stop", o.S("id"))
		return c.Go(back, "")
	})
	a.Member("GET /app/ops/{id}/output", "viewer", func(c *Ctx) error {
		o, _, err := op(c)
		if err != nil {
			return err
		}
		c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
		c.W.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="output-%d.txt"`, o.I("id")))
		_, err = c.W.Write([]byte(o.S("output")))
		return err
	})
	a.Member("GET /app/ops/{id}", "viewer", func(c *Ctx) error {
		o, back, err := op(c)
		if err != nil {
			return err
		}
		vs, err := s.changes(c.WSID(), o.I("id"))
		if err != nil {
			return err
		}
		p, _ := a.Record("projects", c.WSID(), o.I("project_id"))
		return c.Render("changes", Row{"Title": "File changes", "Op": s.dress(o), "Files": vs, "Project": p, "BackTo": back})
	})
	a.Member("POST /app/ops/{id}/restore", "editor", func(c *Ctx) error {
		o, _, err := op(c)
		if err != nil {
			return err
		}
		first := a.DB.Int("SELECT MIN(id) FROM versions WHERE op_id=?", o.I("id"))
		if first == 0 {
			return platform.UserError("This step changed no file.")
		}
		p, err := a.Record("projects", c.WSID(), o.I("project_id"))
		if err != nil {
			return err
		}
		plan, skipped, err := s.restorePlan(p.I("id"), first)
		if err != nil {
			return err
		}
		size := 0
		for _, f := range plan {
			size += len(f.Content)
		}
		if size > 8<<20 {
			return platform.UserError("These are more than 8 MB of text. Restore the files one by one.")
		}
		if len(plan) == 0 {
			return platform.UserError("Nothing to restore: the files are already in that state, or their text is not stored.")
		}
		if _, err := s.fileOp(c.WSID(), c.UID(), p, fmt.Sprintf("Restore the project to the state before step %d", o.I("id")), plan); err != nil {
			return err
		}
		c.Audit("project.restore", p.S("name"))
		msg := fmt.Sprintf("%d files will be restored by the runner.", len(plan))
		if len(skipped) > 0 {
			msg += fmt.Sprintf(" %d files are left as they are, because an earlier text is not stored.", len(skipped))
		}
		return c.Go(fmt.Sprintf("/app/projects/%d", p.I("id")), msg)
	})
	s.fileRoutes()
	s.toolRoutes()
}

func (s *service) openTerminal(c *Ctx, p Row) error {
	s.mu.Lock()
	id, err := s.newJob(c.WSID(), c.UID(), p, "terminal", "Terminal in "+p.S("name"))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	c.Audit("terminal.open", p.S("name"))
	return c.Go(fmt.Sprintf("/app/jobs/%d", id), "")
}

// always adds an approved command to the allow list of its project. Only managers may do it.
func (s *service) always(c *Ctx, o Row, back string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.a.Record("ops", c.WSID(), o.I("id"))
	if err != nil {
		return err
	}
	rule := o.S("command")
	if o.I("instrument_id") > 0 {
		in, err := s.a.Record("instruments", c.WSID(), o.I("instrument_id"))
		if err != nil {
			return err
		}
		rule = "instrument:" + in.S("name")
	} else if _, ok := allowedBy(rule, []string{rule}); !ok {
		return c.Fail(back, "The command runs now. It cannot be added to the list, because it uses more than plain words inside the project.")
	}
	p, err := s.a.Record("projects", c.WSID(), o.I("project_id"))
	if err != nil {
		return err
	}
	list := strings.TrimSpace(p.S("allow") + "\n" + rule)
	if _, err := parseRules(list); err != nil {
		return platform.UserError(upper(err.Error()) + ".")
	}
	if _, err := s.a.DB.Run("UPDATE projects SET allow=? WHERE id=?", list, p.I("id")); err != nil {
		return err
	}
	c.Audit("project.allow", rule)
	return c.Go(back, "Approved and added to the allow list of "+p.S("name")+".")
}

func (s *service) showJob(c *Ctx) error {
	j, err := s.a.DB.One(jobList+" AND j.id=?", c.WSID(), c.ID("id"))
	if err != nil {
		return err
	}
	if j == nil {
		return platform.ErrNotFound
	}
	id := j.I("id")
	pick := Row{"n": c.F("agent")}.I("n")
	agents := s.tree(id, pick)
	byID := map[int64]Row{}
	for _, a := range agents {
		byID[a.I("id")] = a
	}
	q, args := "SELECT e.*,u.name AS person FROM events e LEFT JOIN users u ON u.id=e.user_id WHERE e.job_id=?", []any{id}
	if pick > 0 {
		q, args = q+" AND e.agent_id=?", append(args, pick)
	}
	evs, err := s.a.DB.All("SELECT * FROM("+q+" ORDER BY e.id DESC LIMIT 300) ORDER BY id", args...)
	if err != nil {
		return err
	}
	ops, err := s.a.DB.All("SELECT o.*,u.name AS person,v.name AS decider FROM ops o LEFT JOIN users u ON u.id=o.user_id LEFT JOIN users v ON v.id=o.approved_by WHERE o.job_id=? ORDER BY o.id", id)
	if err != nil {
		return err
	}
	opBy, asks := map[int64]Row{}, []Row{}
	for _, o := range ops {
		s.dress(o)
		if a := byID[o.I("agent_id")]; a != nil {
			o["Agent"] = a
		}
		opBy[o.I("id")] = o
		if o.S("status") == "pending" && (j.S("kind") != "runbook" || len(asks) == 0) {
			o["Early"] = j.S("kind") == "runbook" && s.a.DB.Int("SELECT COUNT(*) FROM ops WHERE job_id=? AND id<? AND status IN('queued','running')", id, o.I("id")) > 0
			asks = append(asks, o)
		}
	}
	for _, e := range evs {
		e["Agent"], e["Op"] = byID[e.I("agent_id")], opBy[e.I("op_id")]
		if e.S("kind") == "instrument" {
			e["Ref"], e["Name"], _ = strings.Cut(e.S("text"), "|")
		} else {
			e["Shown"] = visible(e.S("text"))
		}
	}
	p, _ := s.a.Record("projects", c.WSID(), j.I("project_id"))
	acting := []Row{}
	for _, a := range agents {
		if a.B("Active") {
			acting = append(acting, a)
		}
	}
	return c.Render("job", Row{"Title": platform.Trunc(80, visible(strings.Join(strings.Fields(j.S("goal")), " "))), "Job": j, "Agents": agents, "Acting": acting, "Pick": pick, "Events": evs, "Asks": asks, "Ops": len(ops), "Project": p,
		"Runner": s.runnerState(p.I("runner_id")), "Live": j.S("status") == "running" || j.S("status") == "paused", "Write": c.Can("editor"), "Boss": c.Can("manager"),
		"Worked": s.a.DB.Int("SELECT COUNT(*) FROM ops WHERE job_id=? AND outcome='ok' AND kind='exec'", id)})
}

// showAgent lists everything that an agent was told and answered.
func (s *service) showAgent(c *Ctx) error {
	a, err := s.a.Record("agents", c.WSID(), c.ID("id"))
	if err != nil {
		return err
	}
	ts, err := s.a.DB.All("SELECT * FROM turns WHERE agent_id=? ORDER BY id", a.I("id"))
	if err != nil {
		return err
	}
	for _, t := range ts {
		t["Shown"] = visible(t.S("content"))
		if t.S("calls") != "" {
			var cs []struct {
				Function struct{ Name, Arguments string }
			}
			_ = json.Unmarshal([]byte(t.S("calls")), &cs)
			ls := []Row{}
			for _, x := range cs {
				m := map[string]any{}
				_ = json.Unmarshal([]byte(x.Function.Arguments), &m)
				ps := []Row{}
				for k, v := range m {
					ps = append(ps, Row{"K": k, "V": visible(fmt.Sprint(v))})
				}
				ls = append(ls, Row{"Name": x.Function.Name, "Args": ps})
			}
			t["Calls"] = ls
		}
	}
	p, _ := s.jobProject(a)
	role := s.role(a)
	return c.Render("agent", Row{"Title": a.S("name"), "Agent": a, "Turns": ts, "System": visible(s.system(a, p, role)), "Role": role})
}

// fileRoutes serves the files of a project and their versions.
func (s *service) fileRoutes() {
	a := s.a
	page := func(p Row, name string) string {
		return fmt.Sprintf("/app/projects/%d/file?name=%s", p.I("id"), url.QueryEscape(name))
	}
	a.Member("POST /app/projects/{id}/scan", "editor", func(c *Ctx) error {
		p, err := s.project(c)
		if err != nil {
			return err
		}
		s.scan(c.WSID(), c.UID(), p.I("id"))
		return c.Go(fmt.Sprintf("/app/projects/%d", p.I("id")), "The runner will read the folder again.")
	})
	a.Member("GET /app/projects/{id}/file", "viewer", func(c *Ctx) error {
		p, err := s.project(c)
		if err != nil {
			return err
		}
		name := c.F("name")
		if name == "" { // a new file
			if !c.Can("editor") {
				return platform.ErrForbidden
			}
			return c.Render("file", Row{"Title": "New file", "Project": p, "Edit": true})
		}
		vs, err := a.DB.All("SELECT v.id,v.name,v.size,v.stored,v.deleted,v.op_id,v.created_at,o.job_id,o.kind,o.title FROM versions v LEFT JOIN ops o ON o.id=v.op_id WHERE v.project_id=? AND v.name=? ORDER BY v.id DESC", p.I("id"), name)
		if err != nil {
			return err
		}
		if len(vs) == 0 {
			return platform.ErrNotFound
		}
		f := s.file(p.I("id"), name)
		if f != nil {
			f["Shown"] = visible(f.S("content"))
			f["Changed"] = f.S("Shown") != f.S("content")
		}
		return c.Render("file", Row{"Title": visible(name), "Name": name, "Project": p, "File": f, "Versions": vs, "Edit": c.F("edit") == "1" && c.Can("editor") && f != nil && f.B("stored")})
	})
	a.Member("POST /app/projects/{id}/file", "editor", func(c *Ctx) error {
		p, err := s.project(c)
		if err != nil {
			return err
		}
		name, err := wire.CleanPath(c.F("name"))
		if err != nil {
			return platform.UserError(upper(err.Error()) + ".")
		}
		if wire.Private(name) {
			return platform.UserError("Files with this name usually hold secrets. Create them on the machine itself, they are never sent here.")
		}
		f := s.file(p.I("id"), name)
		if f.I("id") != int64From(c.F("base")) {
			return platform.UserError("This file has changed or already exists. Open it again and repeat your change.")
		}
		content := strings.ReplaceAll(c.R.FormValue("content"), "\r\n", "\n")
		if len(content) > wire.MaxText {
			return platform.UserError("The file is larger than 256 KB.")
		}
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		if _, err := s.fileOp(c.WSID(), c.UID(), p, "Save "+name, []wire.File{{Path: name, Content: content}}); err != nil {
			return err
		}
		c.Audit("file.save", p.S("name")+": "+name)
		return c.Go(fmt.Sprintf("/app/projects/%d", p.I("id")), "The runner will save "+name+".")
	})
	a.Member("POST /app/projects/{id}/file/delete", "editor", func(c *Ctx) error {
		p, err := s.project(c)
		if err != nil {
			return err
		}
		f := s.file(p.I("id"), c.F("name"))
		if f == nil {
			return platform.ErrNotFound
		}
		if _, err := s.fileOp(c.WSID(), c.UID(), p, "Delete "+f.S("name"), []wire.File{{Path: f.S("name"), Delete: true}}); err != nil {
			return err
		}
		c.Audit("file.delete", p.S("name")+": "+f.S("name"))
		return c.Go(fmt.Sprintf("/app/projects/%d", p.I("id")), "The runner will delete "+f.S("name")+". Earlier versions stay here.")
	})
	a.Member("GET /app/versions/{id}", "viewer", func(c *Ctx) error {
		v, err := a.Record("versions", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		s.withDiff(v)
		p, err := a.Record("projects", c.WSID(), v.I("project_id"))
		if err != nil {
			return err
		}
		return c.Render("version", Row{"Title": visible(v.S("name")), "V": v, "Text": visible(v.S("content")), "Project": p, "FileLink": page(p, v.S("name")), "Newest": a.DB.Int("SELECT MAX(id) FROM versions WHERE project_id=? AND name=?", p.I("id"), v.S("name")) == v.I("id")})
	})
	a.Member("POST /app/versions/{id}/restore", "editor", func(c *Ctx) error {
		v, err := a.Record("versions", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		if !v.B("stored") {
			return platform.UserError("The text of this version is not stored.")
		}
		p, err := a.Record("projects", c.WSID(), v.I("project_id"))
		if err != nil {
			return err
		}
		if _, err := s.fileOp(c.WSID(), c.UID(), p, "Restore "+v.S("name"), []wire.File{{Path: v.S("name"), Content: v.S("content")}}); err != nil {
			return err
		}
		c.Audit("file.restore", p.S("name")+": "+v.S("name"))
		return c.Go(fmt.Sprintf("/app/projects/%d", p.I("id")), "The runner will restore "+v.S("name")+".")
	})
}

func int64From(v string) int64 { return Row{"n": v}.I("n") }

func (s *service) showProject(c *Ctx, p Row) error {
	fs, err := s.current(p.I("id"), 0, false)
	if err != nil {
		return err
	}
	for _, f := range fs {
		f["Shown"] = visible(f.S("name"))
	}
	js, _ := s.a.DB.All(jobList+" AND j.project_id=? ORDER BY j.created_at DESC,j.id DESC LIMIT 10", c.WSID(), p.I("id"))
	ch, _ := s.a.DB.All("SELECT o.*,u.name AS person,(SELECT COUNT(*) FROM versions WHERE op_id=o.id) AS files_n FROM ops o LEFT JOIN users u ON u.id=o.user_id WHERE o.project_id=? AND o.changed>0 ORDER BY o.id DESC LIMIT 10", p.I("id"))
	for _, o := range ch {
		s.dress(o)
	}
	wait, _ := s.a.DB.All("SELECT * FROM ops WHERE project_id=? AND job_id=0 AND test=0 AND (status IN('queued','running') OR status='done' AND outcome<>'ok' AND finished_at>?) ORDER BY id DESC LIMIT 5", p.I("id"), platform.Now()-600)
	for _, o := range wait {
		s.dress(o)
	}
	rules, _ := parseRules(p.S("allow"))
	return c.Render("project", Row{"Title": p.S("name"), "Project": p, "Files": fs, "Jobs": js, "Changes": ch, "Waiting": wait, "Rules": rules, "Runner": s.runnerState(p.I("runner_id")), "Model": s.model(c.WSID()).Ready(), "Write": c.Can("editor"), "Boss": c.Can("manager")})
}

// toolRoutes serves instruments, runbooks and runner keys.
func (s *service) toolRoutes() {
	a := s.a
	rec := func(c *Ctx, table string) (Row, error) { return a.Record(table, c.WSID(), c.ID("id")) }
	place := func(c *Ctx) (Row, error) {
		p, err := a.Record("projects", c.WSID(), int64From(c.F("project")))
		if err != nil {
			return nil, platform.UserError("Choose a project.")
		}
		return p, nil
	}
	a.Member("POST /app/instruments/{id}/test", "editor", func(c *Ctx) error {
		in, err := rec(c, "instruments")
		if err != nil {
			return err
		}
		p, err := place(c)
		if err != nil {
			return err
		}
		given, err := parsePairs(in.S("test_values"))
		if err != nil {
			return platform.UserError(upper(err.Error()) + ".")
		}
		if _, err := s.useInstrument(c.WSID(), c.UID(), in, p, given, true); err != nil {
			return err
		}
		c.Audit("instrument.test", in.S("name"))
		return c.Go("/app/instruments/"+in.S("id"), "The test is on its way to the runner.")
	})
	a.Member("POST /app/instruments/{id}/approve", "manager", func(c *Ctx) error {
		in, err := rec(c, "instruments")
		if err != nil {
			return err
		}
		// the version that the page showed must be the one that is approved
		n, err := a.DB.Changed("UPDATE instruments SET status='approved',updated_at=? WHERE id=? AND version=? AND tested='passed' AND status<>'approved'", platform.Now(), in.I("id"), int64From(c.F("version")))
		if err != nil {
			return err
		}
		if n == 0 {
			return platform.UserError("Only the version that passed its test can be approved. Look at the script again.")
		}
		c.Audit("instrument.approve", in.S("name"))
		return c.Go("/app/instruments/"+in.S("id"), "Approved. Agents and people can use it now.")
	})
	a.Member("POST /app/instruments/{id}/retire", "manager", func(c *Ctx) error {
		in, err := rec(c, "instruments")
		if err != nil {
			return err
		}
		if _, err := a.DB.Run("UPDATE instruments SET status='retired' WHERE id=?", in.I("id")); err != nil {
			return err
		}
		c.Audit("instrument.retire", in.S("name"))
		return c.Go("/app/instruments/"+in.S("id"), "Retired. Nobody can use it until it is approved again.")
	})
	a.Member("POST /app/instruments/{id}/use", "editor", func(c *Ctx) error {
		in, err := rec(c, "instruments")
		if err != nil {
			return err
		}
		if in.S("status") != "approved" {
			return platform.UserError("This instrument is not approved.")
		}
		p, err := place(c)
		if err != nil {
			return err
		}
		ps, err := parseParams(in.S("params"))
		if err != nil {
			return platform.UserError(upper(err.Error()) + ".")
		}
		given := map[string]string{}
		for _, x := range ps {
			given[x.Name] = c.F("v_" + x.Name)
		}
		job, err := s.useInstrument(c.WSID(), c.UID(), in, p, given, false)
		if err != nil {
			return err
		}
		c.Audit("instrument.use", in.S("name"))
		return c.Go(fmt.Sprintf("/app/jobs/%d", job), "")
	})
	a.Member("POST /app/runbooks/{id}/start", "editor", func(c *Ctx) error {
		rb, err := rec(c, "runbooks")
		if err != nil {
			return err
		}
		p, err := place(c)
		if err != nil {
			return err
		}
		job, err := s.startRunbook(c.WSID(), c.UID(), rb, p)
		if err != nil {
			return err
		}
		c.Audit("runbook.start", rb.S("name"))
		return c.Go(fmt.Sprintf("/app/jobs/%d", job), "")
	})
	a.Member("POST /app/runners/{id}/key", "manager", func(c *Ctx) error {
		r, err := rec(c, "runners")
		if err != nil {
			return err
		}
		if err := s.revoke(c.WSID(), r.I("id")); err != nil {
			return err
		}
		key := "hr_" + platform.Token(24)
		if _, err := a.DB.Insert("runner_keys", Row{"runner_id": r.I("id"), "workspace_id": c.WSID(), "hash": platform.Hash(key), "prefix": key[:9], "created_by": c.UID(), "created_at": platform.Now()}); err != nil {
			return err
		}
		c.Audit("runner.key", r.S("name"))
		return s.runnerPage(c, r, key)
	})
	a.Member("POST /app/runners/{id}/revoke", "manager", func(c *Ctx) error {
		r, err := rec(c, "runners")
		if err != nil {
			return err
		}
		if err := s.revoke(c.WSID(), r.I("id")); err != nil {
			return err
		}
		c.Audit("runner.revoke", r.S("name"))
		return c.Go("/app/runners/"+r.S("id"), "The key is revoked. The runner program ends itself, together with any command it runs.")
	})
}

func (s *service) showInstrument(c *Ctx, in Row) error {
	ps, _ := parseParams(in.S("params"))
	last, _ := s.a.DB.One("SELECT * FROM ops WHERE instrument_id=? AND test=1 ORDER BY id DESC LIMIT 1", in.I("id"))
	if last != nil {
		s.dress(last)
		last["Old"] = last.I("instrument_version") != in.I("version")
	}
	uses, _ := s.a.DB.All("SELECT o.*,p.name AS project,u.name AS person,a.name AS agent FROM ops o LEFT JOIN projects p ON p.id=o.project_id LEFT JOIN users u ON u.id=o.user_id LEFT JOIN agents a ON a.id=o.agent_id WHERE o.instrument_id=? AND o.test=0 ORDER BY o.id DESC LIMIT 8", in.I("id"))
	for _, o := range uses {
		s.dress(o)
	}
	return c.Render("instrument", Row{"Title": in.S("name"), "In": in, "Script": visible(in.S("script")), "Params": ps, "Last": last, "Uses": uses, "Projects": s.projects(c.WSID()), "Write": c.Can("editor"), "Boss": c.Can("manager")})
}

func (s *service) showRunbook(c *Ctx, r Row) error {
	st, err := parseRunbook(r.S("steps"))
	if err != nil {
		st = nil
	}
	js, _ := s.a.DB.All(jobList+" AND j.kind='runbook' AND j.goal=? ORDER BY j.created_at DESC,j.id DESC LIMIT 8", c.WSID(), r.S("name"))
	return c.Render("runbook", Row{"Title": r.S("name"), "Rec": r, "Stages": st, "Jobs": js, "Projects": s.projects(c.WSID()), "Write": c.Can("editor")})
}

func (s *service) showRunner(c *Ctx, r Row) error { return s.runnerPage(c, r, "") }

func (s *service) runnerPage(c *Ctx, r Row, secret string) error {
	k, _ := s.a.DB.One("SELECT k.*,u.name AS person FROM runner_keys k LEFT JOIN users u ON u.id=k.created_by WHERE k.runner_id=? AND k.revoked_at=0 ORDER BY k.id DESC LIMIT 1", r.I("id"))
	ps, _ := s.a.DB.All("SELECT id,name FROM projects WHERE runner_id=? ORDER BY name", r.I("id"))
	last, _ := s.a.DB.All("SELECT o.*,p.name AS project FROM ops o LEFT JOIN projects p ON p.id=o.project_id WHERE o.runner_id=? ORDER BY o.id DESC LIMIT 12", r.I("id"))
	for _, o := range last {
		s.dress(o)
	}
	return c.Render("runner", Row{"Title": r.S("name"), "Rec": s.runnerState(r.I("id")), "Key": k, "Secret": secret, "Base": s.a.Cfg.BaseURL, "Projects": ps, "Last": last, "Boss": c.Can("manager")})
}

// api adds the REST routes for jobs. Approvals are left out on purpose: they belong to people.
func (s *service) api() {
	a := s.a
	clean := func(o Row) Row {
		return Row{"id": o["id"], "agent_id": o["agent_id"], "kind": o["kind"], "title": o["title"], "command": o["command"], "reason": o["reason"], "status": o["status"], "outcome": o["outcome"], "exit_code": o["exit_code"], "output": o["output"], "note": o["note"], "millis": o["millis"], "changed_files": o["changed"], "created_at": o["created_at"], "finished_at": o["finished_at"]}
	}
	a.API("GET /api/v1/jobs", "viewer", func(c *Ctx) error {
		rs, err := a.DB.All("SELECT id,project_id,kind,goal,status,answer,error,tokens,created_at,finished_at FROM jobs WHERE workspace_id=? ORDER BY id DESC LIMIT 50", c.WSID())
		if err != nil {
			return err
		}
		return c.JSON(200, Row{"data": rs})
	})
	a.API("GET /api/v1/jobs/{id}", "viewer", func(c *Ctx) error {
		j, err := a.Record("jobs", c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		as, _ := a.DB.All("SELECT id,parent_id,role,name,goal,status,steps,tokens,answer,created_at,finished_at FROM agents WHERE job_id=? ORDER BY id", j.I("id"))
		os, _ := a.DB.All("SELECT * FROM ops WHERE job_id=? ORDER BY id", j.I("id"))
		for i, o := range os {
			os[i] = clean(o)
		}
		return c.JSON(200, Row{"job": j, "agents": as, "steps": os})
	})
	a.API("POST /api/v1/jobs", "editor", func(c *Ctx) error {
		var in struct {
			Project int64  `json:"project_id"`
			Goal    string `json:"goal"`
		}
		if json.NewDecoder(c.R.Body).Decode(&in) != nil {
			return platform.UserError("Send a JSON object with project_id and goal.")
		}
		p, err := a.Record("projects", c.WSID(), in.Project)
		if err != nil {
			return platform.UserError("The project does not exist.")
		}
		id, err := s.startAgentJob(c.WSID(), c.UID(), p, in.Goal)
		if err != nil {
			return err
		}
		return c.JSON(202, Row{"id": id, "status": "running", "url": fmt.Sprintf("%s/api/v1/jobs/%d", a.Cfg.BaseURL, id)})
	})
	for _, do := range []string{"pause", "resume", "stop"} {
		a.API("POST /api/v1/jobs/{id}/"+do, "editor", func(c *Ctx) error {
			if err := s.jobDo(c.WSID(), c.ID("id"), c.UID(), do); err != nil {
				return err
			}
			j, err := a.Record("jobs", c.WSID(), c.ID("id"))
			if err != nil {
				return err
			}
			return c.JSON(200, Row{"id": j["id"], "status": j["status"]})
		})
	}
	a.API("POST /api/v1/jobs/{id}/note", "editor", func(c *Ctx) error {
		var in struct {
			Agent int64  `json:"agent_id"`
			Text  string `json:"text"`
		}
		if json.NewDecoder(c.R.Body).Decode(&in) != nil {
			return platform.UserError("Send a JSON object with a text.")
		}
		if err := s.correct(c.WSID(), c.ID("id"), in.Agent, c.UID(), in.Text); err != nil {
			return err
		}
		return c.JSON(200, Row{"ok": true})
	})
}
