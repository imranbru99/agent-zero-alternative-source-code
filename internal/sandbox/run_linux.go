package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

var adopt sync.Once

// become makes this process the new parent of processes that a command leaves
// behind, so that none can escape the clean-up by detaching itself. It also
// hides the memory and environment of the runner from other programs of the user.
func become() {
	adopt.Do(func() {
		_, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, 36, 1, 0) // PR_SET_CHILD_SUBREAPER
		_, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, 4, 0, 0)  // PR_SET_DUMPABLE
	})
}

type proc struct{ pid, ppid, threads int }

// processes reads the process table.
func processes() []proc {
	es, _ := os.ReadDir("/proc")
	out := []proc{}
	for _, e := range es {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(b)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:]) // the program name may contain spaces
		if len(f) < 18 {
			continue
		}
		pp, _ := strconv.Atoi(f[1])
		th, _ := strconv.Atoi(f[17])
		out = append(out, proc{pid, pp, th})
	}
	return out
}

// below returns every process started, directly or not, by this one.
func below() []int {
	kids := map[int][]int{}
	for _, p := range processes() {
		kids[p.ppid] = append(kids[p.ppid], p.pid)
	}
	out, queue := []int{}, []int{os.Getpid()}
	for len(queue) > 0 {
		for _, k := range kids[queue[0]] {
			out, queue = append(out, k), append(queue, k)
		}
		queue = queue[1:]
	}
	return out
}

// sweep ends everything that is still running and returns how many processes it had to end.
// The caller has already collected the main process, or passes its id to leave it to Wait.
func sweep(main int) int {
	found := map[int]bool{}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		left := 0
		for _, pid := range below() {
			if pid == main {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				continue
			}
			var st syscall.WaitStatus
			if got, _ := syscall.Wait4(pid, &st, syscall.WNOHANG, nil); got == pid {
				continue // it had already ended
			}
			left++
			found[pid] = true
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if left == 0 {
			break
		}
	}
	return len(found)
}

// userThreads counts what the process limit of the system already includes.
func userThreads() int64 {
	uid, n := uint32(os.Getuid()), int64(0)
	for _, p := range processes() {
		if st, err := os.Stat("/proc/" + strconv.Itoa(p.pid)); err == nil {
			if s, ok := st.Sys().(*syscall.Stat_t); ok && (s.Uid == uid || p.pid == os.Getpid()) {
				n += int64(p.threads)
			}
		}
	}
	return n
}

// Run executes one approved command and passes its output on while it arrives.
// It returns after every process of the command has ended.
func (c Config) Run(ctx context.Context, op wire.Op, emit func(string)) (res wire.Done) {
	become()
	at := time.Now()
	defer func() { res.Millis = time.Since(at).Milliseconds() }()
	fail := func(err error) wire.Done { return wire.Done{Exit: -1, Error: err.Error()} }
	d, err := c.Prepare(op.Project)
	if err != nil {
		return fail(err)
	}
	name := fmt.Sprintf("handrail-%d-%d", os.Getpid(), op.ID)
	argv, env, err := c.arguments(d, name, op.Command, op.Params, userThreads())
	if err != nil {
		return fail(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	defer r.Close()
	seconds, output := c.limits(op)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = d.Files, env, w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	_ = w.Close()
	if err != nil {
		return fail(err)
	}
	col := &collector{max: output, emit: emit}
	read := make(chan struct{})
	go func() { _, _ = io.Copy(col, r); close(read) }()
	exit := make(chan error, 1)
	go func() { exit <- cmd.Wait() }()

	limit := time.NewTimer(time.Duration(seconds) * time.Second)
	defer limit.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	end := func() {
		if c.Mode == Container {
			k, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_ = exec.CommandContext(k, c.Engine, "kill", name).Run()
			cancel()
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		sweep(cmd.Process.Pid)
	}
	for waiting := true; waiting; {
		select {
		case err = <-exit:
			waiting = false
		case <-ctx.Done():
			res.Stopped = true
			end()
			err, waiting = <-exit, false
		case <-limit.C:
			res.TimedOut = true
			end()
			err, waiting = <-exit, false
		case <-tick.C:
			if c.Mode != Container && int64(len(below())) > c.Procs+2 { // bwrap itself needs two
				res.TooMany = true
				end()
				err, waiting = <-exit, false
			}
		}
	}
	res.Leftovers = sweep(0)
	_ = r.SetReadDeadline(time.Now().Add(3 * time.Second))
	<-read
	col.flush()
	res.Dropped = col.dropped
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			res.Exit, res.Error = -1, err.Error()
		} else if s, ok := ee.Sys().(syscall.WaitStatus); ok && s.Signaled() {
			res.Exit = 128 + int(s.Signal())
		} else {
			res.Exit = ee.ExitCode()
		}
	}
	if c.Mode == Folder {
		c.clean(op.Project)
	}
	return res
}

// clean removes the temporary folder of a project. The command may have replaced
// folders with links, so nothing outside the runner's own folder is followed.
func (c Config) clean(project int64) {
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return
	}
	defer root.Close()
	_ = root.RemoveAll(filepath.Join("p"+strconv.FormatInt(project, 10), "tmp"))
}

// Check reports whether the chosen mode works on this machine.
func (c Config) Check(ctx context.Context) error {
	switch c.Mode {
	case Bwrap:
		if _, err := exec.LookPath("bwrap"); err != nil {
			return errors.New("bubblewrap is not installed (package bubblewrap)")
		}
	case Container:
		if _, err := exec.LookPath(c.Engine); err != nil {
			return fmt.Errorf("%s is not installed", c.Engine)
		}
		// end containers that an earlier start of this runner left behind
		if b, err := exec.CommandContext(ctx, c.Engine, "ps", "-q", "--filter", "label=handrail="+c.label()).Output(); err != nil {
			return fmt.Errorf("%s does not answer: %w", c.Engine, err)
		} else {
			for _, id := range strings.Fields(string(b)) {
				_ = exec.CommandContext(ctx, c.Engine, "kill", id).Run()
			}
		}
	}
	return nil
}
