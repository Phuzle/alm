package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

func isTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return p
}

// describeAlias is the one-line summary shown by ls and completions.
func describeAlias(a Alias) string {
	if a.Script == nil {
		return a.Command
	}
	d := "script " + tildePath(a.scriptFile())
	if a.Script.Linked {
		d += " (linked)"
	}
	return d
}

const scriptTemplate = `#!/usr/bin/env bash
# %s — saved with alm. Run it with: %s [args]
# Completions: add lines like  # alm:complete: start stop --verbose
# Keep config and state in "$ALM_SCRIPT_HOME" (a folder of its own).
set -euo pipefail

`

// cmdScript saves a shell script as an alias.
//
//	alm script <name> <file>      copy file (or --link to it)
//	alm script <file>             name taken from the file name
//	alm script <name> < file.sh   from stdin / a pipe
//	alm script <name>             paste it (or --edit to open $EDITOR)

func cmdScript(args []string) error {
	p, err := parseArgs("script", commonOpts+"-l,--link -e,--edit -m,--message,--note= --shell= -a,--as=", args, false)
	if err != nil {
		return err
	}
	return quietly(p.has("quiet"), func() error { return saveScript(p) })
}

func saveScript(p *parsedArgs) error {
	pos, link, edit, as := p.pos, p.has("link"), p.has("edit"), p.get("as")
	piped := !isTTY(os.Stdin)
	var name, file string
	if as != "" && len(pos) == 1 && !isFile(pos[0]) {
		if s, err := loadStore(); err == nil && s.Get(pos[0]) != nil {
			return addRunAlias(pos[0], as) // `alm sh colima -a colima-power`
		}
	}
	if as != "" {
		if len(pos) > 1 {
			return errors.New("use either --as <name> or a name argument, not both")
		}
		if len(pos) == 1 {
			file = pos[0]
		}
		pos = append([]string{as}, pos...)
	}
	switch len(pos) {
	case 0:
		return errors.New("usage: alm script <name> [file] (or pipe/paste the script)")
	case 1:
		looksLikePath := strings.ContainsAny(pos[0], `/\`) || filepath.Ext(pos[0]) != ""
		if isFile(pos[0]) && (looksLikePath || !piped) {
			file = pos[0]
			base := filepath.Base(file)
			name = strings.TrimSuffix(base, filepath.Ext(base))
		} else {
			name = pos[0]
		}
	case 2:
		name, file = pos[0], pos[1]
	default:
		return errors.New("usage: alm script <name> [file]")
	}
	if err := validateName(name); err != nil {
		return err
	}
	if link && (file == "" || file == "-") {
		return errors.New("--link needs a script file to point at")
	}

	var src []byte
	var err error
	switch {
	case file != "" && file != "-":
		src, err = os.ReadFile(file)
	case piped || file == "-":
		src, err = io.ReadAll(os.Stdin)
	case edit:
		src, err = editTemp(name, fmt.Sprintf(scriptTemplate, name, name))
	default:
		fmt.Fprintf(os.Stderr, "%s Paste the script for %s, then press %s on an empty line:\n", cyan("›"), cyan(name), eofKey())
		src, err = io.ReadAll(bufio.NewReader(os.Stdin))
	}
	if err != nil {
		return err
	}
	body := strings.ReplaceAll(string(src), "\r\n", "\n")
	if strings.TrimSpace(body) == "" || body == fmt.Sprintf(scriptTemplate, name, name) {
		return errors.New("script is empty, nothing saved")
	}

	s, err := loadStore()
	if err != nil {
		return err
	}
	prev := s.Get(name)
	var oldCopy string
	if prev != nil && prev.Script != nil && !prev.Script.Linked {
		oldCopy = prev.scriptFile()
	}

	sc := Script{Linked: link, Shell: p.get("shell")}
	if link {
		abs, err := filepath.Abs(file)
		if err != nil {
			return err
		}
		sc.Path = abs
	} else {
		dir, err := scriptsDir()
		if err != nil {
			return err
		}
		ext := ".sh"
		if file != "" && file != "-" && filepath.Ext(file) != "" {
			ext = filepath.Ext(file)
		}
		sc.Path = name + ext
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		dst := filepath.Join(dir, sc.Path)
		if err := os.WriteFile(dst, []byte(body), 0o755); err != nil {
			return err
		}
		if oldCopy != "" && oldCopy != dst {
			os.Remove(oldCopy)
		}
	}
	if sc.Shell == "" && prev != nil && prev.Script != nil {
		sc.Shell = prev.Script.Shell
	}
	if link && oldCopy != "" {
		os.Remove(oldCopy)
	}
	created, err := s.SetScript(name, sc, p.get("note"))
	if err != nil {
		return err
	}
	if err := s.Save(); err != nil {
		return err
	}
	a := *s.Get(name)
	mark := green("+")
	if !created {
		mark = yellow("~")
	}
	lines := strings.Count(strings.TrimRight(body, "\n"), "\n") + 1
	fmt.Printf("%s %s → %s %s\n", mark, cyan(name), describeAlias(a), dim(fmt.Sprintf("(%d lines)", lines)))
	fmt.Println(dim("  completions: " + specSummary(specFor(body))))
	if created {
		if p, err := exec.LookPath(name); err == nil {
			fmt.Fprintln(os.Stderr, yellow("note: ")+fmt.Sprintf("%q shadows %s", name, p))
		}
	}
	return nil
}

func eofKey() string {
	if runtime.GOOS == "windows" {
		return "Ctrl-Z then Enter"
	}
	return "Ctrl-D"
}

func specSummary(s compSpec) string {
	if len(s.Rules) == 0 {
		return "files (add `# alm:complete: …` lines to the script for more)"
	}
	words, flags, subs := 0, 0, 0
	for _, r := range s.Rules {
		if len(r.Ctx) > 0 && !r.isFlagCtx() {
			subs++
		}
		for _, c := range r.Cands {
			if strings.HasPrefix(c.Word, "-") {
				flags++
			} else {
				words++
			}
		}
	}
	src := "from # alm:complete lines"
	if s.Inferred {
		src = "inferred from the script"
	}
	parts := []string{fmt.Sprintf("%d words", words), fmt.Sprintf("%d flags", flags)}
	if subs > 0 {
		parts = append(parts, fmt.Sprintf("%d nested", subs))
	}
	return strings.Join(parts, ", ") + " — " + src
}

var cwdRe = regexp.MustCompile(`(?m)^\s*#+\s*alm:cwd\s*:?\s*(\S+)`)

// scriptCwd returns the value of a `# alm:cwd: <home|caller>` directive.
func scriptCwd(src string) string {
	if m := cwdRe.FindStringSubmatch(src); m != nil {
		return m[1]
	}
	return "caller"
}

// addRunAlias gives an existing script alias a second name.
func addRunAlias(target, name string) error {
	s, err := loadStore()
	if err != nil {
		return err
	}
	t := s.Get(target)
	if t == nil {
		return fmt.Errorf("no alias or script file named %q", target)
	}
	if t.Script == nil {
		if _, _, ok := t.runTarget(); !ok {
			return fmt.Errorf("%q is not a script alias (use: alm set %s %q)", target, name, t.Command)
		}
	}
	return cmdSet([]string{name, "alm run " + target})
}

// cmdRun runs an alias directly: a script with its interpreter, or a plain
// alias's command through the user's shell.
func cmdRun(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: alm run <name> [args...]")
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	invoked := args[0]
	a := s.Get(args[0])
	if a == nil {
		return fmt.Errorf("no alias named %q", args[0])
	}
	// `x='alm run y …'` runs y directly (up to a few hops, no loops).
	for hops := 0; a.Script == nil; hops++ {
		target, preset, ok := a.runTarget()
		if !ok || hops > 8 {
			break
		}
		next := s.Get(target)
		if next == nil {
			return fmt.Errorf("%q runs %q, which doesn't exist", a.Name, target)
		}
		args = append(append([]string{target}, preset...), args[1:]...)
		a = next
	}
	var argv []string
	if a.Script != nil {
		argv, err = scriptArgv(*a, args[1:])
	} else {
		argv, err = commandArgv(*a, args[1:])
	}
	if err != nil {
		return err
	}
	env := []string{"ALM_ALIAS=" + invoked}
	if a.Script != nil {
		home := a.scriptHome()
		if err := os.MkdirAll(home, 0o755); err != nil {
			return fmt.Errorf("creating %s: %w", home, err)
		}
		env = append(env, "ALM_SCRIPT_ID="+a.scriptID(), "ALM_SCRIPT_HOME="+home)
		// `# alm:cwd: home` runs the script inside its own folder, so it can
		// use ./config files; the caller's directory stays in $ALM_CALLER_PWD.
		if src, err := os.ReadFile(a.scriptFile()); err == nil && scriptCwd(string(src)) == "home" {
			if wd, err := os.Getwd(); err == nil {
				env = append(env, "ALM_CALLER_PWD="+wd)
			}
			if err := os.Chdir(home); err != nil {
				return err
			}
			env = append(env, "PWD="+home)
		}
	}
	return execArgv(argv, env)
}

// scriptArgv builds the command line that runs a script alias.
func scriptArgv(a Alias, args []string) ([]string, error) {
	file := a.scriptFile()
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("script for %q is missing: %w", a.Name, err)
	}
	first, _ := bufio.NewReader(f).ReadString('\n')
	f.Close()
	interp := shebang(first)
	if len(interp) == 0 {
		sh := a.Script.Shell
		if sh == "" {
			sh = "sh"
			if _, err := exec.LookPath("bash"); err == nil {
				sh = "bash"
			}
		}
		interp = strings.Fields(sh)
	}
	argv := append(append(interp, file), args...)
	p, err := lookInterpreter(argv[0])
	if err != nil {
		return nil, fmt.Errorf("cannot run %q: interpreter %s not found", a.Name, argv[0])
	}
	argv[0] = p
	return argv, nil
}

