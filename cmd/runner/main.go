// Command runner carries out approved work on the machine where it is started.
// It connects outward to the server with its own key. Nothing connects to it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/sandbox"
	"github.com/imranbru99/agent-zero-alternative-source-code/internal/wire"
)

const version = "1.0"

var (
	errKey  = errors.New("the server refused the key: it was revoked, or it is wrong")
	errGone = errors.New("the server no longer wants this work")
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func main() {
	log.SetFlags(log.Ltime)
	server := flag.String("server", "", "address of the server, for example https://handrail.example.com")
	keyFile := flag.String("key-file", "", "file with the runner key (or set HANDRAIL_KEY)")
	root := flag.String("root", "", "empty folder for the project folders")
	mode := flag.String("mode", "", "container, bwrap or folder")
	accept := flag.Bool("accept-no-isolation", false, "needed for -mode folder, which does not isolate commands")
	engine := flag.String("engine", "docker", "container program: docker or podman")
	image := flag.String("image", "debian:stable-slim", "container image")
	network := flag.Bool("network", false, "let commands use the network (container and bwrap)")
	search := flag.String("path", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "PATH of commands")
	seconds := flag.Int64("max-seconds", 600, "longest time for one command")
	output := flag.Int64("max-output", 1<<20, "largest output of one command in bytes")
	procs := flag.Int64("max-processes", 128, "most processes of one command")
	memory := flag.Int64("memory", 2048, "memory in MB (container only)")
	fileMB := flag.Int64("max-file", 512, "largest file a command may write in MB")
	host := flag.String("host", "", "name of this machine to show on the server (normally its host name)")
	var ro, maps list
	flag.Var(&ro, "read-only", "extra path that commands may read (container and bwrap), can be repeated")
	flag.Var(&maps, "map", "use an existing folder for a project, as ID=/path, can be repeated")
	flag.Parse()

	c := sandbox.Config{Mode: *mode, Engine: *engine, Image: *image, Network: *network, Search: *search, ReadOnly: ro, Seconds: *seconds, MaxOutput: *output, Procs: *procs, MemoryMB: *memory, FileMB: *fileMB}
	key, err := setup(&c, *server, *keyFile, *root, maps, *accept)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := c.Check(ctx); err != nil {
		log.Fatal(err)
	}
	if *host == "" {
		*host, _ = os.Hostname()
	}
	r := &runner{host: *host, base: strings.TrimRight(*server, "/"), key: key, box: c, http: &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if err := r.loop(ctx); err != nil {
		log.Fatal(err)
	}
}

// setup checks the choices of the operator.
func setup(c *sandbox.Config, server, keyFile, root string, maps []string, accept bool) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("-server needs an address that starts with https://")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "", errors.New("-server must use https, because the key would travel in the open")
	}
	key := os.Getenv("HANDRAIL_KEY")
	_ = os.Unsetenv("HANDRAIL_KEY")
	if keyFile != "" {
		b, err := os.ReadFile(keyFile)
		if err != nil {
			return "", err
		}
		key = string(b)
	}
	if key = strings.TrimSpace(key); !strings.HasPrefix(key, "hr_") {
		return "", errors.New("the runner key is missing: create one on the Runners page and use -key-file")
	}
	switch c.Mode {
	case sandbox.Container, sandbox.Bwrap:
	case sandbox.Folder:
		if !accept {
			return "", errors.New("-mode folder only sets the starting folder. A command can read and change everything that your user account can. Add -accept-no-isolation if this machine holds nothing of value, or use -mode container")
		}
		if os.Getuid() == 0 {
			return "", errors.New("-mode folder does not run as root")
		}
	default:
		return "", errors.New("choose -mode container, -mode bwrap or -mode folder")
	}
	if c.Root, err = folder(root); err != nil {
		return "", fmt.Errorf("-root: %w", err)
	}
	c.Map = map[int64]string{}
	for _, m := range maps {
		id, p, _ := strings.Cut(m, "=")
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 0 {
			return "", errors.New("-map needs ID=/path")
		}
		if c.Map[n], err = folder(p); err != nil {
			return "", fmt.Errorf("-map: %w", err)
		}
	}
	return key, nil
}

// folder returns the real path of an existing folder and refuses the ones that hold a whole account or system.
func folder(p string) (string, error) {
	if p == "" {
		return "", errors.New("name an existing folder")
	}
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if p, err = filepath.EvalSymlinks(p); err != nil {
		return "", err
	}
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a folder", p)
	}
	home, _ := os.UserHomeDir()
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	if strings.Count(p, "/") < 2 || p == home || strings.HasPrefix(home+"/", p+"/") {
		return "", fmt.Errorf("%s is too wide, use a folder of its own", p)
	}
	return p, nil
}

type runner struct {
	base, key, instance, host string
	box                       sandbox.Config
	http                      *http.Client
}

func (r *runner) call(ctx context.Context, path string, in, out any) (int, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	rq, err := http.NewRequestWithContext(ctx, "POST", r.base+"/runner/v1/"+path, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	rq.Header.Set("Authorization", "Bearer "+r.key)
	rq.Header.Set("Content-Type", "application/json")
	rq.Header.Set("X-Runner-Instance", r.instance)
	rs, err := r.http.Do(rq)
	if err != nil {
		return 0, err
	}
	defer rs.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(rs.Body, 16<<20))
	if err != nil {
		return 0, err
	}
	switch {
	case rs.StatusCode == 401:
		return 401, errKey
	case rs.StatusCode == 409:
		return 409, errGone
	case rs.StatusCode == 204:
		return 204, nil
	case rs.StatusCode != 200:
		return rs.StatusCode, fmt.Errorf("the server answered %d", rs.StatusCode)
	}
	if out != nil {
		return 200, json.Unmarshal(raw, out)
	}
	return 200, nil
}

