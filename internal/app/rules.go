package app

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/imranbru99/agent-zero-alternative-source-code/internal/platform"
)

// A command can pass without a person only if it is made of plain words. Anything
// that a shell would treat in a special way always waits for approval.
var plainRe = regexp.MustCompile(`^[A-Za-z0-9_./:=,@%+-]+( [A-Za-z0-9_./:=,@%+-]+)*$`)

// launchers start other programs or read code from their arguments, so a rule
// with open arguments would allow everything.
var launchers = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true, "fish": true, "env": true, "sudo": true, "doas": true, "su": true, "xargs": true, "exec": true, "eval": true, "nohup": true, "setsid": true, "timeout": true, "time": true, "nice": true, "watch": true,
	"python": true, "python3": true, "perl": true, "ruby": true, "node": true, "php": true, "lua": true, "awk": true, "gawk": true, "find": true, "busybox": true, "ssh": true, "docker": true, "podman": true, "source": true, ".": true, "command": true, "builtin": true}

// parseRules reads an allow list, one rule per line.
func parseRules(text string) ([]string, error) {
	out := []string{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if n, ok := strings.CutPrefix(l, "instrument:"); ok {
			if !nameRe.MatchString(n) {
				return nil, fmt.Errorf("the rule %q does not name an instrument", l)
			}
			out = append(out, l)
			continue
		}
		body, open := strings.CutSuffix(l, " *")
		if !plainRe.MatchString(body) {
			return nil, fmt.Errorf("the rule %q may contain only plain words, with one * as the last word", l)
		}
		first, _, _ := strings.Cut(body, " ")
		if first = first[strings.LastIndex(first, "/")+1:]; open && launchers[first] {
			return nil, fmt.Errorf("the rule %q is too wide, because %s can start other programs. List the exact command, or save it as an instrument", l, first)
		}
		out = append(out, l)
	}
	if len(out) > 100 {
		return nil, errors.New("use up to 100 rules")
	}
	return out, nil
}

// allowedBy returns the rule that lets a command run without asking.
func allowedBy(command string, rules []string) (string, bool) {
	if strings.TrimSpace(command) != command || !plainRe.MatchString(command) {
		return "", false
	}
	words := strings.Split(command, " ")
	for _, w := range words {
		_, value, _ := strings.Cut(w, "=")
		for _, x := range []string{w, value} {
			if strings.HasPrefix(x, "/") || x == ".." || strings.HasPrefix(x, "../") || strings.Contains(x, "/../") || strings.HasSuffix(x, "/..") {
				return "", false // outside the project folder
			}
		}
	}
	if strings.Contains(words[0], "=") {
		return "", false // sets a variable for the program
	}
	for _, r := range rules {
		if strings.HasPrefix(r, "instrument:") {
			continue
		}
		if r == command {
			return r, true
		}
		if p, ok := strings.CutSuffix(r, " *"); ok && (command == p || strings.HasPrefix(command, p+" ")) {
			return r, true
		}
	}
	return "", false
}

// visible shows characters that could hide or reorder text on the screen.
func visible(s string) string {
	bad := func(r rune) bool {
		return r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || r == 0x3164 || r == 0x115f || r == 0x1160 || (unicode.IsSpace(r) && r != ' '))
	}
	if !strings.ContainsFunc(s, bad) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if bad(r) {
			fmt.Fprintf(&b, "⟨U+%04X⟩", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var ansiRe = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)?|[PX^_][^\x1b]*(?:\x1b\\\\)?|[ -/]*[0-~])")

// screen turns raw terminal output into plain text: colours and cursor movements
// are removed, a returned line keeps its last state, and the rest is made visible.
func screen(s string) string {
	s = strings.ReplaceAll(ansiRe.ReplaceAllString(s, ""), "\r\n", "\n")
	if strings.ContainsRune(s, '\r') {
		ls := strings.Split(s, "\n")
		for i, l := range ls {
			l = strings.TrimRight(l, "\r")
			ls[i] = l[strings.LastIndexByte(l, '\r')+1:]
		}
		s = strings.Join(ls, "\n")
	}
	return visible(strings.ReplaceAll(s, "\b", ""))
}

var (
	nameRe  = regexp.MustCompile(`^[a-z][a-z0-9_]{1,39}$`)
	paramRe = regexp.MustCompile(`^([A-Z][A-Z0-9_]{0,30})(\?)?(?:=([^:]*))?(?::\s*(.*))?$`)
)

// param is one value that an instrument takes. The script reads it as $P_NAME.
type param struct {
	Name, Default, Help string
	Optional            bool
}

// parseParams reads lines such as "FILE: the file to read" or "LINES=20: how many".
func parseParams(text string) ([]param, error) {
	out, seen := []param{}, map[string]bool{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		m := paramRe.FindStringSubmatch(l)
		if m == nil || seen[m[1]] {
			return nil, fmt.Errorf("the parameter line %q is not valid: write NAME: description, or NAME=default: description", l)
		}
		seen[m[1]] = true
		out = append(out, param{Name: m[1], Default: strings.TrimSpace(m[3]), Help: m[4], Optional: m[2] != "" || strings.Contains(l, "=") && strings.Index(l, "=") == len(m[1])})
	}
	if len(out) > 12 {
		return nil, errors.New("use up to 12 parameters")
	}
	return out, nil
}

// values checks the given values and returns the variables for the script.
func values(ps []param, given map[string]string) (map[string]string, error) {
	known := map[string]bool{}
	out := map[string]string{}
	for _, p := range ps {
		known[p.Name] = true
		v, ok := given[p.Name]
		if !ok || v == "" {
			if !p.Optional {
				return nil, fmt.Errorf("the value %s is missing", p.Name)
			}
			v = p.Default
		}
		if len(v) > 4000 || strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("the value %s is too long or not valid", p.Name)
		}
		out["P_"+p.Name] = v
	}
	for k := range given {
		if !known[k] {
			return nil, fmt.Errorf("the instrument has no value named %s", k)
		}
	}
	return out, nil
}

// parsePairs reads NAME=value lines.
func parsePairs(text string) (map[string]string, error) {
	out := map[string]string{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			return nil, fmt.Errorf("write %q as NAME=value", l)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

// stage is one step of a runbook.
type stage struct {
	Title, Command, Instrument string
	Values                     map[string]string
}

// parseRunbook reads a runbook. A plain line is a title. A line that starts with
// $ is a command, a line that starts with ! uses an instrument.
func parseRunbook(text string) ([]stage, error) {
	out, title := []stage{}, ""
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
		case strings.HasPrefix(l, "$"):
			c := strings.TrimSpace(l[1:])
			if c == "" || visible(c) != c {
				return nil, platform.UserError("A step has no command after the $ sign, or it has invisible characters.")
			}
			out, title = append(out, stage{Title: title, Command: c}), ""
		case strings.HasPrefix(l, "!"):
			f := strings.Fields(l[1:])
			if len(f) == 0 || !nameRe.MatchString(f[0]) {
				return nil, platform.UserError("A step has no instrument name after the ! sign.")
			}
			v := map[string]string{}
			for _, x := range f[1:] {
				k, val, ok := strings.Cut(x, "=")
				if !ok {
					return nil, platform.UserError("Write the values of an instrument as NAME=value, without spaces.")
				}
				v[k] = val
			}
			out, title = append(out, stage{Title: title, Instrument: f[0], Values: v}), ""
		default:
			title = l
		}
	}
	if len(out) == 0 || len(out) > 40 {
		return nil, platform.UserError("A runbook needs between 1 and 40 steps. Start a command with $ and an instrument with !.")
	}
	return out, nil
}
