//go:build linux

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

func config(t *testing.T, mode string) Config {
	return Config{Root: t.TempDir(), Mode: mode, Search: "/usr/local/bin:/usr/bin:/bin", Seconds: 10, MaxOutput: 1 << 20, Procs: 40, FileMB: 20}
}

func run(c Config, op wire.Op) (string, wire.Done) {
	var b strings.Builder
	op.Project = 1
	d := c.Run(context.Background(), op, func(s string) { b.WriteString(s) })
	return b.String(), d
}

// each runs a check in every mode that works on this machine.
func each(t *testing.T, fn func(t *testing.T, c Config)) {
	t.Run(Folder, func(t *testing.T) { fn(t, config(t, Folder)) })
	t.Run(Bwrap, func(t *testing.T) {
		if exec.Command("bwrap", "--unshare-all", "--ro-bind", "/", "/", "true").Run() != nil {
			t.Skip("bubblewrap does not work here")
		}
		fn(t, config(t, Bwrap))
	})
}

func TestOutputAndExitCode(t *testing.T) {
	each(t, func(t *testing.T, c Config) {
		out, d := run(c, wire.Op{Command: "echo héllo; echo problem >&2; exit 3"})
		if out != "héllo\nproblem\n" || d.Exit != 3 || d.Error != "" || d.TimedOut || d.Stopped {
			t.Fatalf("%q %+v", out, d)
		}
	})
}

func TestEnvironmentIsClean(t *testing.T) {
	t.Setenv("HANDRAIL_KEY", "very-secret")
	each(t, func(t *testing.T, c Config) {
		out, _ := run(c, wire.Op{Command: `env; echo "[$P_NAME]"; tr '\0' '\n' </proc/$PPID/environ`, Params: map[string]string{"P_NAME": `$(echo injected) "; echo x`}})
		if strings.Contains(out, "very-secret") {
			t.Fatal("a secret reached the command:\n" + out)
		}
		if !strings.Contains(out, `[$(echo injected) "; echo x]`) {
			t.Fatal("the parameter was changed:\n" + out)
		}
		if _, d := run(c, wire.Op{Command: "true", Params: map[string]string{"LD_PRELOAD": "x"}}); d.Error == "" {
			t.Fatal("a parameter may set any variable")
		}
	})
}

func TestOutputLimit(t *testing.T) {
	each(t, func(t *testing.T, c Config) {
		out, d := run(c, wire.Op{Command: "head -c 300000 /dev/zero | tr '\\0' a; echo; echo end", MaxOutput: 1000})
		if len(out) != 1000 || d.Dropped != 300005-1000 || d.Exit != 0 {
			t.Fatalf("%d %+v", len(out), d)
		}
	})
}

func TestTimeoutEndsChildren(t *testing.T) {
	each(t, func(t *testing.T, c Config) {
		at := time.Now()
		// one child in the background, one that detaches itself into its own session
		_, d := run(c, wire.Op{Command: "(while true; do date +%s%N > a; sleep 0.05; done) & setsid sh -c 'while true; do date +%s%N > b; sleep 0.05; done' & sleep 30", Seconds: 1})
		if !d.TimedOut || time.Since(at) > 6*time.Second {
			t.Fatalf("%+v after %s", d, time.Since(at))
		}
		quiet(t, c, "a", "b")
	})
}

func TestBackgroundProcessesEndWithTheCommand(t *testing.T) {
	each(t, func(t *testing.T, c Config) {
		at := time.Now()
		_, d := run(c, wire.Op{Command: "setsid sh -c 'while true; do date +%s%N > a; sleep 0.05; done' >/dev/null 2>&1 & sleep 0.3; echo ok"})
		if d.Exit != 0 || time.Since(at) > 4*time.Second || c.Mode == Folder && d.Leftovers == 0 {
			t.Fatalf("%+v", d)
		}
		quiet(t, c, "a")
	})
}