func (r *runner) loop(ctx context.Context) error {
	pause := time.Second
	wait := func() {
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
		pause = min(pause*2, 30*time.Second)
	}
	for ctx.Err() == nil {
		if r.instance == "" {
			var w wire.Welcome
			_, err := r.call(ctx, "hello", wire.Hello{Mode: r.box.Mode, Host: r.host, Version: version, Network: r.box.Network || r.box.Mode == sandbox.Folder}, &w)
			if errors.Is(err, errKey) {
				return err
			}
			if err != nil {
				log.Print("no connection: ", err)
				wait()
				continue
			}
			r.instance, pause = w.Instance, time.Second
			log.Printf("connected as %q, mode %s, folder %s", w.Name, r.box.Mode, r.box.Root)
		}
		var op wire.Op
		code, err := r.call(ctx, "poll", struct{}{}, &op)
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, errKey):
			return err
		case errors.Is(err, errGone):
			return errors.New("another runner started with the same key, so this one ends")
		case err != nil:
			log.Print("no connection: ", err)
			wait()
		case code == 200:
			pause = time.Second
			if err := r.work(ctx, op); errors.Is(err, errKey) {
				return err
			} else if err != nil {
				log.Printf("work %d: %v", op.ID, err)
			}
		}
	}
	return nil
}

// work carries out one operation and reports it.
func (r *runner) work(parent context.Context, op wire.Op) error {
	path := "ops/" + strconv.FormatInt(op.ID, 10) + "/"
	res := wire.Done{}
	log.Printf("work %d: %s in project %d", op.ID, op.Kind, op.Project)
	switch op.Kind {
	case "scan":
	case "write":
		if err := r.box.Apply(op.Project, op.Files); err != nil {
			res = wire.Done{Exit: 1, Error: err.Error()}
		}
	case "exec":
		ctx, cancel := context.WithCancelCause(parent)
		out := &outbox{}
		finished := make(chan struct{})
		sent := make(chan struct{})
		go func() { defer close(sent); r.report(ctx, cancel, path, out, finished) }()
		res = r.box.Run(ctx, op, out.add)
		close(finished)
		<-sent
		cause := context.Cause(ctx)
		cancel(nil)
		if errors.Is(cause, errKey) || errors.Is(cause, errGone) {
			return cause
		}
	default:
		res = wire.Done{Exit: 1, Error: "this runner does not know the work " + op.Kind}
	}
	// the last report should arrive also while the runner is being stopped
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 90*time.Second)
	defer cancel()
	if err := r.files(ctx, path, op.Project); err != nil {
		if errors.Is(err, errKey) || errors.Is(err, errGone) {
			return err
		}
		if res.Error == "" {
			res.Error = "the changed files could not be reported: " + err.Error()
		}
	}
	return r.again(ctx, path+"done", res, nil)
}

// again repeats a report until it arrives.
func (r *runner) again(ctx context.Context, path string, in, out any) error {
	for i := 0; ; i++ {
		_, err := r.call(ctx, path, in, out)
		if err == nil || errors.Is(err, errKey) || errors.Is(err, errGone) || i == 5 || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(i+1) * time.Second):
		}
	}
}

// files tells the server what the folder holds and sends the text it does not have yet.
func (r *runner) files(ctx context.Context, path string, project int64) error {
	m, err := r.box.Snapshot(project)
	if err != nil {
		return err
	}
	var need struct{ Need []string }
	if err := r.again(ctx, path+"files", m, &need); err != nil {
		return err
	}
	for _, p := range need.Need {
		s, err := r.box.Read(project, p)
		if err != nil {
			log.Printf("%s was not sent: %v", p, err)
			continue
		}
		if err := r.again(ctx, path+"file", wire.File{Path: p, Content: s}, nil); err != nil {
			return err
		}
	}
	return nil
}

// outbox collects output between two reports.
type outbox struct {
	mu sync.Mutex
	b  strings.Builder
}

func (o *outbox) add(s string) { o.mu.Lock(); o.b.WriteString(s); o.mu.Unlock() }
func (o *outbox) from(n int64) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()[n:]
}

// report sends new output twice a second and listens for a stop. When the
// server cannot be reached for a minute, nobody could stop the command, so it ends.
func (r *runner) report(ctx context.Context, cancel context.CancelCauseFunc, path string, out *outbox, finished <-chan struct{}) {
	sent, last := int64(0), time.Now()
	for ending := false; ; {
		if !ending {
			select {
			case <-finished:
				ending = true
			case <-time.After(400 * time.Millisecond):
			}
		}
		text := out.from(sent)
		if len(text) > 200<<10 {
			cut := 200 << 10
			for text[cut]&0xc0 == 0x80 {
				cut--
			}
			text = text[:cut]
		} else if ending && text == "" {
			return
		}
		var answer struct{ Stop bool }
		q, done := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_, err := r.call(q, path+"output", wire.Chunk{Offset: sent, Text: text}, &answer)
		done()
		switch {
		case errors.Is(err, errKey), errors.Is(err, errGone):
			cancel(err)
			return
		case err != nil:
			if time.Since(last) > time.Minute {
				cancel(errors.New("no connection for a minute"))
				return
			}
			if ending {
				time.Sleep(time.Second)
			}
		default:
			sent, last = sent+int64(len(text)), time.Now()
			if answer.Stop {
				cancel(errors.New("stopped by a person"))
			}
		}
	}
}
