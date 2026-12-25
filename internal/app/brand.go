// Package app contains the product modules.
package app

import "github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"

// Brand is the product description used on every page.
var Brand = platform.Brand{
	Name: "Handrail", Tagline: "Agents at the terminal, your hand on the rail",
	Description: "Handrail is a self-hosted workplace for AI agents that use a terminal. Watch the whole tree of agents, read every command with its output, and approve, correct or stop at any moment.",
	Repo:        "https://github.com/imranbru99/agent-zero-alternative-source-code",
	Features: []platform.Feature{
		{Icon: "share", Title: "A live tree of agents", Text: "The main agent hands parts to sub-agents, each with its own goal and role. You see who works, who waits and who needs you."},
		{Icon: "code", Title: "Nothing happens off screen", Text: "Every command appears with its reason, its output, its exit code and the files it changed. The full conversation of each agent is one click away."},
		{Icon: "check", Title: "You decide before it runs", Text: "Every command waits for a person. Approve it, change it first, or refuse it with a correction. Harmless commands can go on an allow list per project."},
		{Icon: "chat", Title: "Step in at any moment", Text: "Pause the job, type a command yourself, correct one agent, stop another, then let them go on."},
		{Icon: "bolt", Title: "Instruments that people approve", Text: "Agents can propose a script they keep needing. It has values and a test, and it works only after the test has passed and a manager has said yes."},
		{Icon: "clock", Title: "Every file can come back", Text: "See what each step changed, line by line. Restore one file or the whole project to the state before a step."},
		{Icon: "cpu", Title: "The server runs nothing", Text: "Commands run through a separate program on a machine you choose, in a container or a bubblewrap sandbox, with limits for time, output and processes."},
		{Icon: "list", Title: "Useful without a model", Text: "Open a terminal in the browser, run instruments, or work through a runbook step by step with a colleague watching."},
	},
	FAQ: []platform.QA{
		{Q: "Where do commands run?", A: "On a machine where you start the runner, a small program from the same repository. It connects outward to Handrail with its own key. The web server has no way to run a command, and without a runner nothing runs."},
		{Q: "Is it safe?", A: "It is as safe as the place where the runner works. In a container or a bubblewrap sandbox, commands see only the project folder and have no network unless you allow it. The folder mode does not isolate anything and belongs on a machine that holds nothing of value."},
		{Q: "Do I need a language model?", A: "For agents, yes: any endpoint that follows the OpenAI format with tool calls. Terminals, instruments, runbooks, file history and restore work without one."},
		{Q: "Can an agent approve its own commands?", A: "No. Only people can approve, in the panel. The API can start, pause, stop and correct jobs, but it cannot approve a command."},
		{Q: "What can go on the allow list?", A: "Commands made of plain words that stay inside the project. Anything with a pipe, a quote, a variable or an outside path always asks. Be careful with programs that run project files, such as make, because an agent can write those files."},
		{Q: "Is Handrail the same as Agent Zero?", A: "No. It is an independent project with its own code and has no connection to Agent Zero."},
	},
	Plans: []platform.Plan{
		{Key: "free", Name: "Workbench", Blurb: "For one person and one machine.", Limits: map[string]int64{"commands": 300, "turns": 300, "projects": 3, "runners": 1, "seats": 2}, Perks: []string{"300 commands a month", "300 agent turns a month", "3 projects, 1 runner", "2 seats"}},
		{Key: "team", Name: "Workshop", Blurb: "For a team that shares machines.", Price: 4900, Limits: map[string]int64{"commands": 10000, "turns": 10000, "projects": 40, "runners": 10, "seats": 15}, Perks: []string{"10,000 commands a month", "10,000 agent turns a month", "40 projects, 10 runners", "15 seats"}},
		{Key: "org", Name: "Shipyard", Blurb: "For many teams and many machines.", Price: 24900, Limits: map[string]int64{"commands": -1, "turns": -1, "projects": -1, "runners": -1, "seats": -1}, Perks: []string{"Unlimited commands", "Unlimited agent turns", "Unlimited projects and runners", "Unlimited seats"}},
	},
	Nav: []platform.NavItem{
		{Href: "/app/jobs", Label: "Jobs", Icon: "code", Min: "viewer"}, {Href: "/app/projects", Label: "Projects", Icon: "folder", Min: "viewer"}, {Href: "/app/instruments", Label: "Instruments", Icon: "bolt", Min: "viewer"}, {Href: "/app/runbooks", Label: "Runbooks", Icon: "list", Min: "viewer"}, {Href: "/app/prompts", Label: "Roles", Icon: "brain", Min: "viewer"}, {Href: "/app/runners", Label: "Runners", Icon: "cpu", Min: "viewer"},
	},
	Metrics:   map[string]string{"commands": "commands", "turns": "agent turns"},
	About:     []string{"A handrail does not walk for you. It is there when a step is steep, and you can grip it at any time.", "We build for people who want to hand work at the terminal to an agent, but want to read what happens and keep the last word."},
	DocsIntro: "Start jobs, follow their steps and send corrections from other systems. Approval of commands stays with people in the panel.",
}
