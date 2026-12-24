// Command alm manages permanent shell aliases with completions.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

type command struct {
	name     string
	aliases  []string
	usage    string
	summary  string
	mutating bool
	// passthrough commands hand their arguments on untouched (no -h handling).
	passthrough bool
	// ownsH commands use -h themselves (ls -h: human-readable); only --help shows help.
	ownsH bool
	run   func(args []string) error
}

var commands []*command

func init() {
	commands = []*command{
		{name: "ls", aliases: []string{"list", "l"}, usage: "ls [-altrh1] [-d] [-f|--filter key=value] [--format TEMPLATE|table|json] [--no-trunc] [-q|--names] [--json]", summary: "list aliases (-a all, -d disabled, -l long, -t by time, -r reverse, -h human times, -1 names)", ownsH: true, run: cmdList},
		{name: "set", aliases: []string{"add", "a", "s", "i", "new"}, usage: "set [-m <note>] <name> <command...>", summary: "create or update an alias (also: set name='command')", mutating: true, run: cmdSet},
		{name: "script", aliases: []string{"sh", "sc"}, usage: "script [-a <name>] [--link] [--shell <sh>] [-e] [-m <note>] <name|file> [file]", summary: "save a shell script as an alias (file, pipe, or paste)", mutating: true, run: cmdScript},
		{name: "run", aliases: []string{"r", "x"}, usage: "run <name> [args...]", summary: "run an alias or script directly", passthrough: true, run: cmdRun},
		{name: "edit", aliases: []string{"ed"}, usage: "edit <name>", summary: "edit an alias or its script in $EDITOR", mutating: true, run: cmdEdit},
		{name: "show", aliases: []string{"get", "which", "cat"}, usage: "show [--path|--home] <name>", summary: "print an alias's command or script", run: cmdShow},
		{name: "disable", aliases: []string{"d", "off"}, usage: "disable <name...>", summary: "deactivate an alias but keep it saved", mutating: true, run: cmdToggle(false)},
		{name: "enable", aliases: []string{"e", "on"}, usage: "enable <name...>", summary: "re-activate a disabled alias", mutating: true, run: cmdToggle(true)},
		{name: "rm", aliases: []string{"u", "remove", "unset", "del", "delete"}, usage: "rm <name...>", summary: "delete an alias permanently", mutating: true, run: cmdRemove},
		{name: "rename", aliases: []string{"mv"}, usage: "rename <old> <new>", summary: "rename an alias", mutating: true, run: cmdRename},
		{name: "install", aliases: []string{"examples"}, usage: "install [example...] [--all] [-l|--list] [--json] [--as <name>] [--no-setup] [-f|--force] [--ref <branch|tag>] [--from <dir|url>]", summary: "pick examples from the alm repo and save them as scripts", mutating: true, run: cmdInstall},
		{name: "import", usage: "import [file] [--disabled] [--force]", summary: "import existing aliases (e.g. `alias | alm import`)", mutating: true, run: cmdImport},
		{name: "init", usage: "init <zsh|bash|fish|powershell>", summary: "print shell integration (add to your shell rc)", run: cmdInit},
		{name: "export", usage: "export <zsh|bash|fish|powershell|json>", summary: "print active aliases as shell code or JSON", run: cmdExport},
		{name: "completion", usage: "completion <zsh|bash|fish|powershell>", summary: "print only the completion script", run: cmdCompletion},
		{name: "shortcuts", aliases: []string{"shortcut", "siri"}, usage: "shortcuts <name> [-y] [args... -t \"Siri phrase\" [--ask \"question\"]] [--silent] [-o folder] [--no-open]", summary: "make Siri shortcuts for an alias and each of its commands (macOS)", passthrough: true, run: cmdShortcut},
		{name: "serve", aliases: []string{"sv"}, usage: "serve [dev|start|build|preview|static|docker|compose|run] [DIR|REPO] [-p port] [-n name] [--proxy host] | ls | stop | restart | logs | open | url | cd | pull | rm | prune | detect", summary: "run a project, folder or git repo in the background on its own port", passthrough: true, run: cmdServe},
		{name: "proxy", aliases: []string{"px"}, usage: "proxy [--source=serve|docker|port] [--http] <target> <hostname>[/path] [--if-header H] [--if-cookie C] | ls | rm | apply | open | url | setup | status | logs | restart | stop", summary: "give a serve instance, container or port an https name like pr.git", passthrough: true, run: cmdProxy},
		{name: "plugins", aliases: []string{"plugin"}, usage: "plugins [ls] | install <name|github.com/org/repo|folder...> | update [name...] | enable | disable | rm <name...>", summary: "add commands to alm with plugins", passthrough: true, run: cmdPlugins},
		{name: "mcp", usage: "mcp [--read-only] [--no-run]", summary: "serve your aliases to AI clients over MCP (claude mcp add alm -- alm mcp)", run: cmdMCP},
		{name: "path", usage: "path", summary: "print the location of the alias store", run: cmdPath},
		{name: "help", aliases: []string{"h"}, usage: "help", summary: "show this help", run: func([]string) error { printHelp(os.Stdout); return nil }},
		{name: "version", usage: "version", summary: "print version", run: func([]string) error { fmt.Println("alm", getVersion()); return nil }},
	}
}

