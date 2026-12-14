package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// alm serve keeps one file per server in instances/NAME.env. The format is
// shell variable assignments, as the old serve.sh script wrote them, so
// servers started before the upgrade, `alm proxy` and scripts that read the
// file keep working.
type serveInst struct {
	Name, Dir, Cmd, Port, PID, Mode, Started, Proxy string
	// Repo instances: where the code came from and which ref is checked out.
	Source, URL, Ref, RefKind, Commit, Subdir, Checkout string
	Env, EnvFile, Installed, Sandbox, Extra             string

	launchCmd string // the command as it really runs (sandboxed), not saved
}

var serveFields = []string{"NAME", "DIR", "CMD", "PORT", "PID", "MODE", "STARTED", "PROXY",
	"SOURCE", "URL", "REF", "REFKIND", "COMMIT", "SUBDIR", "CHECKOUT",
	"ENV", "ENVFILE", "INSTALLED", "SANDBOX", "EXTRA"}

func (s *serveInst) field(k string) *string {
	switch k {
	case "NAME":
		return &s.Name
	case "DIR":
		return &s.Dir
	case "CMD":
		return &s.Cmd
	case "PORT":
		return &s.Port
	case "PID":
		return &s.PID
	case "MODE":
		return &s.Mode
	case "STARTED":
		return &s.Started
	case "PROXY":
		return &s.Proxy
	case "SOURCE":
		return &s.Source
	case "URL":
		return &s.URL
	case "REF":
		return &s.Ref
	case "REFKIND":
		return &s.RefKind
	case "COMMIT":
		return &s.Commit
	case "SUBDIR":
		return &s.Subdir
	case "CHECKOUT":
		return &s.Checkout
	case "ENV":
		return &s.Env
	case "ENVFILE":
		return &s.EnvFile
	case "INSTALLED":
		return &s.Installed
	case "SANDBOX":
		return &s.Sandbox
	case "EXTRA":
		return &s.Extra
	}
	return nil
}

func (s *serveInst) port() int { p, _ := strconv.Atoi(s.Port); return p }
func (s *serveInst) pid() int  { p, _ := strconv.Atoi(s.PID); return p }
func (s *serveInst) inContainer() bool {
	return s.Mode == "docker" || s.Mode == "compose" || s.Sandbox == "1"
}
func (s *serveInst) isRepo() bool { return s.Source != "" }

// docker is the container or compose project name for this instance.
func (s *serveInst) docker() string {
	n := strings.ToLower(s.Name)
	n = regexp.MustCompile(`[^a-z0-9_-]+`).ReplaceAllString(n, "-")
	return "alm-serve-" + n
}

// where describes the source: the folder, or repo@ref.
func (s *serveInst) where() string {
	if !s.isRepo() {
		return tildePath(s.Dir)
	}
	w := s.Source
	if s.Ref != "" {
		w += "@" + s.Ref
	}
	if s.Subdir != "" {
		w += " " + s.Subdir
	}
	return w
}

// ---------------------------------------------------------------- folders --

func serveDir() string {
	if d := os.Getenv("ALM_SERVE_DIR"); d != "" {
		return d
	}
	d, _ := almDir()
	return filepath.Join(d, "serve")
}

func serveInstDir() string {
	if d := os.Getenv("ALM_PROXY_SERVE_DIR"); d != "" {
		return d
	}
	return filepath.Join(serveDir(), "instances")
}

func serveLogFile(name string) string { return filepath.Join(serveDir(), "logs", name+".log") }

// serveDataDir holds repo clones and checkouts: big, and safe to delete.
func serveDataDir() string {
	if d := os.Getenv("ALM_SERVE_DATA"); d != "" {
		return d
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		h, _ := os.UserHomeDir()
		base = filepath.Join(h, ".local", "share")
	}
	return filepath.Join(base, "alm", "serve")
}

