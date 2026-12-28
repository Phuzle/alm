package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const pluginsUsage = `usage: alm plugins [ls] [-a] [options]          (alm plugins ls --help)
       alm plugins install <name|github.com/ORG/REPO|FOLDER>[@version]… [-y] [--no-deps] [--link]
       alm plugins update [name…] [-y] [--no-deps]
       alm plugins enable | disable <name…>
       alm plugins rm <name…> [--purge] [-y]

  alm plugins ls                          the ones that are on (-a: all)
  alm plugins install preview             a plugin by phuzle (github.com/phuzle/alm-preview)
  alm plugins install github.com/o/r@v1   anyone's, at one release
  alm plugins install ./my-plugin --link  your own, run from its folder

  -q, --quiet  print only errors
  -y, --yes    don't ask
  --no-deps    fail when a required plugin is missing, instead of offering it
  --purge      also delete the plugin's data

Plugins are programs that run with your permissions, so install ones you trust.
How to write one: https://github.com/phuzle/alm/blob/main/docs/plugins.md`

type pluginOpts struct{ yes, noDeps, link, purge bool }

// pluginSubs are the subcommands of alm plugins and their options.
var pluginSubs = map[string]string{
	"install": "--no-deps --link", "update": "--no-deps -a,--all", "enable": "", "disable": "", "rm": "--purge",
}

func cmdPlugins(args []string) error {
	if rest, ok := pluginsList.asked(args); ok {
		return pluginList(rest)
	}
	if args[0] == "service" { // what the login service runs
		return runPluginService(args[1:])
	}
	if wantsHelp(args, false) || args[0] == "help" {
		fmt.Println(pluginsUsage)
		return nil
	}
	sub := verb(args[0], "install", "update", "enable", "disable", "rm")
	spec, ok := pluginSubs[sub]
	if !ok {
		return fmt.Errorf("unknown command %q\n\n%s", args[0], pluginsUsage)
	}
	p, err := parseArgs("plugins", commonOpts+spec, args[1:], false)
	if err != nil {
		return err
	}
	names := p.pos
	switch {
	case len(names) == 0 && sub != "update":
		return fmt.Errorf("name a plugin\n\n%s", pluginsUsage)
	case len(names) > 0 && p.has("all"):
		return errors.New("name plugins or use --all, not both at once")
	}
	o := pluginOpts{yes: p.has("yes"), noDeps: p.has("no-deps"), link: p.has("link"), purge: p.has("purge")}
	return quietly(p.has("quiet"), func() error {
		switch sub {
		case "install":
			return pluginInstall(names, o)
		case "update":
			return pluginUpdate(names, o)
		case "enable":
			return pluginEnable(names)
		case "disable":
			return pluginDisable(names)
		}
		return pluginRemove(names, o)
	})
}

func printPluginHelp(w io.Writer) {
	title := false
	for _, p := range loadPlugins() {
		for _, c := range p.Commands {
			if !p.active() || lookup(c.Name) != nil {
				continue
			}
			if !title {
				fmt.Fprintf(w, "\n%s\n", bold("PLUGINS"))
				title = true
			}
			al := ""
			if len(c.Aliases) > 0 {
				al = dim(" (" + strings.Join(c.Aliases, ", ") + ")")
			}
			fmt.Fprintf(w, "  %-11s %s%s\n", c.Name, c.Summary, al)
		}
	}
}

// lockPlugins keeps other alm processes from changing plugins meanwhile.
func lockPlugins() (func(), error) {
	if os.Getenv("ALM_PLUGIN_HOOK") != "" { // it would wait for itself
		return nil, errors.New("a plugin's setup can't change plugins (list them in requires instead)")
	}
	d, err := pluginsDir()
	if err != nil {
		return nil, err
	}
	return lockFile(filepath.Join(d, ".lock"))
}