func lookup(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
		for _, a := range c.aliases {
			if a == name {
				return c
			}
		}
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, red("alm: ")+err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printHelp(os.Stdout)
		return nil
	}
	switch args[0] {
	case "-h", "--help":
		printHelp(os.Stdout)
		return nil
	case "-v", "-V", "--version":
		fmt.Println("alm", getVersion())
		return nil
	case "__complete":
		return cmdComplete(args[1:])
	}
	c := lookup(args[0])
	if c == nil {
		return runPluginCommand(args)
	}
	for _, a := range args[1:] {
		if a == "--" || c.passthrough {
			break
		}
		if (a == "-h" && !c.ownsH) || a == "--help" {
			fmt.Printf("usage: alm %s\n\n  %s\n", c.usage, c.summary)
			if len(c.aliases) > 0 {
				fmt.Printf("\n  aliases: %s\n", strings.Join(c.aliases, ", "))
			}
			return nil
		}
	}
	if err := c.run(args[1:]); err != nil {
		return err
	}
	if c.mutating && os.Getenv("ALM_WRAPPED") == "" {
		fmt.Fprintln(os.Stderr, dim("hint: shell integration isn't loaded here, so open a new shell to apply this (setup: `alm --help`)"))
	}
	return nil
}

func getVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, "%s — permanent shell aliases, with completions\n\n", bold("alm"))
	fmt.Fprintf(w, "%s\n  alm <command> [args]\n\n%s\n", bold("USAGE"), bold("COMMANDS"))
	for _, c := range commands {
		al := ""
		if len(c.aliases) > 0 {
			al = dim(" (" + strings.Join(c.aliases, ", ") + ")")
		}
		fmt.Fprintf(w, "  %-11s %s%s\n", c.name, c.summary, al)
	}
	printPluginHelp(w)
	fmt.Fprintf(w, `
%s
  alm set brewup 'brew update && brew upgrade'
  alm ls -a
  alm disable brewup     # keep it, but stop aliasing
  alm enable brewup
  alm rm brewup
  alias | alm import     # adopt your existing aliases
  alm script deploy ./deploy.sh   # save a script as an alias (or pipe / paste it)
  alm run deploy prod    # run any alias or script directly

%s
  zsh:  echo 'eval "$(alm init zsh)"'  >> ~/.zshrc
  bash: echo 'eval "$(alm init bash)"' >> ~/.bashrc
  fish: echo 'alm init fish | source'  >> ~/.config/fish/config.fish
  pwsh: Add-Content $PROFILE 'alm init powershell | Out-String | Invoke-Expression'

Aliases are stored in %s (override with $ALM_FILE).
`, bold("EXAMPLES"), bold("SETUP"), displayStorePath())
}

func displayStorePath() string {
	p, err := storePath()
	if err != nil {
		return "~/.config/alm/aliases.json"
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return p
}

// splitFlags separates leading flags from positional args. Parsing stops at
// "--" or the first positional argument when stopAtPositional is true.
func splitFlags(args []string, stopAtPositional bool) (flags map[string]string, pos []string) {
	return splitFlagsWith(args, stopAtPositional, valueFlags)
}

// splitFlagsWith is splitFlags with a command-specific set of value flags.
func splitFlagsWith(args []string, stopAtPositional bool, valueFlags map[string]string) (flags map[string]string, pos []string) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			return
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			if key, ok := valueFlags[a]; ok {
				if i+1 < len(args) {
					flags[key] = args[i+1]
					i++
				}
				continue
			}
			if k, v, ok := strings.Cut(a, "="); ok {
				flags[strings.TrimLeft(k, "-")] = v
				continue
			}
			if !strings.HasPrefix(a, "--") && len(a) > 2 { // -ad => -a -d
				for _, ch := range a[1:] {
					flags[string(ch)] = "true"
				}
				continue
			}
			flags[strings.TrimLeft(a, "-")] = "true"
			continue
		}
		pos = append(pos, a)
		if stopAtPositional {
			pos = append(pos, args[i+1:]...)
			return
		}
	}
	return
}