// shebang splits a #! line into argv, like the kernel (and `env -S`) would.
func shebang(line string) []string {
	line = strings.TrimSpace(strings.TrimPrefix(line, "\uFEFF"))
	if !strings.HasPrefix(line, "#!") {
		return nil
	}
	f := strings.Fields(line[2:])
	if len(f) == 0 {
		return nil
	}
	if runtime.GOOS == "windows" || !filepath.IsAbs(f[0]) {
		// No /usr/bin/env or /bin/bash on Windows: resolve the program on PATH.
		if path.Base(f[0]) == "env" {
			f = f[1:]
			if len(f) > 0 && f[0] == "-S" {
				f = f[1:]
			}
			if len(f) == 0 {
				return nil
			}
		}
		f[0] = path.Base(f[0])
	}
	return f
}

func lookInterpreter(p string) (string, error) {
	if filepath.IsAbs(p) {
		if _, err := os.Stat(p); err != nil {
			return "", err
		}
		return p, nil
	}
	return exec.LookPath(p)
}

// commandArgv runs a plain alias's command text with the user's shell.
func commandArgv(a Alias, args []string) ([]string, error) {
	if runtime.GOOS == "windows" {
		return nil, fmt.Errorf("%q is a plain alias; run it from your shell (alm run only runs scripts on Windows)", a.Name)
	}
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	p, err := lookInterpreter(sh)
	if err != nil {
		return nil, err
	}
	return append([]string{p, "-c", a.Command + ` "$@"`, a.Name}, args...), nil
}