func TestStopDuringCommand(t *testing.T) {
	each(t, func(t *testing.T, c Config) {
		ctx, cancel := context.WithCancel(context.Background())
		var out strings.Builder
		d := c.Run(ctx, wire.Op{Project: 1, Command: "echo started; (while true; do date +%s%N > a; sleep 0.05; done) & sleep 20"}, func(s string) {
			out.WriteString(s)
			time.AfterFunc(200*time.Millisecond, cancel)
		})
		if !d.Stopped || d.Millis > 4000 || out.String() != "started\n" {
			t.Fatalf("%+v %q", d, out.String())
		}
		quiet(t, c, "a")
	})
}

func TestProcessLimit(t *testing.T) {
	each(t, func(t *testing.T, c Config) {
		c.Procs = 12
		out, d := run(c, wire.Op{Command: "i=0; while [ $i -lt 60 ]; do sleep 5 & i=$((i+1)); done; sleep 1; echo survived"})
		if !d.TooMany && !strings.Contains(strings.ToLower(out), "fork") {
			t.Fatalf("%+v %q", d, out)
		}
	})
}

// quiet fails when a file still changes, which means that a process survived.
func quiet(t *testing.T, c Config, names ...string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(c.Root, "p1", "files", n)
		a, err := os.ReadFile(p)
		if err != nil {
			t.Fatal("the child never ran: ", err)
		}
		time.Sleep(250 * time.Millisecond)
		if b, _ := os.ReadFile(p); string(a) != string(b) {
			t.Fatalf("a process still writes %s", n)
		}
	}
}

func TestBwrapHidesTheMachine(t *testing.T) {
	each(t, func(t *testing.T, c Config) {
		if c.Mode != Bwrap {
			return
		}
		secret := filepath.Join(c.Root, "secret.txt")
		if err := os.WriteFile(secret, []byte("runner key"), 0o600); err != nil {
			t.Fatal(err)
		}
		out, _ := run(c, wire.Op{Command: "cat " + secret + "; ls /home; ls /etc/passwd; touch /usr/x; cat /proc/net/dev | grep -c : ; pwd"})
		if strings.Contains(out, "runner key") || !strings.Contains(out, "/work\n") || strings.Count(out, "No such file")+strings.Count(out, "Read-only") < 3 {
			t.Fatal(out)
		}
		if !strings.Contains(out, "\n1\n") { // only the loopback interface
			t.Fatal("the network is visible:\n" + out)
		}
	})
}

func TestFilesStayInside(t *testing.T) {
	c := config(t, Folder)
	d, err := c.Prepare(1)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(c.Root, "outside.txt")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(outside, []byte("keep"), 0o600))
	must(os.Symlink(c.Root, filepath.Join(d.Files, "up")))
	must(os.Symlink(outside, filepath.Join(d.Files, "link.txt")))
	must(exec.Command("mkfifo", filepath.Join(d.Files, "pipe")).Run())
	for _, p := range []string{"../outside.txt", "a/../../outside.txt", "/etc/passwd", outside, "up/outside.txt", "link.txt", "~/x", `..\x`, ".git/hooks/pre-commit", "", ".", "pipe", "a\u202eb"} {
		if err := c.Apply(1, []wire.File{{Path: p, Content: "x"}}); err == nil {
			t.Errorf("wrote %q", p)
		}
		if err := c.Apply(1, []wire.File{{Path: p, Delete: true}}); err == nil {
			t.Errorf("deleted %q", p)
		}
		if _, err := c.Read(1, p); err == nil {
			t.Errorf("read %q", p)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatal("a file outside the project was changed")
	}
	must(c.Apply(1, []wire.File{{Path: "./src/a.txt", Content: "one"}, {Path: "b.txt", Content: "two"}, {Path: ".env", Content: "S=1"}}))
	must(c.Apply(1, []wire.File{{Path: "b.txt", Delete: true}, {Path: "never.txt", Delete: true}}))
	must(os.WriteFile(filepath.Join(d.Files, "data.bin"), []byte{0, 1, 2, 255}, 0o600))
	m, err := c.Snapshot(1)
	must(err)
	got := []string{}
	for _, f := range m.Files {
		got = append(got, f.Path)
	}
	if strings.Join(got, " ") != "data.bin src/a.txt" || m.Files[0].Text || !m.Files[1].Text || m.Partial {
		t.Fatalf("%v %+v", got, m)
	}
	if s, err := c.Read(1, "src/a.txt"); err != nil || s != "one" {
		t.Fatal(s, err)
	}
	if _, err := c.Read(1, ".env"); err == nil {
		t.Fatal("a file with secrets can be read")
	}
	// a project folder that was replaced by a link is refused
	must(os.Rename(d.Files, d.Files+"2"))
	must(os.Symlink(c.Root, d.Files))
	if _, err := c.Snapshot(1); err == nil {
		t.Fatal("followed a replaced project folder")
	}
	if _, d := run(c, wire.Op{Command: "true"}); d.Error == "" {
		t.Fatal("ran in a replaced project folder")
	}
}