// valueFlags take the next argument as their value.
var valueFlags = map[string]string{"-m": "note", "--note": "note", "--message": "note", "--shell": "shell"}

func has(flags map[string]string, keys ...string) bool {
	for _, k := range keys {
		if _, ok := flags[k]; ok {
			return true
		}
	}
	return false
}

func cmdList(args []string) error {
	filterArgs, args := takeRepeated(args, "-f", "--filter")
	formats, args := takeRepeated(args, "--format")
	flags, pos := splitFlags(args, false)
	if len(pos) > 0 {
		return fmt.Errorf("ls takes no arguments (got %q); to search, use --filter name=%s", pos[0], pos[0])
	}
	filter, err := parseListFilter(filterArgs)
	if err != nil {
		return err
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	// A status filter decides enabled/disabled itself, so it implies -a.
	all := has(flags, "a", "all") || len(filter["status"]) > 0
	var items []Alias
	switch {
	case has(flags, "d", "disabled"):
		items = s.Filter(isDisabled)
	case all:
		items = s.Filter(nil)
	default:
		items = s.Filter(isEnabled)
	}
	if len(filter) > 0 {
		kept := items[:0:0]
		for _, a := range items {
			if filter.match(a) {
				kept = append(kept, a)
			}
		}
		if len(kept) == 0 && len(items) > 0 && !has(flags, "json", "names", "q", "quiet", "1") {
			fmt.Fprintln(os.Stderr, dim("no aliases match the filter"))
			return nil
		}
		items = kept
	}
	if len(formats) > 0 {
		return printFormat(items, formats[len(formats)-1])
	}
	if has(flags, "json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(items)
	}
	// -t: newest change first (like ls -t); -r: reverse whichever order.
	if has(flags, "t") {
		slices.SortStableFunc(items, func(a, b Alias) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	}
	if has(flags, "r", "reverse") {
		slices.Reverse(items)
	}
	if has(flags, "names", "q", "quiet", "1") {
		for _, a := range items {
			fmt.Println(a.Name)
		}
		return nil
	}
	if len(items) == 0 {
		if len(s.Aliases) == 0 {
			fmt.Fprintln(os.Stderr, dim("no aliases yet — try: alm set ll 'ls -la'"))
		} else {
			fmt.Fprintln(os.Stderr, dim(fmt.Sprintf("nothing to show (%d saved; use `alm ls -a`)", len(s.Aliases))))
		}
		return nil
	}
	long := has(flags, "l", "long")
	printTable(items, tableOpts{
		status: all || long || has(flags, "d", "disabled"),
		long:   long,
		human:  has(flags, "h", "human"),
		trunc:  !has(flags, "no-trunc"),
	})
	if !all {
		if n := len(s.Filter(isDisabled)); n > 0 {
			fmt.Fprintln(os.Stderr, dim(fmt.Sprintf("+%d disabled (alm ls -a)", n)))
		}
	}
	return nil
}

func cmdSet(args []string) error {
	flags, pos := splitFlags(args, true)
	note := flags["note"]
	if len(pos) == 0 {
		return errors.New("usage: alm set <name> <command...>")
	}
	name, cmdText := pos[0], strings.Join(pos[1:], " ")
	if len(pos) == 1 {
		n, v, ok := strings.Cut(pos[0], "=")
		if !ok {
			return fmt.Errorf("missing command for %q (usage: alm set %s '<command>')", pos[0], pos[0])
		}
		name, cmdText = n, v
	}
	cmdText = strings.TrimSpace(cmdText)
	s, err := loadStore()
	if err != nil {
		return err
	}
	prev := s.Get(name)
	var prevCmd string
	var oldScript *Alias
	if prev != nil {
		prevCmd = describeAlias(*prev)
		if prev.Script != nil {
			cp := *prev
			oldScript = &cp
		}
	}
	created, err := s.Set(name, cmdText, note)
	if err != nil {
		return err
	}
	if err := s.Save(); err != nil {
		return err
	}
	removeScriptCopy(oldScript)
	if created {
		fmt.Printf("%s %s → %s\n", green("+"), cyan(name), cmdText)
		if p, err := exec.LookPath(name); err == nil {
			fmt.Fprintln(os.Stderr, yellow("note: ")+fmt.Sprintf("%q shadows %s (use `command %s` to reach it)", name, p, name))
		}
	} else if prevCmd != cmdText {
		fmt.Printf("%s %s → %s %s\n", yellow("~"), cyan(name), cmdText, dim("(was: "+prevCmd+")"))
	} else {
		fmt.Printf("%s %s → %s %s\n", green("✓"), cyan(name), cmdText, dim("(unchanged)"))
	}
	return nil
}

func cmdShow(args []string) error {
	flags, pos := splitFlags(args, false)
	if len(pos) != 1 {
		return errors.New("usage: alm show [--path] <name>")
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	a := s.Get(pos[0])
	if a == nil {
		return fmt.Errorf("no alias named %q", pos[0])
	}
	if a.Script == nil {
		fmt.Println(a.Command)
		return nil
	}
	if has(flags, "p", "path") {
		fmt.Println(a.scriptFile())
		return nil
	}
	if has(flags, "home") {
		fmt.Println(a.scriptHome())
		return nil
	}
	b, err := os.ReadFile(a.scriptFile())
	if err != nil {
		return err
	}
	os.Stdout.Write(b)
	return nil
}

func cmdToggle(enable bool) func([]string) error {
	return func(args []string) error {
		verb := "disable"
		if enable {
			verb = "enable"
		}
		if len(args) == 0 {
			return fmt.Errorf("usage: alm %s <name...>", verb)
		}
		s, err := loadStore()
		if err != nil {
			return err
		}
		var missing []string
		changed := false
		for _, n := range args {
			a := s.Get(n)
			if a == nil {
				missing = append(missing, n)
				continue
			}
			if a.Enabled == enable {
				fmt.Printf("%s %s already %sd\n", dim("·"), cyan(n), verb)
				continue
			}
			a.Enabled = enable
			changed = true
			if enable {
				fmt.Printf("%s %s enabled\n", green("●"), cyan(n))
			} else {
				fmt.Printf("%s %s disabled\n", dim("○"), cyan(n))
			}
		}
		if changed {
			if err := s.Save(); err != nil {
				return err
			}
		}
		return missingErr(missing)
	}
}

func cmdRemove(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: alm rm <name...>")
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	var missing []string
	var removed []*Alias
	changed := false
	for _, n := range args {
		a := s.Get(n)
		if a == nil {
			missing = append(missing, n)
			continue
		}
		cp := *a
		removed = append(removed, &cp)
		s.Remove(n)
		changed = true
		fmt.Printf("%s %s %s\n", red("-"), cyan(n), dim("(was: "+describeAlias(cp)+")"))
	}
	if changed {
		if err := s.Save(); err != nil {
			return err
		}
		for _, a := range removed {
			removeScriptCopy(a)
			if a.Script != nil {
				if _, err := os.Stat(a.scriptHome()); err == nil {
					fmt.Println(dim("  kept its data in " + tildePath(a.scriptHome())))
				}
			}
		}
	}
	return missingErr(missing)
}

func cmdRename(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: alm rename <old> <new>")
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	if err := s.Rename(args[0], args[1]); err != nil {
		return err
	}
	a := s.Get(args[1])
	if a.Script != nil && !a.Script.Linked {
		oldFile := a.scriptFile()
		newRel := args[1] + filepath.Ext(a.Script.Path)
		a.Script.Path = newRel
		if err := os.Rename(oldFile, a.scriptFile()); err != nil {
			return fmt.Errorf("moving script: %w", err)
		}
	}
	// Keep `x='alm run <old> …'` aliases pointing at the script.
	for i := range s.Aliases {
		f := &s.Aliases[i]
		if target, preset, ok := f.runTarget(); ok && target == args[0] {
			f.Command = strings.Join(append([]string{"alm", "run", args[1]}, preset...), " ")
			fmt.Printf("%s %s → %s\n", yellow("~"), cyan(f.Name), f.Command)
		}
	}
	if err := s.Save(); err != nil {
		return err
	}
	fmt.Printf("%s %s → %s\n", yellow("~"), args[0], cyan(args[1]))
	return nil
}

func missingErr(missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("no alias named %s", strings.Join(quoteAll(missing), ", "))
}

func quoteAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = fmt.Sprintf("%q", s)
	}
	return out
}

func cmdImport(args []string) error {
	flags, pos := splitFlags(args, false)
	var r io.Reader = os.Stdin
	if len(pos) > 1 {
		return errors.New("usage: alm import [file] [--disabled] [--force]")
	}
	if len(pos) == 1 && pos[0] != "-" {
		f, err := os.Open(pos[0])
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	} else if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		return errors.New("nothing to import: pipe aliases in, e.g. `alias | alm import`, or pass a file")
	}
	parsed, skipped := parseAliasDefs(r)
	s, err := loadStore()
	if err != nil {
		return err
	}
	force := has(flags, "f", "force")
	disabled := has(flags, "disabled")
	added, updated, kept := 0, 0, 0
	for _, p := range parsed {
		if err := validateName(p.Name); err != nil {
			skipped = append(skipped, p.Name)
			continue
		}
		existing := s.Get(p.Name)
		if existing != nil && !force {
			kept++
			continue
		}
		created, err := s.Set(p.Name, p.Command, "")
		if err != nil {
			skipped = append(skipped, p.Name)
			continue
		}
		if disabled {
			s.Get(p.Name).Enabled = false
		}
		if created {
			added++
		} else {
			updated++
		}
	}
	if added+updated > 0 {
		if err := s.Save(); err != nil {
			return err
		}
	}
	fmt.Printf("imported %s new, %d updated, %d already present", green(fmt.Sprint(added)), updated, kept)
	if kept > 0 && !force {
		fmt.Print(dim(" (use --force to overwrite)"))
	}
	fmt.Println()
	if len(skipped) > 0 {
		fmt.Fprintln(os.Stderr, dim("skipped: "+strings.Join(skipped, ", ")))
	}
	return nil
}

