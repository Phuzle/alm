package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Plugins add commands to alm: separate programs, each with a plugin.json that
// says what it brings. docs/plugins.md is the contract for plugin authors.
//
// On disk, next to the alias store:
//
//	plugins/NAME/state.json           what is installed, from where, on or off
//	plugins/NAME/versions/VERSION-ID/ the plugin's files (plugin.json, alm-NAME)
//	plugins/NAME/data/                the plugin's own data; kept when it is removed

// pluginAPI is the contract version in plugin.json's "api".
const pluginAPI = 1

type pluginManifest struct {
	API      int             `json:"api"`
	Name     string          `json:"name"`
	Version  string          `json:"version"`
	Summary  string          `json:"summary"`
	Homepage string          `json:"homepage,omitempty"`
	OS       []string        `json:"os,omitempty"`
	ALM      string          `json:"alm,omitempty"` // oldest alm it works with
	Requires []pluginDep     `json:"requires,omitempty"`
	Enhances []pluginDep     `json:"enhances,omitempty"`
	Commands []pluginCommand `json:"commands,omitempty"`
	Tools    []pluginTool    `json:"tools,omitempty"`
	Services []pluginService `json:"services,omitempty"`
	Setup    bool            `json:"setup,omitempty"`    // run `__setup` after installing
	Teardown bool            `json:"teardown,omitempty"` // run `__teardown` before removing
}

// pluginDep names another plugin, where to get it (default: phuzle's
// alm-NAME repo) and the oldest version that will do.
type pluginDep struct {
	Name    string `json:"name"`
	Source  string `json:"source,omitempty"`
	Version string `json:"version,omitempty"`
	Why     string `json:"why,omitempty"` // for enhances: what it adds
}

type pluginCommand struct {
	Name     string   `json:"name"`
	Aliases  []string `json:"aliases,omitempty"`
	Summary  string   `json:"summary"`
	Complete bool     `json:"complete,omitempty"` // it answers `__complete`
}

type pluginTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	Access      string         `json:"access,omitempty"` // read, write or run (default)
}

type pluginService struct {
	Name string   `json:"name"`
	Args []string `json:"args"`
}

type pluginState struct {
	Source     string    `json:"source"`
	Tag        string    `json:"tag,omitempty"` // the release it came from
	Pinned     bool      `json:"pinned,omitempty"`
	Linked     bool      `json:"linked,omitempty"`     // Dir is the author's own folder
	Dir        string    `json:"dir"`                  // under versions/, or absolute when linked
	Enabled    bool      `json:"enabled"`              //
	Dependency bool      `json:"dependency,omitempty"` // came in for another plugin
	Installed  time.Time `json:"installed"`
}

type plugin struct {
	pluginManifest
	state   pluginState
	problem string // why it can't be used, "" when it can
}

func (p *plugin) active() bool { return p.state.Enabled && p.problem == "" }

func pluginsDir() (string, error) {
	d, err := almDir()
	return filepath.Join(d, "plugins"), err
}

func (p *plugin) root() string {
	d, _ := pluginsDir()
	return filepath.Join(d, p.Name)
}

func (p *plugin) dataDir() string { return filepath.Join(p.root(), "data") }

func (p *plugin) dir() string {
	if p.state.Linked {
		return p.state.Dir
	}
	return filepath.Join(p.root(), "versions", p.state.Dir)
}

func pluginExe(dir, name string) string {
	exe := filepath.Join(dir, "alm-"+name)
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	return exe
}

