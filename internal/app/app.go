package app

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
)

// Row is one database record.
type Row = platform.Row

// Ctx is one request.
type Ctx = platform.Ctx

type service struct {
	a      *platform.App
	mu     sync.Mutex // guards every change of state of jobs, agents and work
	wake   chan struct{}
	cancel map[int64]context.CancelFunc // model requests in progress, by agent
}

var roleRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,29}$`)

// Setup registers the modules and starts the background work.
func Setup(ctx context.Context, a *platform.App) error {
	s, err := newService(a)
	if err != nil {
		return err
	}
	for range 4 {
		go s.think(ctx)
	}
	a.Every(ctx, 10*time.Second, func(context.Context) { s.reap() })
	return nil
}

func newService(a *platform.App) (*service, error) {
	s := &service{a: a, wake: make(chan struct{}, 1), cancel: map[int64]context.CancelFunc{}}
	for _, r := range s.resources() {
		if err := a.AddResource(r); err != nil {
			return nil, err
		}
	}
	if _, err := a.DB.Exec(schema); err != nil {
		return nil, err
	}
	// turns that a restart interrupted are repeated
	if _, err := a.DB.Exec("UPDATE agents SET status='ready' WHERE status='thinking'"); err != nil {
		return nil, err
	}
	a.Dashboard = s.dashboard
	a.Starter = s.starter
	s.routes()
	s.runnerRoutes()
	s.api()
	return s, nil
}

func (s *service) resources() []*platform.Resource {
	unique := func(table string, c *Ctx, r Row) error {
		if s.a.DB.Int("SELECT COUNT(*) FROM "+table+" WHERE workspace_id=? AND name=? AND id<>?", c.WSID(), r.S("name"), r.I("id")) > 0 {
			return platform.UserError("This name is already used.")
		}
		return nil
	}
	say := func(err error) error { return platform.UserError(upper(err.Error()) + ".") }
	return []*platform.Resource{
		{Key: "runners", Title: "Runners", Singular: "runner", Icon: "cpu", Write: "manager", Limit: "runners",
			Desc: "A runner is a small program on a machine of yours. It connects to this server and carries out approved commands. This server never runs commands itself.",
			Fields: []platform.Field{
				{Name: "name", Label: "Name", Type: "text", Required: true, List: true, Help: "For example the machine it runs on."},
				{Name: "note", Label: "Note", Type: "textarea"},
				{Name: "mode", Label: "Isolation", Type: "text", Internal: true, List: true},
				{Name: "host", Label: "Machine", Type: "text", Internal: true, List: true},
				{Name: "network", Label: "Network for commands", Type: "bool", Internal: true},
				{Name: "last_seen", Label: "Last seen", Type: "number", Internal: true},
			},
			Show: s.showRunner,
		},
		{Key: "projects", Title: "Projects", Singular: "project", Icon: "folder", Write: "manager", Limit: "projects",
			Desc: "A project is one folder on a runner, with its own rules about what may happen without asking.",
			Fields: []platform.Field{
				{Name: "name", Label: "Name", Type: "text", Required: true, List: true},
				{Name: "about", Label: "What agents should know", Type: "textarea", Help: "What the project is, how it is built and tested, and what to leave alone."},
				{Name: "runner_id", Label: "Runner", Type: "ref", Ref: "runners", List: true, Help: "The machine that holds the folder. After a change of runner, the folder starts empty there."},
				{Name: "allow", Label: "Commands that may run without asking", Type: "textarea", Help: "One per line, for example: ls * or git status. Use instrument:NAME for an approved instrument. An empty list asks every time. Commands with pipes, quotes, variables or paths outside the project always ask. Take care with programs that run project files, such as make, npm or go test: an agent can write those files."},
				{Name: "ask_files", Label: "Ask before an agent changes a file", Type: "bool", Default: "1"},
				{Name: "seconds", Label: "Longest time for a command in seconds", Type: "number", Default: "120"},
				{Name: "output_kb", Label: "Largest output of a command in KB", Type: "number", Default: "256"},
				{Name: "max_steps", Label: "Most turns for one agent", Type: "number", Default: "20"},
				{Name: "max_agents", Label: "Most agents in one job", Type: "number", Default: "6"},
			},
			Check: func(c *Ctx, r Row) error {
				if _, err := parseRules(r.S("allow")); err != nil {
					return say(err)
				}
				for k, m := range map[string]int64{"seconds": 3600, "output_kb": 1024, "max_steps": 200, "max_agents": 30} {
					if r.I(k) < 1 || r.I(k) > m {
						return platform.UserError(fmt.Sprintf("%s must be between 1 and %d.", map[string]string{"seconds": "The longest time", "output_kb": "The largest output", "max_steps": "The number of turns", "max_agents": "The number of agents"}[k], m))
					}
				}
				return unique("projects", c, r)
			},
			Saved: func(c *Ctx, id int64, _ bool) {
				if p, _ := s.a.Record("projects", c.WSID(), id); p != nil && p.I("runner_id") > 0 {
					s.scan(c.WSID(), c.UID(), id)
				}
			},
			Show: s.showProject,
		},
		{Key: "instruments", Title: "Instruments", Singular: "instrument", Icon: "bolt",
			Desc: "An instrument is a saved script with values and a test. Agents may propose one. It can be used after a test has passed and a manager has approved it.",
			Fields: []platform.Field{
				{Name: "name", Label: "Name", Type: "text", Required: true, List: true, Help: "Lower-case letters, digits and underscores."},
				{Name: "purpose", Label: "What it does", Type: "text", Required: true, List: true},
				{Name: "params", Label: "Values", Type: "textarea", Help: "One per line: NAME: description, or NAME=default: description. The script reads them as $P_NAME."},
				{Name: "script", Label: "Script", Type: "textarea", Required: true, Help: "Runs with sh in the project folder. Put values in double quotes, for example \"$P_FILE\"."},
				{Name: "test_values", Label: "Values for the test", Type: "textarea", Help: "One NAME=value per line. Choose values that do no harm."},
				{Name: "test_expect", Label: "Text that the test output must contain", Type: "text", Help: "Leave empty to check only the exit code."},
				{Name: "status", Label: "Status", Type: "select", Options: []string{"draft", "proposed", "approved", "retired"}, Internal: true, List: true},
				{Name: "tested", Label: "Test", Type: "text", Internal: true, List: true},
				{Name: "version", Label: "Version", Type: "number", Internal: true},
				{Name: "proposed_by", Label: "Proposed by", Type: "text", Internal: true},
			},
			Check: func(c *Ctx, r Row) error {
				if err := checkInstrument(r); err != nil {
					return say(err)
				}
				if err := unique("instruments", c, r); err != nil {
					return err
				}
				// every change needs a new test and a new approval
				v := s.a.DB.Int("SELECT version FROM instruments WHERE id=? AND workspace_id=?", r.I("id"), c.WSID())
				r["status"], r["tested"], r["version"] = "draft", "", v+1
				return nil
			},
			Show: s.showInstrument,
		},
		{Key: "runbooks", Title: "Runbooks", Singular: "runbook", Icon: "list",
			Desc: "A runbook is a list of steps that a person carries out one by one, with the result of each step in view. No language model is needed.",
			Fields: []platform.Field{
				{Name: "name", Label: "Name", Type: "text", Required: true, List: true},
				{Name: "purpose", Label: "When to use it", Type: "text", List: true},
				{Name: "steps", Label: "Steps", Type: "textarea", Required: true, Help: "A plain line is a title. A line that starts with $ is a command. A line that starts with ! uses an instrument, for example: ! count_lines FILE=notes.txt"},
			},
			Check: func(c *Ctx, r Row) error { _, err := parseRunbook(r.S("steps")); return err },
			Show:  s.showRunbook,
		},
		{Key: "prompts", Title: "Roles", Singular: "role", Icon: "brain", Write: "manager", Order: "name='lead' DESC,name",
			Desc: "Each agent works in a role. The prompt of the role is the first thing it reads, and the switches decide what it can do. Every job starts with the role lead.",
			Fields: []platform.Field{
				{Name: "name", Label: "Name", Type: "text", Required: true, List: true},
				{Name: "use_for", Label: "Use it for", Type: "text", List: true, Help: "The lead reads this when it chooses a role for a sub-agent."},
				{Name: "prompt", Label: "Prompt", Type: "textarea", Required: true},
				{Name: "can_run", Label: "May ask to run commands and use instruments", Type: "bool", List: true},
				{Name: "can_write", Label: "May ask to change files", Type: "bool", List: true},
				{Name: "can_delegate", Label: "May start sub-agents", Type: "bool", List: true},
			},
			Check: func(c *Ctx, r Row) error {
				if !roleRe.MatchString(r.S("name")) {
					return platform.UserError("Use a role name of 2 to 30 characters with lower-case letters, digits, - and _.")
				}
				return unique("prompts", c, r)
			},
		},
	}
}

var roles = []Row{
	{"name": "lead", "use_for": "Every job starts with this role", "can_run": 1, "can_write": 1, "can_delegate": 1, "prompt": "You lead the work on a computer task and answer for the result. First look at the files that matter. Keep small tasks to yourself. Give clearly separate parts to sub-agents, with a goal that stands on its own, and let someone other than the builder check the result.\n\nTake one step at a time, read the output before you go on, and change your plan when the output says so."},
	{"name": "builder", "use_for": "Writing and changing files, and running what is needed for that", "can_run": 1, "can_write": 1, "can_delegate": 0, "prompt": "You build exactly what your goal describes. Read a file before you replace it, keep changes small and keep the style that is already there. Run the shortest command that shows whether your change works."},
	{"name": "checker", "use_for": "Testing a result without changing it", "can_run": 1, "can_write": 0, "can_delegate": 0, "prompt": "You check the work of others and change nothing. Try to find out where it fails: empty input, wrong input, large input. Report each problem with the command that shows it, and say clearly what you did not test."},
	{"name": "reader", "use_for": "Reading files and explaining how they fit together", "can_run": 0, "can_write": 0, "can_delegate": 0, "prompt": "You read files and explain them. Name the file for everything you say. When the files do not answer the question, say so."},
}

// starter gives a new workspace its roles, one project and examples.
func (s *service) starter(ws, owner int64) error {
	base := func(r Row) Row {
		out := Row{"workspace_id": ws, "created_by": owner, "created_at": platform.Now(), "updated_at": platform.Now()}
		for k, v := range r {
			out[k] = v
		}
		return out
	}
	for _, r := range roles {
		if _, err := s.a.DB.Insert("prompts", base(r)); err != nil {
			return err
		}
	}
	if _, err := s.a.DB.Insert("projects", base(Row{"name": "First project", "about": "", "ask_files": 1, "seconds": 120, "output_kb": 256, "max_steps": 20, "max_agents": 6})); err != nil {
		return err
	}
	if _, err := s.a.DB.Insert("instruments", base(Row{"name": "largest_files", "purpose": "Lists the largest files of the project", "params": "COUNT=10: how many files", "script": "find . -type f -not -path './.git/*' -exec du -k {} + | sort -rn | head -n \"$P_COUNT\"", "test_values": "COUNT=3", "status": "draft", "version": 1})); err != nil {
		return err
	}
	_, err := s.a.DB.Insert("runbooks", base(Row{"name": "Look around", "purpose": "A first look at a machine and a project folder", "steps": "Which system is this\n$ uname -a\n\nWhat is in the folder\n$ ls -la\n\nHow much space is left\n$ df -h ."}))
	return err
}

// words that people read for the state of work.
func opWord(o Row) string {
	switch o.S("status") {
	case "pending":
		return "waits for approval"
	case "queued":
		return "waits for the runner"
	case "running":
		if o.B("stop") {
			return "is being stopped"
		}
		return "runs"
	case "rejected":
		return "refused"
	case "cancelled":
		return "withdrawn"
	}
	if o.S("kind") == "scan" && o.S("outcome") == "ok" {
		return "read"
	}
	if o.S("kind") != "exec" {
		return map[bool]string{true: "saved", false: "failed"}[o.S("outcome") == "ok"]
	}
	return "exit " + o.S("exit_code")
}

func seconds(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%d ms", ms)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(ms)/1000), ".0") + " s"
}