// cmdEdit opens an alias (its script, or its command) in $VISUAL / $EDITOR.
func cmdEdit(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: alm edit <name>")
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	a := s.Get(args[0])
	if a == nil {
		return fmt.Errorf("no alias named %q", args[0])
	}
	if a.Script != nil {
		file := a.scriptFile()
		before, _ := os.ReadFile(file)
		if err := runEditor(file); err != nil {
			return err
		}
		after, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if string(after) == string(before) {
			fmt.Printf("%s %s %s\n", green("✓"), cyan(a.Name), dim("(unchanged)"))
			return nil
		}
		a.UpdatedAt = time.Now().UTC().Truncate(time.Second)
		if err := s.Save(); err != nil {
			return err
		}
		fmt.Printf("%s %s → %s\n", yellow("~"), cyan(a.Name), describeAlias(*a))
		fmt.Println(dim("  completions: " + specSummary(specFor(string(after)))))
		return nil
	}
	out, err := editTemp(a.Name, a.Command+"\n")
	if err != nil {
		return err
	}
	cmdText := strings.TrimSpace(string(out))
	if cmdText == a.Command {
		fmt.Printf("%s %s %s\n", green("✓"), cyan(a.Name), dim("(unchanged)"))
		return nil
	}
	return cmdSet([]string{a.Name, cmdText})
}