// askYes asks a question; without a terminal it can't, and says what to add.
func askYes(q string) error {
	if !isTTY(os.Stdin) {
		return errors.New("add --yes to go ahead")
	}
	fmt.Fprint(os.Stderr, q+" [y/N] ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" { // /dev/null looks like a terminal
		fmt.Fprintln(os.Stderr)
		return errors.New("no answer; add --yes to go ahead")
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return errors.New("cancelled")
}

// ---------------------------------------------------------------- install --

// installPlan is what an install or update will change, requirements first.
type installPlan struct {
	installed []*plugin
	staged    map[string]*stagedPlugin
	order     []*stagedPlugin
	enable    []*plugin // installed but off, and needed now
	missing   []string  // with --no-deps
	tmp       string
	noDeps    bool
}

func newInstallPlan(o pluginOpts) (*installPlan, error) {
	d, err := pluginsDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(d, ".new-") // same disk as its final place
	return &installPlan{installed: readPlugins(), staged: map[string]*stagedPlugin{}, tmp: tmp, noDeps: o.noDeps}, err
}

func (pl *installPlan) add(src pluginSource, link bool) (*stagedPlugin, error) {
	fmt.Fprintln(os.Stderr, dim("getting "+tildePath(src.text)+"…"))
	st, err := stagePlugin(src, pl.tmp, link)
	if err != nil {
		return nil, err
	}
	if other := pl.staged[st.Name]; other != nil {
		return nil, fmt.Errorf("%s and %s are both named %s", other.src.text, src.text, st.Name)
	}
	pl.staged[st.Name] = st
	return st, nil
}

// resolve finds what the staged plugins require, and orders them.
func (pl *installPlan) resolve() error {
	seen := map[string]bool{}
	var need func(by string, reqs []pluginDep) error
	var visit func(st *stagedPlugin) error
	visit = func(st *stagedPlugin) error {
		if seen[st.Name] {
			return nil
		}
		seen[st.Name] = true
		if err := need(st.Name, st.Requires); err != nil {
			return err
		}
		pl.order = append(pl.order, st)
		return nil
	}
	need = func(by string, reqs []pluginDep) error {
		for _, r := range reqs {
			if lookup(r.Name) != nil {
				continue // part of alm
			}
			if st := pl.staged[r.Name]; st != nil {
				if err := visit(st); err != nil {
					return err
				}
				continue
			}
			p := findPlugin(pl.installed, r.Name)
			if p != nil && p.problem == "" && versionAtLeast(p.Version, r.Version) {
				if !seen[p.Name] {
					seen[p.Name] = true
					if err := need(p.Name, p.Requires); err != nil {
						return err
					}
					if !p.state.Enabled {
						pl.enable = append(pl.enable, p)
					}
				}
				continue
			}
			if pl.noDeps {
				pl.missing = append(pl.missing, r.Name+" (needed by "+by+")")
				continue
			}
			from := r.Source
			if from == "" {
				from = r.Name
			}
			src, err := parsePluginSource(from)
			if err == nil && src.repo == "" {
				err = errors.New("a requirement comes from a GitHub repo")
			}
			if err != nil {
				return fmt.Errorf("%s needs %s: %w", by, r.Name, err)
			}
			st, err := pl.add(src, false)
			if err != nil {
				return fmt.Errorf("%s needs %s: %w", by, r.Name, err)
			}
			if st.Name != r.Name {
				return fmt.Errorf("%s needs %s, but %s is the plugin %s", by, r.Name, src.text, st.Name)
			}
			st.dependency, st.neededBy = true, by
			if err := visit(st); err != nil {
				return err
			}
		}
		return nil
	}
	var names []string
	for n := range pl.staged {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		if err := visit(pl.staged[n]); err != nil {
			return err
		}
	}
	if len(pl.missing) > 0 {
		return fmt.Errorf("missing: %s", strings.Join(pl.missing, ", "))
	}
	return pl.check()
}

// check looks at how things would be afterwards: every plugin that is on has
// what it needs, and no two bring the same command.
func (pl *installPlan) check() error {
	var after []*plugin
	for _, p := range pl.installed {
		if pl.staged[p.Name] == nil {
			q := *p
			q.state.Enabled = q.state.Enabled || slices.Contains(pl.enable, p)
			after = append(after, &q)
		}
	}
	for _, st := range pl.order {
		after = append(after, &plugin{pluginManifest: st.pluginManifest, state: pluginState{Enabled: true}})
	}
	owner := map[string]string{}
	for _, p := range after {
		words := []string{}
		for _, c := range p.Commands {
			words = append(append(words, c.Name), c.Aliases...)
		}
		for _, w := range words {
			// A name alm itself took later only hides the plugin's; don't
			// let that block other installs.
			if lookup(w) != nil && pl.staged[p.Name] != nil {
				return fmt.Errorf("%s brings the command %q, which alm already has", p.Name, w)
			}
			if o := owner[w]; o != "" && (pl.staged[p.Name] != nil || pl.staged[o] != nil) {
				return fmt.Errorf("%s and %s both bring the command %q", o, p.Name, w)
			}
			owner[w] = p.Name
		}
	}
	for _, p := range after {
		if !p.active() {
			continue
		}
		for _, r := range p.Requires {
			if why := unmet(r, after); why != "" && (pl.staged[p.Name] != nil || pl.staged[r.Name] != nil) {
				return fmt.Errorf("%s needs %s, which %s", p.Name, r.Name, why)
			}
		}
	}
	return nil
}

// confirm shows the plan when it holds something the user didn't type, or
// code that isn't phuzle's.
func (pl *installPlan) confirm(o pluginOpts) error {
	ask := false
	for _, st := range pl.order {
		p := findPlugin(pl.installed, st.Name)
		if st.dependency || (st.src.repo != "" && !st.src.official() && (p == nil || p.state.Source != st.src.text)) {
			ask = true
		}
	}
	if !ask || o.yes {
		return nil
	}
	fmt.Fprintln(os.Stderr, "This installs:")
	for _, st := range pl.order {
		by := ""
		if st.neededBy != "" {
			by = dim(" (needed by " + st.neededBy + ")")
		}
		fmt.Fprintf(os.Stderr, "  %s %s from %s%s\n", bold(st.Name), st.Version, tildePath(st.src.text), by)
	}
	fmt.Fprintln(os.Stderr, dim("Plugins are programs that run with your permissions."))
	return askYes("Install?")
}

// run finishes an install or update: requirements, question, changes.
func (pl *installPlan) run(o pluginOpts) error {
	if err := pl.resolve(); err != nil {
		return err
	}
	if err := pl.confirm(o); err != nil {
		return err
	}
	return pl.applyAll()
}

func (pl *installPlan) applyAll() error {
	unlock, err := lockPlugins()
	if err != nil {
		return err
	}
	defer unlock()
	for _, p := range pl.enable {
		if err := p.turnOn(); err != nil {
			return err
		}
		fmt.Println("enabled", bold(p.Name), dim("(needed now)"))
	}
	for _, st := range pl.order {
		if err := pl.apply(st); err != nil {
			return fmt.Errorf("%s: %w", st.Name, err)
		}
	}
	return nil
}

func (pl *installPlan) apply(st *stagedPlugin) error {
	old := findPlugin(pl.installed, st.Name)
	p := &plugin{pluginManifest: st.pluginManifest, state: pluginState{
		Source: st.src.text, Tag: st.tag, Pinned: st.src.tag != "", Linked: st.linked, Dir: st.id,
		Enabled: true, Dependency: st.dependency, Installed: time.Now().UTC().Truncate(time.Second),
	}}
	if st.linked {
		p.state.Dir = st.dir
	}
	if old != nil {
		p.state.Dependency = old.state.Dependency && st.dependency
		if old.state.Enabled && old.problem == "" && old.dir() == p.dir() && !st.linked {
			if old.state.Tag != p.state.Tag || old.state.Pinned != p.state.Pinned || old.state.Source != p.state.Source {
				p.state.Installed = old.state.Installed
				if err := p.saveState(); err != nil {
					return err
				}
			}
			fmt.Println(bold(p.Name), p.Version, "is already installed")
			return nil
		}
	}
	fresh := false
	if !st.linked {
		if _, err := os.Stat(p.dir()); err != nil {
			if err := os.MkdirAll(filepath.Dir(p.dir()), 0o755); err != nil {
				return err
			}
			if err := renameFile(st.dir, p.dir()); err != nil {
				return err
			}
			fresh = true
		}
	}
	if p.Setup {
		if err := p.hook("__setup"); err != nil {
			if fresh {
				os.RemoveAll(p.dir())
			}
			return fmt.Errorf("its setup failed, so it wasn't installed: %w", err)
		}
	}
	if old != nil {
		old.stopServices()
	}
	if err := p.saveState(); err != nil {
		return err
	}
	verb := "installed"
	if old != nil && old.Version != "" {
		verb = "updated " + old.Version + " →"
	}
	fmt.Println(verb, green(p.Name), p.Version)
	p.cleanVersions()
	p.startServices()
	for _, e := range p.Enhances {
		if lookup(e.Name) != nil || findPlugin(pl.installed, e.Name) != nil || pl.staged[e.Name] != nil {
			continue
		}
		from := e.Source
		if from == "" {
			from = e.Name
		}
		why := e.Why
		if why == "" {
			why = "it can use " + e.Name
		}
		fmt.Fprintln(os.Stderr, dim("optional: "+why+" (alm plugins install "+from+")"))
	}
	return nil
}

func (p *plugin) saveState() error {
	if err := os.MkdirAll(p.root(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p.state, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(p.root(), "state.json"), append(b, '\n'), 0o644)
}

// cleanVersions deletes the files of other versions. One that is still running
// can't be deleted on Windows; the next update gets it.
func (p *plugin) cleanVersions() {
	d := filepath.Join(p.root(), "versions")
	es, _ := os.ReadDir(d)
	for _, e := range es {
		if p.state.Linked || e.Name() != p.state.Dir {
			os.RemoveAll(filepath.Join(d, e.Name()))
		}
	}
}

// hook runs the plugin's own setup or teardown in this terminal.
func (p *plugin) hook(name string) error {
	if err := os.MkdirAll(p.dataDir(), 0o755); err != nil {
		return err
	}
	cmd := exec.Command(pluginExe(p.dir(), p.Name), name)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	cmd.Env = append(append(os.Environ(), "ALM_PLUGIN_HOOK=1"), p.env()...)
	return cmd.Run()
}

func pluginInstall(names []string, o pluginOpts) error {
	pl, err := newInstallPlan(o)
	if err != nil {
		return err
	}
	defer os.RemoveAll(pl.tmp)
	for _, n := range names {
		src, err := parsePluginSource(n)
		if err != nil {
			return err
		}
		if _, err := pl.add(src, o.link); err != nil {
			return err
		}
	}
	return pl.run(o)
}

func pluginUpdate(names []string, o pluginOpts) error {
	pl, err := newInstallPlan(o)
	if err != nil {
		return err
	}
	defer os.RemoveAll(pl.tmp)
	ps, err := pickPlugins(pl.installed, names)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		ps = pl.installed
	}
	failed := 0
	for _, p := range ps {
		skip := ""
		switch {
		case p.state.Source == "":
			skip = p.problem
		case p.state.Linked:
			skip = "linked to " + tildePath(p.state.Dir) + ", so it's always current"
		case p.state.Pinned:
			skip = "stays at " + p.state.Tag + ", as installed (alm plugins install " + p.state.Source + " follows new releases)"
		case !p.state.Enabled:
			skip = "off"
		}
		if skip != "" {
			fmt.Println(bold(p.Name), dim(skip))
			continue
		}
		src, err := parsePluginSource(p.state.Source)
		if err == nil && src.repo != "" {
			var tag string
			if tag, err = latestTag(src.repo); err == nil && tag == p.state.Tag && p.problem == "" {
				fmt.Println(bold(p.Name), p.Version, "is the latest")
				continue
			}
		}
		if err == nil {
			var st *stagedPlugin
			if st, err = pl.add(src, false); err == nil && st.Name != p.Name {
				delete(pl.staged, st.Name)
				err = fmt.Errorf("%s is now the plugin %s", src.text, st.Name)
			}
			if err == nil {
				st.dependency = p.state.Dependency
			}
		}
		if err != nil {
			failed++
			fmt.Fprintln(os.Stderr, red(p.Name+": "+err.Error()))
		}
	}
	// A dependency that is only updated isn't news worth asking about.
	byUser := map[string]bool{}
	for n, st := range pl.staged {
		if st.dependency {
			byUser[n], st.dependency = true, false
		}
	}
	if len(pl.staged) > 0 {
		if err := pl.resolve(); err != nil {
			return err
		}
		if err := pl.confirm(o); err != nil {
			return err
		}
		for n := range byUser {
			pl.staged[n].dependency = true
		}
		if err := pl.applyAll(); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d not updated", failed)
	}
	return nil
}

// --------------------------------------------------- enable, disable, rm --

func pickPlugins(ps []*plugin, names []string) ([]*plugin, error) {
	var out []*plugin
	for _, n := range names {
		p := findPlugin(ps, n)
		if p == nil {
			return nil, fmt.Errorf("no plugin named %q is installed (see: alm plugins ls)", n)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// neededBy lists the plugins that require p, other than those in except.
func neededBy(p *plugin, ps, except []*plugin, onlyOn bool) (out []string) {
	for _, q := range ps {
		if slices.Contains(except, q) || (onlyOn && !q.state.Enabled) {
			continue
		}
		if slices.ContainsFunc(q.Requires, func(r pluginDep) bool { return r.Name == p.Name }) {
			out = append(out, q.Name)
		}
	}
	return out
}

func (p *plugin) turnOn() error {
	p.state.Enabled = true
	if err := p.saveState(); err != nil {
		return err
	}
	p.startServices()
	return nil
}

func pluginEnable(names []string) error {
	unlock, err := lockPlugins()
	if err != nil {
		return err
	}
	defer unlock()
	ps := readPlugins()
	picked, err := pickPlugins(ps, names)
	if err != nil {
		return err
	}
	was := map[*plugin]bool{}
	for _, p := range picked {
		was[p], p.state.Enabled = p.state.Enabled, true
	}
	checkRequires(ps)
	for _, p := range picked {
		if p.problem != "" {
			return fmt.Errorf("%s: %s", p.Name, p.problem)
		}
	}
	for _, p := range picked {
		if was[p] {
			fmt.Println(bold(p.Name), "is already on")
			continue
		}
		if err := p.turnOn(); err != nil {
			return err
		}
		fmt.Println("enabled", green(p.Name))
	}
	return nil
}

func pluginDisable(names []string) error {
	unlock, err := lockPlugins()
	if err != nil {
		return err
	}
	defer unlock()
	ps := readPlugins()
	picked, err := pickPlugins(ps, names)
	if err != nil {
		return err
	}
	for _, p := range picked {
		if by := neededBy(p, ps, picked, true); len(by) > 0 {
			return fmt.Errorf("%s is needed by %s", p.Name, strings.Join(by, ", "))
		}
	}
	for _, p := range picked {
		p.stopServices()
		p.state.Enabled = false
		if err := p.saveState(); err != nil {
			return err
		}
		fmt.Println("disabled", yellow(p.Name))
	}
	return nil
}

func pluginRemove(names []string, o pluginOpts) error {
	unlock, err := lockPlugins()
	if err != nil {
		return err
	}
	defer unlock()
	ps := readPlugins()
	picked, err := pickPlugins(ps, names)
	if err != nil {
		return err
	}
	for _, p := range picked {
		if by := neededBy(p, ps, picked, false); len(by) > 0 {
			return fmt.Errorf("%s is needed by %s", p.Name, strings.Join(by, ", "))
		}
	}
	if o.purge && !o.yes {
		for _, p := range picked {
			fmt.Fprintln(os.Stderr, "deletes "+tildePath(p.dataDir()))
		}
		if err := askYes("Delete this data for good?"); err != nil {
			return err
		}
	}
	// The ones that need others go first, so a teardown still has what it needs.
	for len(picked) > 0 {
		i := max(0, slices.IndexFunc(picked, func(p *plugin) bool { return len(neededBy(p, picked, nil, false)) == 0 }))
		p := picked[i]
		picked = slices.Delete(slices.Clone(picked), i, i+1)
		if err := p.remove(o.purge); err != nil {
			return fmt.Errorf("%s: %w", p.Name, err)
		}
		ps = slices.DeleteFunc(ps, func(q *plugin) bool { return q == p })
	}
	for _, p := range ps {
		if p.state.Dependency && len(neededBy(p, ps, nil, false)) == 0 {
			fmt.Fprintln(os.Stderr, dim("nothing needs "+p.Name+" any more (alm plugins rm "+p.Name+")"))
		}
	}
	return nil
}

func (p *plugin) remove(purge bool) error {
	p.stopServices()
	if p.Teardown && p.problem == "" {
		if err := p.hook("__teardown"); err != nil {
			if p.state.Enabled {
				p.startServices()
			}
			return fmt.Errorf("its cleanup failed, so it's still installed: %w", err)
		}
	}
	if err := os.Remove(filepath.Join(p.root(), "state.json")); err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(p.root(), "versions"))
	_ = os.RemoveAll(filepath.Join(p.root(), "logs"))
	if purge {
		if err := os.RemoveAll(p.dataDir()); err != nil {
			return err
		}
	}
	_ = os.Remove(p.dataDir()) // these two only when empty
	_ = os.Remove(p.root())
	kept := ""
	if _, err := os.Stat(p.dataDir()); err == nil {
		kept = dim(" (its data stays in " + tildePath(p.dataDir()) + ")")
	}
	fmt.Println("removed", p.Name+kept)
	return nil
}

// --------------------------------------------------------------- services --

func (p *plugin) startServices() {
	for _, s := range p.Services {
		if os.Getenv("ALM_PLUGIN_NO_SERVICES") != "" { // tests
			return
		}
		if !pluginServicesWork {
			fmt.Fprintln(os.Stderr, yellow("alm can't start background services on this system yet; run it yourself: alm plugins service "+p.Name+" "+s.Name))
			continue
		}
		log := filepath.Join(p.root(), "logs", s.Name+".log")
		err := os.MkdirAll(filepath.Dir(log), 0o755)
		if err == nil {
			err = pluginServiceStart(p.Name, s.Name, log)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, yellow("couldn't start "+p.Name+"'s "+s.Name+" service: "+err.Error()))
		}
	}
}

func (p *plugin) stopServices() {
	if os.Getenv("ALM_PLUGIN_NO_SERVICES") != "" {
		return
	}
	for _, s := range p.Services {
		pluginServiceRemove(p.Name, s.Name)
	}
}

func runPluginService(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: alm plugins service <plugin> <service>")
	}
	p := findPlugin(loadPlugins(), args[0])
	if p == nil || !p.active() {
		return fmt.Errorf("the plugin %s isn't on", args[0])
	}
	for _, s := range p.Services {
		if s.Name == args[1] {
			return p.exec(s.Args)
		}
	}
	return fmt.Errorf("%s has no service named %s", p.Name, args[1])
}