func cmdPath(args []string) error {
	p, err := storePath()
	if err != nil {
		return err
	}
	fmt.Println(p)
	return nil
}

func shellArg(args []string, verb string, extra ...string) (string, error) {
	valid := append([]string{"zsh", "bash", "fish", "powershell"}, extra...)
	if len(args) != 1 {
		return "", fmt.Errorf("usage: alm %s <%s>", verb, strings.Join(valid, "|"))
	}
	if args[0] == "pwsh" || args[0] == "ps" {
		return "powershell", nil
	}
	for _, v := range valid {
		if args[0] == v {
			return v, nil
		}
	}
	return "", fmt.Errorf("unsupported shell %q (want one of: %s)", args[0], strings.Join(valid, ", "))
}

func cmdInit(args []string) error {
	sh, err := shellArg(args, "init")
	if err != nil {
		return err
	}
	fmt.Print(initScript(sh))
	return nil
}

func cmdCompletion(args []string) error {
	sh, err := shellArg(args, "completion")
	if err != nil {
		return err
	}
	fmt.Print(completionScript(sh))
	return nil
}

func cmdExport(args []string) error {
	sh, err := shellArg(args, "export", "json")
	if err != nil {
		return err
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	if sh == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(s.Filter(nil))
	}
	fmt.Print(renderAliases(sh, s.Filter(isEnabled)))
	return nil
}