func editorCommand() []string {
	for _, v := range []string{"VISUAL", "EDITOR"} {
		if e := strings.Fields(os.Getenv(v)); len(e) > 0 {
			return e
		}
	}
	if runtime.GOOS == "windows" {
		return []string{"notepad"}
	}
	for _, e := range []string{"nano", "vim", "vi"} {
		if _, err := exec.LookPath(e); err == nil {
			return []string{e}
		}
	}
	return []string{"vi"}
}

func runEditor(file string) error {
	ed := editorCommand()
	cmd := exec.Command(ed[0], append(ed[1:], file)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("editor %s: %w", ed[0], err)
	}
	return nil
}

// editTemp edits initial text in a temporary file and returns the result.
func editTemp(name, initial string) ([]byte, error) {
	f, err := os.CreateTemp("", "alm-"+name+"-*.sh")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(initial); err != nil {
		f.Close()
		return nil, err
	}
	f.Close()
	if err := runEditor(f.Name()); err != nil {
		return nil, err
	}
	return os.ReadFile(f.Name())
}

// removeScriptCopy deletes a script alias's private copy (never linked files).
func removeScriptCopy(a *Alias) {
	if a != nil && a.Script != nil && !a.Script.Linked {
		os.Remove(a.scriptFile())
	}
}

// completeScript prints completion candidates for `alm run <name> …` and
// script aliases. usage: alm __complete script <zsh|fish|plain> <name> <cur> [prior...]
func printCandidate(format string, c candidate) {
	desc := strings.Join(strings.Fields(c.Desc), " ")
	switch format {
	case "zsh":
		if desc != "" {
			fmt.Printf("%s:%s\n", strings.ReplaceAll(c.Word, ":", `\:`), desc)
		} else {
			fmt.Println(strings.ReplaceAll(c.Word, ":", `\:`))
		}
	case "fish":
		fmt.Printf("%s\t%s\n", c.Word, desc)
	default:
		fmt.Println(c.Word)
	}
}

func completeScript(args []string) error {
	if len(args) < 3 {
		return nil
	}
	format, name, cur, prior := args[0], args[1], args[2], args[3:]
	// Windows PowerShell 5.1 drops empty arguments to native programs, so
	// its completer sends the current word as "cur:<word>".
	cur = strings.TrimPrefix(cur, "cur:")
	files := func() { fmt.Println("@files") }
	s, err := loadStore()
	if err != nil {
		files()
		return nil
	}
	a := s.Get(name)
	for hops := 0; a != nil && a.Script == nil && hops < 8; hops++ {
		target, preset, ok := a.runTarget()
		if !ok {
			break
		}
		prior = append(append([]string{}, preset...), prior...)
		a = s.Get(target)
	}
	if a == nil || a.Script == nil {
		files()
		return nil
	}
	file := a.scriptFile()
	src, err := os.ReadFile(file)
	if err != nil {
		files()
		return nil
	}
	env := []string{"ALM_SCRIPT=" + file, "ALM_CURRENT=" + cur, "ALM_WORDS=" + strings.Join(prior, " "),
		"ALM_SCRIPT_ID=" + a.scriptID(), "ALM_SCRIPT_HOME=" + a.scriptHome()}
	res := specFor(string(src)).complete(prior, cur, env)
	for _, c := range res.Cands {
		printCandidate(format, c)
	}
	if res.Files {
		files()
	}
	if res.Dirs {
		fmt.Println("@dirs")
	}
	return nil
}