var (
	pluginNameRe    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	pluginToolRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	pluginVersionRe = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+){0,2}([.+-][0-9A-Za-z.+-]*)?$`)
)

// readManifest loads and checks DIR/plugin.json.
func readManifest(dir string) (pluginManifest, error) {
	var m pluginManifest
	b, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("plugin.json: %w", err)
	}
	return m, m.check()
}

func (m pluginManifest) check() error {
	bad := func(format string, a ...any) error { return fmt.Errorf("plugin.json: "+format, a...) }
	if !pluginNameRe.MatchString(m.Name) {
		return bad("name %q must be lower-case letters, digits and dashes", m.Name)
	}
	if lookup(m.Name) != nil {
		return bad("%q is one of alm's own commands", m.Name)
	}
	if m.API < 1 {
		return bad(`"api" is missing (this alm uses %d)`, pluginAPI)
	}
	if !pluginVersionRe.MatchString(m.Version) {
		return bad("version %q isn't like 1.2.3", m.Version)
	}
	if m.ALM != "" && !pluginVersionRe.MatchString(m.ALM) {
		return bad("alm %q isn't a version like 1.2.3", m.ALM)
	}
	seen := map[string]bool{}
	for _, c := range m.Commands {
		for _, n := range append([]string{c.Name}, c.Aliases...) {
			if !pluginNameRe.MatchString(n) {
				return bad("command %q must be lower-case letters, digits and dashes", n)
			}
			if seen[n] {
				return bad("command %q is there twice", n)
			}
			seen[n] = true
		}
	}
	for _, d := range append(slices.Clone(m.Requires), m.Enhances...) {
		if !pluginNameRe.MatchString(d.Name) {
			return bad("%q isn't a plugin name", d.Name)
		}
		if d.Version != "" && !pluginVersionRe.MatchString(d.Version) {
			return bad("%s: %q isn't a version like 1.2.3", d.Name, d.Version)
		}
	}
	tools := map[string]bool{}
	for _, t := range m.Tools {
		if !pluginToolRe.MatchString(t.Name) || tools[t.Name] {
			return bad("tool %q must be unique, in lower-case letters, digits and underscores", t.Name)
		}
		tools[t.Name] = true
		if !slices.Contains([]string{"", "read", "write", "run"}, t.Access) {
			return bad("tool %s: access is read, write or run", t.Name)
		}
	}
	services := map[string]bool{}
	for _, s := range m.Services {
		if !pluginNameRe.MatchString(s.Name) || services[s.Name] {
			return bad("service %q must be unique, in lower-case letters, digits and dashes", s.Name)
		}
		services[s.Name] = true
	}
	return nil
}

// incompatible says why this alm on this system can't run the plugin.
func (m pluginManifest) incompatible() string {
	switch {
	case m.API > pluginAPI:
		return "needs a newer alm"
	case !versionAtLeast(getVersion(), m.ALM):
		return "needs alm " + m.ALM + " or newer"
	case len(m.OS) > 0 && !slices.Contains(m.OS, runtime.GOOS):
		return osLabel(m.OS)
	}
	return ""
}

// versionAtLeast compares 1.2.3 numbers. Development builds count as newest.
func versionAtLeast(have, want string) bool {
	if want == "" || have == "dev" {
		return true
	}
	h, w := versionNumbers(have), versionNumbers(want)
	return slices.Compare(h[:], w[:]) >= 0
}

func versionNumbers(v string) (n [3]int) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "+-"); i >= 0 {
		v = v[:i]
	}
	for i, p := range strings.SplitN(v, ".", 4) {
		if i < 3 {
			n[i], _ = strconv.Atoi(p)
		}
	}
	return n
}

// loadPlugins returns the installed plugins by name. A broken one is returned
// with its problem, so it never gets in the way of the others.
func loadPlugins() []*plugin { return checkRequires(readPlugins()) }

func readPlugins() []*plugin {
	d, err := pluginsDir()
	if err != nil {
		return nil
	}
	es, _ := os.ReadDir(d)
	var out []*plugin
	for _, e := range es {
		if !e.IsDir() || !pluginNameRe.MatchString(e.Name()) {
			continue
		}
		b, err := readShared(filepath.Join(d, e.Name(), "state.json"))
		if err != nil {
			continue // only data left from a removed plugin
		}
		p := &plugin{pluginManifest: pluginManifest{Name: e.Name()}}
		if err := json.Unmarshal(b, &p.state); err != nil {
			p.problem = "state.json is damaged; install it again"
			out = append(out, p)
			continue
		}
		m, err := readManifest(p.dir())
		switch {
		case err != nil:
			p.problem = err.Error()
		case m.Name != e.Name():
			p.problem = "its plugin.json is for " + m.Name
		default:
			p.pluginManifest = m
			p.problem = m.incompatible()
		}
		out = append(out, p)
	}
	return out
}

// checkRequires marks plugins whose requirements aren't usable. It repeats,
// because that can take out the ones that need them.
func checkRequires(out []*plugin) []*plugin {
	for changed := true; changed; {
		changed = false
		for _, p := range out {
			if !p.active() {
				continue
			}
			for _, r := range p.Requires {
				if why := unmet(r, out); why != "" {
					p.problem, changed = "needs "+r.Name+", which "+why, true
					break
				}
			}
		}
	}
	return out
}

// unmet says why a requirement isn't satisfied by ps, or "".
func unmet(r pluginDep, ps []*plugin) string {
	if lookup(r.Name) != nil { // part of alm itself
		return ""
	}
	p := findPlugin(ps, r.Name)
	switch {
	case p == nil:
		return "isn't installed"
	case !p.state.Enabled:
		return "is off"
	case p.problem != "":
		return "has a problem"
	case !versionAtLeast(p.Version, r.Version):
		return "is older than " + r.Version
	}
	return ""
}

func findPlugin(ps []*plugin, name string) *plugin {
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// pluginFor finds the plugin that brings a command. alm's own commands come
// first, so call it after lookup.
func pluginFor(ps []*plugin, word string) (*plugin, *pluginCommand) {
	for _, p := range ps {
		for i, c := range p.Commands {
			if c.Name == word || slices.Contains(c.Aliases, word) {
				return p, &p.Commands[i]
			}
		}
	}
	return nil, nil
}

// env is what a plugin's program gets besides the user's environment.
func (p *plugin) env() []string { return pluginEnv(p.Name, p.dir(), p.dataDir()) }

func pluginEnv(name, dir, data string) []string {
	exe, _ := os.Executable()
	return []string{
		"ALM_PLUGIN_API=" + strconv.Itoa(pluginAPI),
		"ALM_PLUGIN_NAME=" + name,
		"ALM_PLUGIN_DIR=" + dir,
		"ALM_PLUGIN_HOME=" + data,
		"ALM_BIN=" + exe,
		"ALM_VERSION=" + getVersion(),
	}
}

// runPluginCommand hands `alm WORD ARGS…` to the plugin that brings WORD.
func runPluginCommand(args []string) error {
	p, c := pluginFor(loadPlugins(), args[0])
	if p == nil {
		return fmt.Errorf("unknown command %q (see `alm --help`)", args[0])
	}
	if !p.state.Enabled {
		return fmt.Errorf("%s belongs to the plugin %s, which is off (alm plugins enable %s)", args[0], p.Name, p.Name)
	}
	if p.problem != "" {
		return fmt.Errorf("the plugin %s can't run: %s", p.Name, p.problem)
	}
	return p.exec(append([]string{c.Name}, args[1:]...))
}

// exec replaces alm with the plugin's program.
func (p *plugin) exec(args []string) error {
	if err := os.MkdirAll(p.dataDir(), 0o755); err != nil {
		return err
	}
	if err := execArgv(append([]string{pluginExe(p.dir(), p.Name)}, args...), p.env()); err != nil {
		return fmt.Errorf("starting the plugin %s: %w", p.Name, err)
	}
	return nil
}

// completePlugin answers `alm __complete plugin FORMAT COMMAND CUR PRIOR…`, in
// the same form as completeScript.
func completePlugin(args []string) {
	if len(args) < 3 {
		return
	}
	format, word, cur, prior := args[0], args[1], strings.TrimPrefix(args[2], "cur:"), args[3:]
	if c := lookup(word); c != nil {
		if c.name == "plugins" {
			for _, x := range completePlugins(prior) {
				printCandidate(format, x)
			}
		}
		return
	}
	p, c := pluginFor(loadPlugins(), word)
	if p == nil || !p.active() || !c.Complete {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pluginExe(p.dir(), p.Name), append([]string{"__complete", c.Name, cur}, prior...)...)
	cmd.Env = append(os.Environ(), p.env()...)
	cmd.WaitDelay = time.Second
	out, _ := cmd.Output()
	for _, line := range strings.Split(string(out), "\n") {
		w, d, _ := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		switch w {
		case "":
		case "@files", "@dirs":
			fmt.Println(w)
		default:
			printCandidate(format, candidate{w, d})
		}
	}
}

func completePlugins(prior []string) (out []candidate) {
	if len(prior) == 0 {
		return []candidate{{"ls", "List plugins"}, {"install", "Install a plugin"}, {"update", "Update plugins"},
			{"enable", "Turn a plugin on"}, {"disable", "Turn a plugin off, keep it installed"}, {"rm", "Remove a plugin"}}
	}
	if verb(prior[0], "ls") == "ls" {
		pluginsList.complete(func(name, desc string) { out = append(out, candidate{name, desc}) })
		return out
	}
	for _, p := range loadPlugins() {
		switch verb(prior[0], "update", "rm", "enable", "disable") {
		case "update", "rm":
		case "enable":
			if p.state.Enabled {
				continue
			}
		case "disable":
			if !p.state.Enabled {
				continue
			}
		default:
			continue
		}
		out = append(out, candidate{p.Name, p.Summary})
	}
	return out
}

// pluginMCPTools are the tools of the plugins that are on, as alm_PLUGIN_TOOL.
func pluginMCPTools() (out []*mcpTool) {
	for _, p := range loadPlugins() {
		if !p.active() {
			continue
		}
		for _, t := range p.Tools {
			in := t.InputSchema
			if in == nil {
				in = map[string]any{"type": "object"}
			}
			read := t.Access == "read"
			out = append(out, &mcpTool{
				Name: "alm_" + strings.ReplaceAll(p.Name, "-", "_") + "_" + t.Name, Title: t.Title,
				Description: t.Description, InputSchema: in,
				Annotations: map[string]any{"readOnlyHint": read, "destructiveHint": !read, "openWorldHint": !read},
				writes:      t.Access == "write",
				runs:        !read && t.Access != "write", // it didn't say, so assume the most
				run:         func(a map[string]any) (string, error) { return p.callTool(t.Name, a) },
			})
		}
	}
	return out
}

const pluginToolTimeout = 10 * time.Minute

// callTool runs `alm-NAME __tool TOOL` with the arguments as JSON on stdin.
func (p *plugin) callTool(tool string, args map[string]any) (string, error) {
	in, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(p.dataDir(), 0o755); err != nil {
		return "", err
	}
	cmd := exec.Command(pluginExe(p.dir(), p.Name), "__tool", tool)
	cmd.Env = append(append(os.Environ(), "ALM_WRAPPED=1", "NO_COLOR=1", "TERM=dumb", "CI=1"), p.env()...)
	cmd.Stdin = strings.NewReader(string(in))
	stdout, stderr := &capped{n: 256 << 10}, &capped{n: 32 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 5 * time.Second
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	timedOut := make(chan struct{})
	timer := time.AfterFunc(pluginToolTimeout, func() { close(timedOut); killTree(cmd) })
	err = cmd.Wait()
	timer.Stop()
	select {
	case <-timedOut:
		return stdout.String(), fmt.Errorf("stopped after %s", pluginToolTimeout)
	default:
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = errors.New(msg)
		}
		return stdout.String(), err
	}
	return stdout.String(), nil
}

var pluginsList = &listSpec{
	cmd: "plugins ls", active: "the plugins that are on", off: "off",
	empty: "no plugins installed (alm plugins install NAME, or github.com/ORG/REPO)",
	cols: []listCol{
		{name: "Name", head: "NAME"},
		{name: "Version", head: "VERSION"},
		{name: "Needs", head: "NEEDS"},
		{name: "Source", head: "SOURCE"},
		{name: "Status", head: "STATUS", values: []string{"on", "off", "broken"}},
		{name: "Commands", head: "COMMANDS", show: colLong},
		{name: "Installed", head: "INSTALLED", show: colLong},
		{name: "About", head: "ABOUT", max: 80},
	},
	keys: map[string]string{"note": "about"},
}

func pluginList(args []string) error {
	o, err := pluginsList.parse(args)
	if o == nil {
		return err
	}
	type row struct {
		Name     string   `json:"name"`
		Version  string   `json:"version"`
		Status   string   `json:"status"` // on, off or broken
		Problem  string   `json:"problem,omitempty"`
		Summary  string   `json:"summary"`
		Commands []string `json:"commands"`
		Requires []string `json:"requires"`
		Source   string   `json:"source"`
		Linked   bool     `json:"linked,omitempty"`
	}
	var items []listItem
	for _, p := range loadPlugins() {
		r := row{Name: p.Name, Version: p.Version, Status: "on", Problem: p.problem, Summary: p.Summary,
			Commands: []string{}, Requires: []string{}, Source: p.state.Source, Linked: p.state.Linked}
		switch {
		case !p.state.Enabled:
			r.Status = "off"
		case p.problem != "":
			r.Status = "broken"
		}
		for _, c := range p.Commands {
			r.Commands = append(r.Commands, c.Name)
		}
		for _, d := range p.Requires {
			r.Requires = append(r.Requires, d.Name)
		}
		about := r.Summary
		if r.Status == "broken" {
			about = r.Problem
		}
		// A broken one shows without -a: it's on, and needs a look.
		items = append(items, listItem{active: p.state.Enabled, when: p.state.Installed, json: r, times: map[string]time.Time{"Installed": p.state.Installed},
			vals: map[string]string{"Name": r.Name, "Version": r.Version, "Needs": strings.Join(r.Requires, ", "), "Source": tildePath(r.Source),
				"Status": r.Status, "Commands": strings.Join(r.Commands, ", "), "About": about}})
	}
	return runList(pluginsList, o, items)
}