// cmdComplete is the hidden helper used by completion scripts.
// usage: alm __complete <commands|all|active|disabled> [zsh|fish|plain]
func cmdComplete(args []string) error {
	if len(args) == 0 {
		return nil
	}
	format := "plain"
	if len(args) > 1 {
		format = args[1]
	}
	emit := func(name, desc string) {
		desc = strings.Join(strings.Fields(desc), " ")
		if r := []rune(desc); len(r) > 70 {
			desc = string(r[:69]) + "…"
		}
		switch format {
		case "zsh":
			fmt.Printf("%s:%s\n", strings.ReplaceAll(name, ":", `\:`), desc)
		case "fish":
			fmt.Printf("%s\t%s\n", name, desc)
		default:
			fmt.Println(name)
		}
	}
	if args[0] == "script" {
		return completeScript(args[1:])
	}
	if args[0] == "plugin" {
		completePlugin(args[1:])
		return nil
	}
	if args[0] == "serve" {
		completeServe(args[2:], emit)
		return nil
	}
	if args[0] == "proxy" {
		completeProxy(args[2:], emit)
		return nil
	}
	if args[0] == "commands" {
		for _, c := range commands {
			emit(c.name, c.summary)
		}
		for _, p := range loadPlugins() {
			for _, c := range p.Commands {
				if p.active() && lookup(c.Name) == nil {
					emit(c.Name, c.Summary)
				}
			}
		}
		return nil
	}
	s, err := loadStore()
	if err != nil {
		return nil // never break completion
	}
	var f func(Alias) bool
	switch args[0] {
	case "active":
		f = isEnabled
	case "disabled":
		f = isDisabled
	}
	for _, a := range s.Filter(f) {
		desc := describeAlias(a)
		if !a.Enabled && args[0] == "all" {
			desc = "(disabled) " + desc
		}
		emit(a.Name, desc)
	}
	return nil
}