func serveEnsureDirs() error {
	for _, d := range []string{serveInstDir(), filepath.Join(serveDir(), "logs"), filepath.Join(serveDir(), "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// ------------------------------------------------------------- read/write --

func serveInstFile(name string) string { return filepath.Join(serveInstDir(), name+".env") }

func serveExistsInst(name string) bool { return isFile(serveInstFile(name)) }

func loadInst(name string) (*serveInst, error) {
	b, err := os.ReadFile(serveInstFile(name))
	if err != nil {
		return nil, fmt.Errorf("no server named '%s' (see: alm serve ls)", name)
	}
	s := &serveInst{}
	for _, line := range splitShellLines(string(b)) {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if f := s.field(k); f != nil {
			*f = shellUnquote(v)
		}
	}
	if s.Name == "" {
		s.Name = name
	}
	return s, nil
}

func (s *serveInst) save() error {
	if err := serveEnsureDirs(); err != nil {
		return err
	}
	var b strings.Builder
	for _, k := range serveFields {
		v := *s.field(k)
		if v == "" && !slicesContains([]string{"NAME", "DIR", "CMD", "PORT", "PID", "MODE", "STARTED", "PROXY"}, k) {
			continue
		}
		fmt.Fprintf(&b, "%s=%s\n", k, shellQuote(v))
	}
	tmp := serveInstFile(s.Name) + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, serveInstFile(s.Name))
}

func serveNames() []string {
	es, _ := os.ReadDir(serveInstDir())
	var out []string
	for _, e := range es {
		if n, ok := strings.CutSuffix(e.Name(), ".env"); ok && !e.IsDir() {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func serveAll() []*serveInst {
	var out []*serveInst
	for _, n := range serveNames() {
		if s, err := loadInst(n); err == nil {
			out = append(out, s)
		}
	}
	return out
}

func slicesContains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------- shell quoting --

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,=-]+$`)

// shellQuote writes a value bash can read back with `.`.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if shellSafe.MatchString(s) {
		return s
	}
	if strings.ContainsAny(s, "\n\t\r") {
		r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\t", `\t`, "\r", `\r`)
		return "$'" + r.Replace(s) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// splitShellLines splits on newlines outside quotes ($'…' keeps them escaped,
// so plain splitting is right for what we and printf %q write).
func splitShellLines(s string) []string { return strings.Split(s, "\n") }

// shellUnquote reads one value written by printf %q or shellQuote.
func shellUnquote(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '\\' && i+1 < len(v):
			i++
			b.WriteByte(v[i])
		case c == '\'':
			j := strings.IndexByte(v[i+1:], '\'')
			if j < 0 {
				b.WriteString(v[i+1:])
				return b.String()
			}
			b.WriteString(v[i+1 : i+1+j])
			i += j + 1
		case c == '$' && i+1 < len(v) && v[i+1] == '\'':
			i += 2
			for ; i < len(v) && v[i] != '\''; i++ {
				if v[i] == '\\' && i+1 < len(v) {
					i++
					switch v[i] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					case 'r':
						b.WriteByte('\r')
					case 'e', 'E':
						b.WriteByte(0x1b)
					default:
						b.WriteByte(v[i])
					}
					continue
				}
				b.WriteByte(v[i])
			}
		case c == '"':
			i++
			for ; i < len(v) && v[i] != '"'; i++ {
				if v[i] == '\\' && i+1 < len(v) && strings.IndexByte("\"\\$`", v[i+1]) >= 0 {
					i++
				}
				b.WriteByte(v[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// ------------------------------------------------------ remembered choices --

// tsvGet reads FILE's lines of tab-separated fields and returns the last
// field of the last line whose leading fields equal keys.
func tsvGet(file string, keys ...string) string {
	b, err := os.ReadFile(filepath.Join(serveDir(), file))
	if err != nil {
		return ""
	}
	val := ""
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != len(keys)+1 {
			continue
		}
		if slicesEqual(f[:len(keys)], keys) {
			val = f[len(keys)]
		}
	}
	return val
}

func tsvSet(file, value string, keys ...string) error {
	p := filepath.Join(serveDir(), file)
	b, _ := os.ReadFile(p)
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, "\t")
		if line == "" || (len(f) == len(keys)+1 && slicesEqual(f[:len(keys)], keys)) {
			continue
		}
		out = append(out, line)
	}
	out = append(out, strings.Join(append(append([]string{}, keys...), value), "\t"))
	if err := os.MkdirAll(serveDir(), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(strings.Join(out, "\n")+"\n"), 0o644)
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func uptimeOf(started string) string {
	t, err := strconv.ParseInt(started, 10, 64)
	if err != nil {
		return "-"
	}
	s := time.Now().Unix() - t
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s < 86400:
		return fmt.Sprintf("%dh%dm", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%dd%dh", s/86400, s%86400/3600)
}

var errNoServer = errors.New("no server started from here; name one (see: alm serve ls)")
