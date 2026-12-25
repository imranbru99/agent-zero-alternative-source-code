package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

var paramRe = regexp.MustCompile(`^P_[A-Z][A-Z0-9_]{0,30}$`)

// environment is everything a command can see. Nothing is copied from the runner.
func environment(home, tmp, search string, params map[string]string) ([]string, error) {
	env := []string{"PATH=" + search, "HOME=" + home, "TMPDIR=" + tmp, "LANG=C.UTF-8", "TERM=dumb", "NO_COLOR=1", "CI=1"}
	keys := []string{}
	for k := range params {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if !paramRe.MatchString(k) || strings.ContainsRune(params[k], 0) || len(params[k]) > 8000 {
			return nil, errors.New("a parameter of the instrument is not valid")
		}
		env = append(env, k+"="+params[k])
	}
	return env, nil
}

// wrapped limits core dumps, file size and processes, then starts the command.
const wrapped = `ulimit -c 0; [ "$1" -gt 0 ] && ulimit -f "$1"; [ "$2" -gt 0 ] && ulimit -u "$2" 2>/dev/null; exec /bin/sh -c "$3"`

// arguments builds the program call for a mode.
func (c Config) arguments(d Dirs, name, command string, params map[string]string, users int64) (argv, env []string, err error) {
	if strings.ContainsRune(command, 0) || strings.TrimSpace(command) == "" || len(command) > 60000 {
		return nil, nil, errors.New("the command is empty or not valid")
	}
	blocks := strconv.FormatInt(c.FileMB*1024*1024/512, 10) // ulimit -f counts 512-byte blocks in sh
	switch c.Mode {
	case Folder:
		env, err = environment(d.Home, d.Tmp, c.Search, params)
		return []string{"/bin/sh", "-c", wrapped, "sh", blocks, strconv.FormatInt(users+c.Procs, 10), command}, env, err
	case Bwrap:
		in, err := environment("/home/agent", "/tmp", c.Search, params)
		if err != nil {
			return nil, nil, err
		}
		a := []string{"bwrap", "--unshare-all", "--die-with-parent", "--new-session", "--clearenv", "--hostname", "handrail", "--ro-bind", "/usr", "/usr"}
		if c.Network {
			a = append(a, "--share-net", "--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf", "--ro-bind-try", "/etc/hosts", "/etc/hosts", "--ro-bind-try", "/etc/nsswitch.conf", "/etc/nsswitch.conf")
		}
		for _, p := range []string{"/bin", "/sbin", "/lib", "/lib32", "/lib64"} {
			if t, err := os.Readlink(p); err == nil {
				a = append(a, "--symlink", t, p)
			} else {
				a = append(a, "--ro-bind-try", p, p)
			}
		}
		for _, p := range append([]string{"/etc/ld.so.cache", "/etc/alternatives", "/etc/ssl", "/etc/ca-certificates"}, c.ReadOnly...) {
			a = append(a, "--ro-bind-try", p, p)
		}
		a = append(a, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--bind", d.Home, "/home/agent", "--bind", d.Files, "/work", "--chdir", "/work")
		for _, e := range in {
			k, v, _ := strings.Cut(e, "=")
			a = append(a, "--setenv", k, v)
		}
		return append(a, "/bin/sh", "-c", wrapped, "sh", blocks, strconv.FormatInt(c.Procs, 10), command), []string{"PATH=" + os.Getenv("PATH")}, nil
	case Container:
		in, err := environment("/home/agent", "/tmp", c.Search, params)
		if err != nil {
			return nil, nil, err
		}
		net := "none"
		if c.Network {
			net = "bridge"
		}
		a := []string{c.Engine, "run", "--rm", "--name", name, "--label", "handrail=" + c.label(), "--network", net, "--read-only", "--tmpfs", "/tmp:rw,size=256m",
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", strconv.FormatInt(c.Procs, 10), "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
			"--volume", d.Files + ":/work", "--volume", d.Home + ":/home/agent", "--workdir", "/work"}
		if c.MemoryMB > 0 {
			m := strconv.FormatInt(c.MemoryMB, 10) + "m"
			a = append(a, "--memory", m, "--memory-swap", m)
		}
		for _, p := range c.ReadOnly {
			a = append(a, "--volume", p+":"+p+":ro")
		}
		for _, e := range in {
			a = append(a, "--env", e)
		}
		a = append(a, "--entrypoint", "/bin/sh", c.Image, "-c", wrapped, "sh", blocks, "0", command)
		// the container engine is a trusted program and needs its own settings to find its service
		return a, os.Environ(), nil
	}
	return nil, nil, fmt.Errorf("unknown mode %q", c.Mode)
}

func (c Config) label() string { return filepath.Base(c.Root) }

// collector passes output on in whole characters and counts what is above the limit.
type collector struct {
	max, sent, dropped int64
	rest               []byte
	emit               func(string)
}

func (c *collector) Write(b []byte) (int, error) {
	n := len(b)
	if c.sent >= c.max {
		c.dropped += int64(n)
		return n, nil
	}
	b = append(c.rest, b...)
	c.rest = nil
	// hold back an unfinished character
	for i := 1; i <= min(3, len(b)); i++ {
		if x := b[len(b)-i]; utf8.RuneStart(x) {
			if x >= utf8.RuneSelf && !utf8.FullRune(b[len(b)-i:]) {
				c.rest = append(c.rest, b[len(b)-i:]...)
				b = b[:len(b)-i]
			}
			break
		}
	}
	c.pass(b)
	return n, nil
}

func (c *collector) pass(b []byte) {
	if left := c.max - c.sent; int64(len(b)) > left {
		keep := b[:left]
		for len(keep) > 0 && !utf8.RuneStart(b[len(keep)]) {
			keep = keep[:len(keep)-1]
		}
		c.dropped += int64(len(b) - len(keep))
		b = keep
		c.max = c.sent + int64(len(b)) // the limit is reached: drop everything that follows
	}
	c.sent += int64(len(b))
	if len(b) > 0 {
		c.emit(strings.ReplaceAll(strings.ToValidUTF8(string(b), "\uFFFD"), "\x00", "\uFFFD"))
	}
}

func (c *collector) flush() {
	if len(c.rest) > 0 {
		b := c.rest
		c.rest = nil
		c.pass(b)
	}
}

func (c Config) limits(op wire.Op) (seconds, output int64) {
	seconds, output = c.Seconds, c.MaxOutput
	if op.Seconds > 0 {
		seconds = min(seconds, op.Seconds)
	}
	if op.MaxOutput > 0 {
		output = min(output, op.MaxOutput)
	}
	return
}
