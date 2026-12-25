# Handrail: open source Agent Zero alternative in Go

**Agents at the terminal, your hand on the rail.** Handrail is a self-hosted workplace for AI agents that use a terminal and files. You watch the whole tree of agents, read each command with its output, and approve, correct or stop at any moment.

![A job with its tree of agents, the terminal and a file change that waits for approval](docs/screenshots/job.jpg)

> **Read this first.** Handrail exists to run commands on a computer. The web server never runs them. A separate runner program does, and it is off until you start it. Do not start a runner on a machine with anything valuable unless commands run in a container. See [What is isolated and what is not](#what-is-isolated-and-what-is-not).

## What it does

- **Live tree of agents.** The lead agent hands parts to sub-agents. Each one has its own goal, role and state, and you can stop one without stopping the others.
- **Terminal with nothing hidden.** Every command with its reason, output, exit code and duration, while it runs. The full conversation of each agent is one click away.
- **Approval first.** Commands wait for a person. Approve, change the command, or refuse with a correction that the agent reads.
- **Step in.** Pause the job, type a command yourself, correct one agent, then let the work go on.
- **Instruments.** Saved scripts with named values and a test. Agents can propose one. It works only after its test has passed and a manager has approved that version.
- **Runbooks.** Written steps that you work through one at a time. Turn the commands of a finished job into a runbook with one click.
- **Files with history.** See what each step changed, line by line. Restore one file or the whole project to the state before a step.
- **Editable roles.** The prompts of lead, builder, checker and reader are plain text that you can change, and you can choose what each role may do.
- **Useful without a model.** Terminal, instruments, runbooks and file history work by hand.

## Screenshots

| | |
| --- | --- |
| ![Control room with everything that waits for approval](docs/screenshots/room.jpg) | ![Project with files, rules and limits](docs/screenshots/project.jpg) |
| ![Instrument proposed by an agent](docs/screenshots/instrument.jpg) | ![Runbook](docs/screenshots/runbook.jpg) |
| ![File changes of one step](docs/screenshots/changes.jpg) | ![Full conversation of an agent](docs/screenshots/agent.jpg) |
| ![Runner with its isolation](docs/screenshots/runner.jpg) | ![Public home page](docs/screenshots/home.jpg) |

<img src="docs/screenshots/mobile.jpg" alt="Job on a phone" width="300">

The screenshots show demo records. No model wrote them.

## How commands run

```
browser  <->  web server (stores, asks, shows)  <-  runner on a machine you choose  ->  sandbox  ->  command
```

1. Add a runner under **Runners** and create its key. The key is shown once and can be revoked at any time.
2. On a separate Linux machine, save the key in a file that only you can read, then start the runner:

```bash
go run ./cmd/runner -server https://handrail.example.com \
  -key-file ~/handrail.key -root ~/handrail-work -mode container
```

3. Create a project, choose the runner, and start a job or open a terminal.

The runner connects outward, so the machine needs no open port. It refuses plain HTTP except to the same machine. Revoking the key ends the runner and the command it is running.

## What is isolated and what is not

| Mode | A command can reach | Network |
| --- | --- | --- |
| `container` | The project folder, inside a new Docker or Podman container | Off unless you add `-network` |
| `bwrap` | The project folder, and system programs read-only, in a bubblewrap sandbox | Off unless you add `-network` |
| `folder` | **Everything that your user account can reach.** The folder is only the starting point | On |

- `folder` mode does not isolate anything. A command can leave the folder, read your files and read the key of the runner. It starts only with `-accept-no-isolation` and never as root.
- Containers and bubblewrap share the kernel of the machine. They lower the risk and do not remove it. A virtual machine without valuable data is the safest place.
- **Whoever controls the web server controls its runners**, within the mode and the limits you set on the runner. Managers can change allow lists, and editors can approve commands.
- Command output, and text files up to 256 KB, are stored on the server and sent to your model provider when an agent uses them. Files with typical secret names such as `.env` or `id_rsa` stay on the runner, but a command can still print their contents.
- The environment of a command holds only a few harmless variables. The key of the runner and the settings of the server are not in it.
- Time, output, file size and the number of processes are limited, and background processes end with their command. Memory is limited only in `container` mode. In `folder` mode the process limit is approximate.
- The allow list is empty when you create a project. Rules match simple commands only: no pipes, redirects, variables or paths that leave the project. Shells and interpreters cannot get an open rule. A rule for a build tool or a test runner still lets an agent run any code that it wrote into the project before.
- The files you compare and restore are those the runner saw after each step. Git history and ignored folders such as `node_modules` are not covered.

## Example

```bash
curl -X POST http://127.0.0.1:8080/api/v1/jobs \
  -H "Authorization: Bearer $API_KEY" \
  -d '{"project_id": 1, "goal": "Find out why the tests fail"}'
```

`GET /api/v1/jobs/ID` returns the tree of agents and every step. Commands cannot be approved through the API, so an API key alone cannot say yes.

## Business features in every workspace

| Area | What is included |
| --- | --- |
| Public site | Home, features, pricing, about, FAQ, blog, contact, status, API docs, terms, privacy, sitemap |
| Accounts | Sign-up, sign-in, password reset, device list, rate limits |
| Teams | Several workspaces per user, email invitations, seat limits |
| Billing | Plans with enforced limits, invoices, manual payment approval, Stripe Checkout with signed webhooks |
| Support | Ticket threads between customers and staff |
| API | REST API, scoped keys (read-only or read and write), 120 requests a minute per key |
| Data | Search, filters and CSV export in every module |
| Administration | Users, workspaces, invoices, support desk, messages, blog, email log, audit log, settings |
| Live updates | Notifications over server-sent events |

## Roles

| Role | Access |
| --- | --- |
| Owner | Everything in the workspace, including plan and payments |
| Manager | Team, API keys, model connection, runners and their keys, projects with allow lists, roles, approval of instruments |
| Editor | Start jobs, approve or refuse commands, type in the terminal, edit and restore files, write instruments and runbooks |
| Viewer | Watch and read, no approvals |
| Support (platform) | Users and workspaces (read), tickets, contact messages |
| Administrator (platform) | The whole installation |

## Quick start

You need Go 1.27 or newer, or Docker.

```bash
git clone https://github.com/imranbru99/agent-zero-alternative-source-code.git
cd agent-zero-alternative-source-code
go run . -demo
```

Open http://127.0.0.1:8080 and sign in with `owner@demo.test` and `demo-pass-2026`. The same password works for `admin@`, `support@`, `manager@`, `editor@` and `viewer@demo.test`. The `-demo` flag is for local testing only.

### Production

```bash
cp .env.example .env
# set BASE_URL, ADMIN_EMAIL and ADMIN_PASSWORD in .env
docker compose up -d --build
```

Put a reverse proxy with HTTPS in front of port 8080 and set `TRUST_PROXY=true` in `.env`, so that limits count each visitor and not the proxy. The proxy has to add the visitor's address to `X-Forwarded-For`, and port 8080 should be reachable only through it. Back up the `data` volume: it holds the database and the encryption key.

## Connecting a language model

Any endpoint that follows the OpenAI chat format with tool calls works, for example OpenAI, OpenRouter, Groq, vLLM, LM Studio or Ollama. The model gets the goal, the prompt of the role, the list of project files, the approved instruments, and the output of its commands. Without a model you can still use the terminal, instruments, runbooks and file history by hand.

Set it for the whole server with `LLM_BASE_URL`, `LLM_API_KEY` and `LLM_MODEL`, or per workspace under **Settings**. Keys are stored encrypted with AES-GCM.

To let workspaces use a model on a private address, set `ALLOW_PRIVATE_NETWORK=true`. It is off by default so that users cannot reach your internal network.

## Technology

- Go with the standard library HTTP server, router and templates
- SQLite in WAL mode through a pure Go driver, so there is no CGO and no separate database
- Server-rendered pages with a small amount of plain JavaScript, no front-end build step
- One server binary with every template and asset embedded
- PBKDF2 password hashing, cross-origin request protection, content security policy, private-address blocking for outgoing requests

```
main.go              start-up and shutdown
internal/platform    accounts, roles, billing, support, administration, module engine
internal/agent       model client and network safety
internal/app         jobs, agents, approvals, files, instruments, runbooks
internal/wire        messages between server and runner
internal/sandbox     running commands, used only by the runner
cmd/runner           the runner program
web                  templates, styles, scripts
```

Run the checks with `go vet ./... && go test ./...`.

A test checks that the packages of the server import neither the sandbox nor Go's package for starting programs.

## Known limits

- The runner needs Linux. It runs one command at a time, without keyboard input, so interactive programs do not work.
- `bwrap` and `folder` modes were tested with real commands. `container` mode was tested only with a stand-in for the container program, not with Docker or Podman.
- The model connection was tested with a stand-in server, not with a commercial provider.
- Text in files and command output can influence a language model. Keep approval on for anything that matters.
- At most 2,000 files per project are listed, and 50 versions are kept per file.
- One server process per database. SQLite suits small and medium teams, not multi-server clusters.
- Paid plans last one month and are renewed by a new payment. There is no automatic card renewal.
- The Docker files for the web server are provided as a starting point and were not run in the release checks.
- Stripe and email need your own accounts and keys. Test them with your credentials before launch.
- The terms and privacy pages are templates and need legal review.

## License

[MIT](LICENSE)

## Notice

Handrail is an independent project. It is not affiliated with, endorsed by or connected to Agent Zero, and it contains no code or assets from Agent Zero. That name belongs to its owner and is used here only to describe the kind of product.

## Contact

Built and maintained by **Imran Ahmed**. For custom development, installation, integrations or a tailored version of this project:

- Contact: https://imrandev.bd/contact
- Website: https://imrandev.bd
- GitHub: https://github.com/imranbru99