func TestContainerCall(t *testing.T) {
	c := config(t, Container)
	c.Engine, c.Image, c.MemoryMB = "docker", "alpine:3", 512
	d, _ := c.Prepare(1)
	a, _, err := c.arguments(d, "n1", "echo hi", map[string]string{"P_A": "b"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(a, " ")
	for _, w := range []string{"--network none", "--read-only", "--cap-drop ALL", "no-new-privileges", "--pids-limit 40", "--memory 512m", "--env P_A=b", d.Files + ":/work", "--rm", "--name n1"} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %s in %s", w, s)
		}
	}
	if strings.Contains(s, "privileged ") || strings.Contains(s, "docker.sock") {
		t.Error(s)
	}
}

// A stand-in for the container program: a stop has to end the container by name.
func TestContainerStopUsesTheEngine(t *testing.T) {
	c := config(t, Container)
	log := filepath.Join(c.Root, "calls")
	c.Engine, c.Image = filepath.Join(c.Root, "engine"), "img"
	if err := os.WriteFile(c.Engine, []byte("#!/bin/sh\necho \"$1 $2\" >> "+log+"\n[ \"$1\" = run ] && { echo up; sleep 20; }\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := c.Run(ctx, wire.Op{ID: 9, Project: 1, Command: "x"}, func(string) { cancel() })
	b, _ := os.ReadFile(log)
	if !d.Stopped || !strings.Contains(string(b), "kill handrail-") || !strings.Contains(string(b), "-9\n") {
		t.Fatalf("%+v %s", d, b)
	}
}

func TestCollectorKeepsCharactersWhole(t *testing.T) {
	out := []string{}
	c := collector{max: 7, emit: func(s string) { out = append(out, s) }}
	b := []byte("aéü€z")
	for i := range b {
		_, _ = c.Write(b[i : i+1])
	}
	c.flush()
	if s := strings.Join(out, ""); s != "aéü" || c.dropped != 4 {
		t.Fatalf("%q %d", s, c.dropped)
	}
}

// A command may replace its own folders with links. Cleaning up must not follow them.
func TestCleanUpDoesNotFollowLinks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the runner needs Linux")
	}
	for name, swap := range map[string]string{
		"temporary folder": `rm -r "$TMPDIR" && ln -s "$P_OTHER" "$TMPDIR"`,
		"project folder":   `cd / && mv "$P_BASE" "$P_BASE.moved" && ln -s "$P_OTHER" "$P_BASE"`,
	} {
		t.Run(name, func(t *testing.T) {
			root, other := t.TempDir(), t.TempDir()
			keep := []string{filepath.Join(other, "keep.txt"), filepath.Join(other, "tmp", "keep.txt")}
			if err := os.Mkdir(filepath.Join(other, "tmp"), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, k := range keep {
				if err := os.WriteFile(k, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c := Config{Root: root, Mode: Folder, Search: "/usr/bin:/bin", Seconds: 20, MaxOutput: 10000, Procs: 50, FileMB: 10}
			res := c.Run(context.Background(), wire.Op{ID: 1, Project: 1, Command: swap, Params: map[string]string{"P_OTHER": other, "P_BASE": filepath.Join(root, "p1")}}, func(string) {})
			if res.Exit != 0 {
				t.Fatalf("the command failed: %+v", res)
			}
			for _, k := range keep {
				if _, err := os.Stat(k); err != nil {
					t.Error("deleted a file outside the project:", err)
				}
			}
		})
	}
}
