package app

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/agent"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

//go:embed demo/orders.py.txt
var demoScript string

//go:embed demo/orders.csv
var demoData string

//go:embed demo/test_orders.py.txt
var demoTest string

// Seed fills the demo workspace. The records show how finished and waiting work looks:
// no command was run for them, and no runner is connected.
func Seed(a *platform.App, ws, owner int64) error {
	var first error
	now := platform.Now()
	add := func(table string, ago int64, r Row) int64 {
		r["workspace_id"], r["created_at"] = ws, now-ago
		if table == "turns" {
			delete(r, "workspace_id")
		}
		id, err := a.DB.Insert(table, r)
		if err != nil && first == nil {
			first = err
		}
		return id
	}
	rec := func(table string, ago int64, r Row) int64 {
		r["created_by"], r["updated_at"] = owner, now-ago
		return add(table, ago, r)
	}
	person := func(mail string) int64 { return a.DB.Int("SELECT id FROM users WHERE email=?", mail) }
	editor, manager := person("editor@demo.test"), person("manager@demo.test")
	for _, r := range roles {
		c := Row{}
		for k, v := range r {
			c[k] = v
		}
		rec("prompts", 900000, c)
	}
	box := rec("runners", 900000, Row{"name": "Workshop server", "note": "Virtual machine in the office. Holds copies of test data only.", "mode": "bwrap", "host": "workshop-01", "last_seen": now - 7200})
	shop := rec("projects", 800000, Row{"name": "Order totals", "runner_id": box, "about": "A small Python program that adds up orders per customer. Accounting reads the result every morning.\nTests: python3 -m unittest tests/test_orders.py\nDo not change the files in data.", "allow": "ls *\ngit status\npython3 -m unittest tests/test_orders.py\ninstrument:csv_columns", "ask_files": 1, "seconds": 120, "output_kb": 256, "max_steps": 20, "max_agents": 6})
	rec("projects", 400000, Row{"name": "Website texts", "runner_id": box, "about": "Texts of the public website in Markdown.", "ask_files": 0, "allow": "ls *\nwc *", "seconds": 60, "output_kb": 128, "max_steps": 15, "max_agents": 3})
	columns := rec("instruments", 500000, Row{"name": "csv_columns", "purpose": "Shows the columns and the number of rows of a CSV file", "params": "FILE: path of the CSV file", "script": "head -n 1 \"$P_FILE\"\nprintf 'rows: '\ntail -n +2 \"$P_FILE\" | grep -c .", "test_values": "FILE=data/orders.csv", "test_expect": "rows: 7", "status": "approved", "tested": "passed", "version": 2})
	rec("instruments", 1300, Row{"name": "odd_numbers", "purpose": "Finds values in a CSV column that are not plain numbers", "params": "FILE: path of the CSV file\nCOLUMN=3: number of the column", "script": "python3 - \"$P_FILE\" \"$P_COLUMN\" <<'PY'\nimport csv, sys\nwith open(sys.argv[1], newline=\"\") as f:\n    for i, row in enumerate(csv.reader(f), 1):\n        v = row[int(sys.argv[2]) - 1]\n        try:\n            float(v)\n        except ValueError:\n            if i > 1:\n                print(f\"line {i}: {v}\")\nPY", "test_values": "FILE=data/orders.csv", "test_expect": "line 4: 1,250.00", "status": "proposed", "version": 1, "proposed_by": "Data check, job 1"})
	rec("runbooks", 300000, Row{"name": "Morning check of the totals", "purpose": "When accounting reports a missing order", "steps": "Is the file there, and is it from today\n$ ls -l data\n\nHow many rows does it have\n! csv_columns FILE=data/orders.csv\n\nAdd up the orders and look for skipped ones\n$ python3 orders.py data/orders.csv\n\nRun the tests\n$ python3 -m unittest tests/test_orders.py"})
	rec("runbooks", 200000, Row{"name": "Look around", "purpose": "A first look at a machine and a project folder", "steps": "Which system is this\n$ uname -a\n\nWhat is in the folder\n$ ls -la\n\nHow much space is left\n$ df -h ."})

	event := func(ago, job, agent, user, op int64, kind, text string) {
		add("events", ago, Row{"job_id": job, "agent_id": agent, "user_id": user, "op_id": op, "kind": kind, "text": text})
	}
	version := func(ago, op int64, name, text string) {
		add("versions", ago, Row{"project_id": shop, "op_id": op, "name": name, "hash": platform.Hash(text), "size": len(text), "stored": 1, "content": text, "oldest": 1})
	}
	next := strings.Replace(demoScript, `float(row["amount"])`, `float(row["amount"].replace(",", ""))`, 1)
	tool := func(id, name string, args map[string]string) agent.ToolCall {
		c := agent.ToolCall{ID: id, Type: "function"}
		c.Function.Name, c.Function.Arguments = name, toJSON(args)
		return c
	}
	calls := func(ago, agentID int64, cs ...agent.ToolCall) {
		add("turns", ago, Row{"agent_id": agentID, "role": "assistant", "content": "", "calls": toJSON(cs)})
	}
	op := func(ago, job, agent int64, r Row) int64 {
		o := Row{"project_id": shop, "job_id": job, "agent_id": agent, "kind": "exec", "status": "done", "outcome": "ok", "runner_id": box, "started_at": now - ago, "finished_at": now - ago + 1, "millis": 38}
		for k, v := range r {
			o[k] = v
		}
		if agent > 0 {
			o["call_id"] = fmt.Sprintf("demo_%d", ago)
		}
		id := add("ops", ago, o)
		if agent > 0 {
			name, args := "run_command", map[string]string{"command": o.S("command"), "reason": o.S("reason")}
			if o.S("original") != "" {
				args["command"] = o.S("original")
			}
			if o.I("instrument_id") > 0 {
				name, args = "use_instrument", map[string]string{"name": "csv_columns", "values": "FILE=data/orders.csv", "reason": o.S("reason")}
			}
			if o.S("kind") == "write" {
				name, args = "write_file", map[string]string{"path": "orders.py", "content": next, "reason": o.S("reason")}
			}
			calls(ago, agent, tool(o.S("call_id"), name, args))
			if o.S("status") == "done" {
				add("turns", ago, Row{"agent_id": agent, "role": "tool", "call_id": o.S("call_id"), "content": (&service{a: a}).told(o)})
			}
		}
		event(ago, job, agent, o.I("user_id"), id, "op", "")
		return id
	}

	// the first look at the folder
	files := add("ops", 700000, Row{"project_id": shop, "kind": "scan", "title": "Read the project folder", "status": "done", "outcome": "ok", "user_id": manager, "runner_id": box, "changed": 3, "millis": 14, "started_at": now - 700000, "finished_at": now - 700000})
	version(700000, files, "data/orders.csv", demoData)
	version(700000, files, "orders.py", demoScript)
	version(700000, files, "tests/test_orders.py", demoTest)

	// a job in progress with a tree of agents
	goal := "Accounting misses two orders in the totals. Find out why, fix it and prove it with a test."
	job := add("jobs", 1500, Row{"project_id": shop, "user_id": owner, "goal": goal, "status": "running", "tokens": 41870})
	member := func(ago, parent int64, role, name, goal, status, answer string, depth, steps, tokens int64) int64 {
		r := Row{"job_id": job, "parent_id": parent, "role": role, "name": name, "goal": goal, "status": status, "answer": answer, "depth": depth, "steps": steps, "tokens": tokens, "max_steps": 20, "call_id": "demo_" + name}
		if status == "waiting" {
			r["open"] = 1
		} else {
			r["finished_at"] = now - ago + 200
		}
		if parent > 0 {
			calls(ago, parent, tool("demo_"+name, "delegate", map[string]string{"role": role, "name": name, "goal": goal}))
		}
		id := add("agents", ago, r)
		event(ago, job, id, 0, 0, "goal", goal)
		add("turns", ago, Row{"agent_id": id, "role": "user", "content": goal})
		return id
	}
	lead := member(1500, 0, "lead", "Lead", goal, "waiting", "", 0, 4, 16240)
	event(1480, job, lead, 0, 0, "thought", "I will let someone look at the data while I run the program once.")
	op(1470, job, lead, Row{"command": "python3 orders.py data/orders.csv", "reason": "See what the program reports today", "approved_by": owner, "output": "Bergmann        257.90\nLindqvist       470.95\nOkafor           89.50\n5 orders read, 2 skipped\n", "millis": 41})
	report := "Two rows cannot be read as a number: line 4 (1,250.00) and line 6 (3,100.00). Both amounts have a comma between the thousands. orders.py catches the ValueError and only counts it."
	reader := member(1430, lead, "checker", "Data check", "Look through data/orders.csv and report every row whose amount is not a plain number. Change nothing.", "done", report, 1, 3, 7310)
	op(1410, job, reader, Row{"title": "csv_columns FILE=data/orders.csv", "command": "head -n 1 \"$P_FILE\"\nprintf 'rows: '\ntail -n +2 \"$P_FILE\" | grep -c .", "instrument_id": columns, "instrument_version": 2, "params": `{"P_FILE":"data/orders.csv"}`, "rule": "instrument:csv_columns", "output": "id,customer,amount\nrows: 7\n", "millis": 12, "reason": "Learn the columns and the number of rows"})
	op(1360, job, reader, Row{"command": "grep -n '\"' data/orders.csv", "original": "cat data/orders.csv", "reason": "Look for quoted amounts", "approved_by": editor, "output": "4:1003,Bergmann,\"1,250.00\"\n6:1005,Okafor,\"3,100.00\"\n", "millis": 9})
	event(1290, job, reader, 0, 0, "answer", report)
	add("turns", 1290, Row{"agent_id": reader, "role": "assistant", "content": report})
	add("turns", 1290, Row{"agent_id": lead, "role": "tool", "call_id": "demo_Data check", "content": "The sub-agent Data check finished and reports:\n" + report})
	add("turns", 1240, Row{"agent_id": lead, "role": "user", "content": "Correction from a person: Keep the change small, please. Accounting compares the output line by line."})
	event(1240, job, lead, manager, 0, "note", "Keep the change small, please. Accounting compares the output line by line.")
	event(1200, job, lead, 0, 0, "thought", "The cause is clear. One agent changes orders.py, another one writes the test and tries to break it.")
	builder := member(1180, lead, "builder", "Fix", "In orders.py, accept amounts with a comma between the thousands, such as 1,250.00. Do not change the output format.", "waiting", "", 1, 2, 9120)
	event(1175, job, builder, 0, 0, "read", "orders.py")
	op(1100, job, builder, Row{"kind": "write", "title": "Write orders.py", "files": toJSON([]wire.File{{Path: "orders.py", Content: next}}), "status": "pending", "outcome": "", "reason": "Accept a comma between the thousands", "started_at": 0, "finished_at": 0, "millis": 0, "runner_id": 0})
	tester := member(1178, lead, "checker", "Test", "Run the tests of the project and say which cases for amounts are missing.", "waiting", "", 1, 2, 9200)
	op(1090, job, tester, Row{"command": "python3 -m unittest tests/test_orders.py", "reason": "See whether the tests pass today", "rule": "python3 -m unittest tests/test_orders.py", "output": ".\n----------------------------------------------------------------------\nRan 1 test in 0.000s\n\nOK\n", "millis": 64})
	op(1060, job, tester, Row{"command": "printf 'id,customer,amount\\n1,A,\\n2,B,-5\\n3,C,1.250.00\\n' > /tmp/odd.csv && python3 orders.py /tmp/odd.csv", "reason": "Try an empty, a negative and a wrongly written amount", "status": "pending", "outcome": "", "started_at": 0, "finished_at": 0, "millis": 0, "runner_id": 0})

	// a terminal that a person opened
	term := add("jobs", 180000, Row{"project_id": shop, "user_id": editor, "kind": "terminal", "goal": "Terminal in Order totals", "status": "done", "answer": "The terminal was closed.", "finished_at": now - 179000})
	op(180000, term, 0, Row{"user_id": editor, "approved_by": editor, "command": "wc -l orders.py data/orders.csv", "output": "  28 orders.py\n   8 data/orders.csv\n  36 total\n", "millis": 7})
	op(179900, term, 0, Row{"user_id": editor, "approved_by": editor, "command": "python3 orders.py", "outcome": "error", "exit_code": 1, "output": "Traceback (most recent call last):\n  File \"/work/orders.py\", line 25, in <module>\n    orders, skipped = read_orders(sys.argv[1])\n                                  ~~~~~~~~^^^\nIndexError: list index out of range\n", "millis": 33})

	// a finished runbook
	rb := add("jobs", 90000, Row{"project_id": shop, "user_id": editor, "kind": "runbook", "goal": "Morning check of the totals", "status": "done", "answer": "4 of 4 steps ran, 4 without an error.", "finished_at": now - 89600})
	op(90000, rb, 0, Row{"user_id": editor, "approved_by": editor, "command": "ls -l data", "reason": "Is the file there, and is it from today", "output": "total 4\n-rw-r--r-- 1 1000 1001 173 Dec 24 05:00 orders.csv\n", "millis": 8})
	op(89900, rb, 0, Row{"user_id": editor, "approved_by": editor, "title": "csv_columns FILE=data/orders.csv", "command": "head -n 1 \"$P_FILE\"\nprintf 'rows: '\ntail -n +2 \"$P_FILE\" | grep -c .", "instrument_id": columns, "instrument_version": 2, "reason": "How many rows does it have", "output": "id,customer,amount\nrows: 7\n", "millis": 11})
	op(89800, rb, 0, Row{"user_id": editor, "approved_by": editor, "command": "python3 orders.py data/orders.csv", "reason": "Add up the orders and look for skipped ones", "output": "Bergmann        257.90\nLindqvist       470.95\nOkafor           89.50\n5 orders read, 2 skipped\n", "millis": 40})
	op(89700, rb, 0, Row{"user_id": editor, "approved_by": editor, "command": "python3 -m unittest tests/test_orders.py", "reason": "Run the tests", "output": ".\n----------------------------------------------------------------------\nRan 1 test in 0.000s\n\nOK\n", "millis": 61})

	for _, p := range [][3]string{
		{"why-every-command-waits", "Why every command waits for a person", "An allow list is easy to write and hard to write well. This is why Handrail starts with an empty one.\n\nA program that looks harmless may run files that an agent has just written: `make`, a test runner and a package manager all do. So Handrail lets only plain words pass a rule. Pipes, quotes, variables and paths outside the project always ask.\n\nStart with nothing on the list. Add a command when you have approved it for the fifth time and still think it is harmless."},
		{"where-commands-run", "Choosing a place for the runner", "The website never runs a command. The runner does, on a machine that you pick.\n\nUse a container or bubblewrap for daily work. Commands then see the project folder and nothing else of yours, and they have no network unless you open it.\n\nThe folder mode has no walls. It suits a virtual machine that you can throw away, and nothing else."},
	} {
		if _, err := a.DB.Insert("posts", Row{"slug": p[0], "title": p[1], "summary": platform.Trunc(150, strings.Split(p[2], "\n")[0]), "body": p[2], "created_at": now - 200000}); err != nil && first == nil {
			first = err
		}
	}
	a.Meter(ws, "commands", 212)
	a.Meter(ws, "turns", 148)
	return first
}
