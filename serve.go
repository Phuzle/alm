package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const serveUsage = `usage: alm serve [MODE] [DIR | REPO] [options]

Run any project, a plain folder or a git repo in the background on its own
port, and manage them.

  alm serve [DIR]               work out how to run DIR (default: here), ask if there's a choice
  alm serve REPO                clone REPO into a folder of its own, install its packages, run it
  alm serve dev [DIR|REPO]      the dev server       (bun dev, npm run dev, go run ., uvicorn --reload …)
  alm serve start …             the start script     (npm start, Procfile web, …)
  alm serve build …             build, then start    (or build, then preview)
  alm serve preview …           build, then preview
  alm serve static …            serve files as they are (DIR defaults to dist/, build/ or out/)
  alm serve docker …            build its Dockerfile and run it
  alm serve compose …           docker compose up, every published port moved to a free one
  alm serve run [DIR] -- CMD…   run your own command; $PORT holds the port
  alm serve detect [DIR]        show what each mode would run, start nothing

  alm serve ls [-a]             list the running servers; -a also the stopped ones
                                (filters and formats: alm serve ls --help)
  alm serve stop [NAME|PORT…]   stop them (default: the ones started from here; --all: every one)
  alm serve restart [NAME…]     stop and start again, same command and port (--all: every running one)
  alm serve logs [NAME]         show its output (-f follows it, -n LINES)
  alm serve open [NAME]         open it in the browser
  alm serve url [NAME]          print its address
  alm serve cd [NAME]           go to its folder (a repo's checkout)
  alm serve pull [NAME]         (or update) move a repo to its branch's newest commit (or newest release),
                                reinstall packages if they changed, restart it
  alm serve rm NAME… [--purge]  stop it and forget it (--purge also deletes a repo's checkout)
  alm serve prune               forget every stopped server, and clones nothing uses

REPO is a git address, with an optional ref after @:
  github.com/ORG/REPO                   its default branch
  github.com/ORG/REPO@feat/login        a branch          (or --branch NAME)
  github.com/ORG/REPO@v1.4.0            a tag             (or --tag NAME)
  github.com/ORG/REPO@3f2a9c1           a commit          (or --commit SHA)
  github.com/ORG/REPO@release:latest    the newest release (or --release, --release=TAG)
  github.com/ORG/REPO@pr:123            a pull request    (or --pr 123, or …/pull/123)
  github.com/ORG/REPO/tree/main/apps/web   a folder in a monorepo (or --subdir PATH)
  Also https://…, git@host:org/repo and file:// addresses, and GitLab, Codeberg and other hosts.
Each repo is cloned once (~/.local/share/alm/serve); every branch, tag or pull request
runs from a checkout of its own, with its own packages and its own port.

Options when starting:
  -p, --port N      use port N, and keep using it for this folder and mode
                    (default: its last port, else the first free one from 42000;
                    set SERVE_PORT_BASE to start elsewhere)
  -n, --name NAME   name it (default: the folder's or repo's name)
  -d, --dup         start another copy even if this folder and mode is already running
  -y, --yes         don't ask; use the last choice for this folder, else the first option
                    whose tools are installed (and run a new repo without asking)
  -q, --quiet       print only errors
  -w, --wait SECS   wait this long for it to listen (default 60; 0 = don't wait)
  --fg              run in the foreground instead
  -o, --open        open it in the browser once it's up
  --proxy NAME      also serve it at https://NAME (or http://NAME), through alm proxy;
                    remembered, and the link follows it to any new port
  -e, --env K=V     set an environment variable (repeat; remembered)
  --env-file FILE   load variables from FILE (remembered)
  --install         install packages first (always done for a repo, when they change)
  --no-install      don't install packages
  --force           start another version under a name whose checkout has edits, and
                    drop them; or replace another repo's checkout
  --sandbox         run it in a container with only its folder mounted, for code you
                    haven't read (needs Docker)

The port goes to the server as $PORT, and as --port / -p / -l for tools that ignore
$PORT (vite, next, astro, nuxt, angular, wrangler, serve). If a server picks its own
port anyway, alm finds the port it really listens on. Servers keep running after you
close the terminal. State and logs live in ~/.config/alm/serve.`

type serveOpts struct {
	target, port, name, proxy, envFile, subdir, ref string
	ask, fg, open, dup, install, noInstall, sandbox bool
	force                                           bool
	wait                                            int
	env, custom, rest                               []string
}

func say(s string) {
	if !sayNothing {
		fmt.Fprintln(os.Stderr, s)
	}
}

// serveSubs are the subcommands of alm serve that manage servers, and the
// options each takes besides the common ones.
var serveSubs = map[string]string{
	"stop":    "-a,--all",
	"restart": "-a,--all -w,--wait=",
	"logs":    logOpts,
	"open":    "",
	"url":     "",
	"cd":      "",
	"update":  "-b,--branch,--tag,--commit,--ref= --release? --mr,--pr= --force --no-install -w,--wait=",
	"rm":      "--purge",
	"prune":   "",
}

func cmdServe(args []string) error {
	migrateServeAlias()
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	sub = verb(sub, "ls", "stop", "restart", "logs", "update", "rm")
	switch sub {
	case "-h", "--help", "help":
		fmt.Println(serveUsage)
		return nil
	case "ls", "status":
		return serveList(args[1:])
	case "detect":
		return serveDetectCmd(args[1:])
	case "dev", "start", "build", "preview", "static", "run", "docker", "compose":
		return serveStart(sub, args[1:])
	case "path", "dir":
		sub = "cd"
	}
	spec, ok := serveSubs[sub]
	if !ok {
		return serveStart("", args)
	}
	if wantsHelp(args[1:], false) {
		fmt.Println(serveUsage)
		return nil
	}
	p, err := parseArgs("serve", commonOpts+spec, args[1:], false)
	if err != nil {
		return err
	}
	return quietly(p.has("quiet"), func() error { return serveManage(sub, p) })
}

func serveManage(sub string, p *parsedArgs) error {
	wait := 60
	if p.has("wait") {
		var err error
		if wait, err = strconv.Atoi(p.get("wait")); err != nil {
			return errors.New("--wait takes seconds")
		}
	}
	switch sub {
	case "stop":
		return serveStopCmd(p)
	case "restart":
		return serveRestartCmd(p, wait)
	case "rm":
		return serveRmCmd(p)
	case "prune":
		if len(p.pos) > 0 {
			return errors.New("prune takes no names; to forget one server: alm serve rm " + p.pos[0])
		}
		return servePrune()
	}
	s, err := oneServe(strings.Join(p.pos, " "))
	if err != nil {
		return err
	}
	switch sub {
	case "logs":
		return serveLogsCmd(s, p)
	case "open":
		if !groupAlive(s.pid()) {
			return fmt.Errorf("%s is not running (alm serve restart %s)", s.Name, s.Name)
		}
		return openURL(serveURL(s))
	case "url":
		fmt.Println(serveURL(s))
		return nil
	case "cd":
		if f := os.Getenv("ALM_CD_FILE"); f != "" {
			return os.WriteFile(f, []byte(s.Dir), 0o600)
		}
		fmt.Println(s.Dir)
		return nil
	}
	return servePullCmd(s, p, wait)
}

func parseServeOpts(args []string) (*serveOpts, error) {
	o := &serveOpts{ask: true, wait: 60}
	for i := 0; i < len(args); i++ {
		a := args[i]
		key, val, hasVal := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") {
			key, hasVal = a, false
		}
		next := func() (string, error) {
			if hasVal {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", key)
			}
			i++
			return args[i], nil
		}
		var err error
		switch key {
		case "-h", "--help":
			fmt.Println(serveUsage)
			os.Exit(0)
		case "-p", "--port":
			o.port, err = next()
		case "-n", "--name":
			o.name, err = next()
		case "-w", "--wait":
			var w string
			if w, err = next(); err == nil {
				if o.wait, err = strconv.Atoi(w); err != nil {
					err = errors.New("--wait takes seconds")
				}
			}
		case "-y", "--yes":
			o.ask = false
		case "-d", "--dup", "--duplicate":
			o.dup = true
		case "--fg":
			o.fg = true
		case "-o", "--open":
			o.open = true
		case "--proxy":
			o.proxy, err = next()
		case "-e", "--env":
			var v string
			if v, err = next(); err == nil {
				if !strings.Contains(v, "=") {
					err = fmt.Errorf("--env takes KEY=VALUE (got %q)", v)
				}
				o.env = append(o.env, v)
			}
		case "--env-file":
			o.envFile, err = next()
		case "-b", "--branch", "--tag", "--commit", "--ref":
			o.ref, err = next()
		case "--release":
			o.ref = "release:latest"
			if hasVal {
				o.ref = "release:" + val
			}
		case "--pr", "--mr":
			var n string
			if n, err = next(); err == nil {
				o.ref = "pr:" + strings.TrimPrefix(n, "#")
			}
		case "--subdir":
			o.subdir, err = next()
		case "--install":
			o.install = true
		case "--no-install":
			o.noInstall = true
		case "--sandbox":
			o.sandbox = true
		case "--force":
			o.force = true
		case "-q", "--quiet":
			sayNothing = true
		case "--":
			o.custom = append(o.custom, args[i+1:]...)
			i = len(args)
		default:
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				return nil, fmt.Errorf("unknown option '%s' (see alm serve --help)", a)
			}
			o.rest = append(o.rest, a)
		}
		if err != nil {
			return nil, err
		}
	}
	if o.port != "" {
		if p, err := strconv.Atoi(o.port); err != nil || p < 1 || p > 65535 {
			return nil, errors.New("--port takes a number")
		}
	}
	return o, nil
}

// ------------------------------------------------------------------ ports --

// dialLocal connects to a server on this computer. One that listens on
// "localhost" may have only 127.0.0.1 or only ::1 (Vite does that), so for a
// 127.0.0.1 address it tries ::1 next.
func dialLocal(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		if port, ok := strings.CutPrefix(addr, "127.0.0.1:"); ok {
			if c6, err6 := d.DialContext(ctx, network, "[::1]:"+port); err6 == nil {
				return c6, nil
			}
		}
	}
	return c, err
}

func dialPort(p int, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return dialLocal(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(p))
}

func portBusy(p int) bool {
	c, err := dialPort(p, 300*time.Millisecond)
	if err == nil {
		c.Close()
	}
	return err == nil
}

// portAnswers: does something behind the port answer? Docker's port
// forwarder accepts at once and hangs up while the container's server is
// still starting, so a plain connect isn't enough for containers.
func portAnswers(p int) bool {
	c, err := dialPort(p, 300*time.Millisecond)
	if err != nil {
		return false
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(1500 * time.Millisecond))
	c.Write([]byte("HEAD / HTTP/1.0\r\n\r\n"))
	buf := make([]byte, 1)
	_, err = c.Read(buf)
	if err == nil {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout() // silent but open: not HTTP, still up
}

// portTaken: something listens there, or one of our servers is starting on it.
func portTaken(p int) bool {
	if portBusy(p) {
		return true
	}
	for _, s := range serveAll() {
		if s.port() == p && groupAlive(s.pid()) {
			return true
		}
	}
	return false
}

func portBase() int {
	if b, err := strconv.Atoi(os.Getenv("SERVE_PORT_BASE")); err == nil && b > 0 {
		return b
	}
	return 42000
}

func freePortFrom(p int, skip map[int]bool) int {
	if p <= 0 {
		p = portBase()
	}
	for skip[p] || portTaken(p) {
		p++
	}
	return p
}

// ------------------------------------------------------------------ start --

func serveStart(want string, args []string) error {
	o, err := parseServeOpts(args)
	if err != nil {
		return err
	}
	if len(o.rest) > 1 {
		return fmt.Errorf("one folder or repo at a time (got %s)", strings.Join(o.rest, ", "))
	}
	if len(o.rest) == 1 {
		o.target = o.rest[0]
	}
	if !serveSupported {
		return errServeUnsupported()
	}
	if err := serveEnsureDirs(); err != nil {
		return err
	}
	if want == "run" && len(o.custom) == 0 {
		return errors.New("usage: alm serve run [DIR] -- COMMAND…  ($PORT holds the port)")
	}
	if want != "run" && len(o.custom) > 0 {
		return errors.New("a command after -- only goes with: alm serve run")
	}

	inst := &serveInst{}
	firstRun := false
	target := o.target
	if target == "" {
		target = "."
	}
	if st, err := os.Stat(target); err == nil && st.IsDir() {
		inst.Dir, _ = filepath.Abs(target)
		inst.Dir, _ = filepath.EvalSymlinks(inst.Dir)
	} else if looksLikeRepo(target) {
		if firstRun, err = prepareRepo(inst, target, o); err != nil {
			return err
		}
	} else {
		return fmt.Errorf("no such folder: %s", target)
	}
	dir := inst.Dir
	ctx := detectCtx{sandbox: o.sandbox}

	// What to run.
	var mode, cmd string
	if want == "run" {
		mode = "run"
		cmd = shellJoin(o.custom)
	} else if mode, cmd, err = chooseMode(dir, want, o.ask, ctx); err != nil {
		return err
	}

	// Packages: for a repo whenever its lockfiles change, else when asked.
	var install, hash string
	if (inst.isRepo() || o.install) && !o.noInstall && mode != "docker" && mode != "compose" {
		var watch []string
		install, watch = installCmd(dir, ctx)
		hash = installHash(dir, watch)
		if install != "" && hash == inst.Installed && !o.install {
			install = "" // nothing changed since the last install
		}
	}

	// A repo's first run: show what will run, and ask.
	if firstRun {
		say(fmt.Sprintf("%s  %s  %s", bold(inst.Source), refLabel(inst), dim(short(inst.Commit))))
		if install != "" {
			say("  install: " + install)
		}
		say("  run:     " + cmd)
		if o.sandbox {
			say(dim("  in a container (" + orDash(sandboxImage(orDefault(install, cmd))) + ") with only its folder mounted"))
		}
		if o.ask {
			if !isTTY(os.Stderr) || !canPrompt() {
				return fmt.Errorf("this runs code from %s on your machine; pass -y to go ahead", inst.Source)
			}
			if !confirm("This runs code from that repo on your machine. Go ahead?") {
				return errors.New("cancelled")
			}
		}
	}

	if !o.sandbox && mode != "docker" && mode != "compose" {
		if tool, hint := missingRuntime(install, cmd); tool != "" {
			msg := fmt.Sprintf("this needs %s, which isn't installed: %s", tool, hint)
			if sandboxImage(cmd) != "" && have("docker") {
				msg += "\n  or run it in a container: add --sandbox"
			}
			return errors.New(msg)
		}
	} else if !have("docker") {
		return errors.New("this needs Docker, which isn't installed: " + installHint("docker"))
	}

	// Already running from this folder in this mode? Say so instead of starting a twin.
	if o.name == "" && o.port == "" && !o.fg && !o.dup {
		for _, s := range serveAll() {
			if s.Dir == dir && s.Mode == mode && groupAlive(s.pid()) {
				if o.proxy != "" {
					linkServeProxy(s, o.proxy)
				}
				say(fmt.Sprintf("%s is already running here → %s  %s", bold(s.Name), cyan(serveURL(s)), dim("(alm serve restart "+s.Name+", or --dup for another copy)")))
				if o.open {
					openURL(serveURL(s))
				}
				return nil
			}
		}
	}

	// Its name.
	name := inst.Name
	if name == "" {
		name = o.name
	}
	if name == "" {
		base := regexp.MustCompile(`[^A-Za-z0-9._-]`).ReplaceAllString(filepath.Base(dir), "-")
		name = base
		for k := 2; serveExistsInst(name) && instRunning(name); k++ {
			name = fmt.Sprintf("%s-%d", base, k)
		}
	} else if serveExistsInst(name) && instRunning(name) && !inst.isRepo() {
		return fmt.Errorf("'%s' is already running (alm serve stop %s first)", name, name)
	}
	if err := validateServeName(name); err != nil {
		return err
	}

	// Its port.
	port := 0
	pinned, _ := strconv.Atoi(tsvGet("ports", dir, mode))
	var old *serveInst
	if serveExistsInst(name) {
		old, _ = loadInst(name)
		if old != nil && groupAlive(old.pid()) {
			// Same repo and ref, another mode: stop the old one first.
			stopInst(old, true)
		}
	}
	switch {
	case o.port != "":
		port, _ = strconv.Atoi(o.port)
		if portTaken(port) {
			return fmt.Errorf("port %d is already in use%s", port, whoHolds(port))
		}
		tsvSet("ports", o.port, dir, mode)
	case pinned > 0 && !portTaken(pinned):
		port = pinned
	default:
		if pinned > 0 && !o.dup {
			say(dim(fmt.Sprintf("port %d (set with -p) is in use; picking another", pinned)))
		}
		if old != nil && old.port() >= 10000 && !portTaken(old.port()) {
			port = old.port()
		} else {
			port = freePortFrom(0, nil)
		}
	}

	// Install, then look again: a fresh .venv changes how Python runs.
	if install != "" && !o.sandbox {
		say(dim("installing: " + install))
		c := exec.Command(shellFor(), "-c", install)
		c.Dir = dir
		c.Env = serveEnv(inst, nil)
		c.Stdout, c.Stderr = os.Stderr, os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("installing packages failed (%s); fix it and run again, or pass --no-install", install)
		}
		inst.Installed = hash
		if mode != "run" {
			for _, op := range serveOptions(dir, ctx) {
				if op.Mode == mode {
					cmd = op.Cmd
					break
				}
			}
		}
	}

	inst.Name, inst.Dir, inst.Cmd, inst.Mode, inst.Port = name, dir, cmd, mode, strconv.Itoa(port)
	if old != nil {
		inst.Proxy = old.Proxy
		if inst.Env == "" && len(o.env) == 0 {
			inst.Env = old.Env
		}
		if inst.EnvFile == "" && o.envFile == "" {
			inst.EnvFile = old.EnvFile
		}
		if inst.Installed == "" && !o.install && old.Dir == dir {
			inst.Installed = old.Installed
		}
	}
	if len(o.env) > 0 {
		inst.Env = strings.Join(o.env, "\n")
	}
	if o.envFile != "" {
		p, _ := filepath.Abs(o.envFile)
		if !isFile(p) {
			return fmt.Errorf("no such env file: %s", o.envFile)
		}
		inst.EnvFile = p
	}
	if o.sandbox {
		inst.Sandbox = "1"
		if install != "" {
			inst.Installed = "" // installed inside the container on launch
		}
	}

	say(fmt.Sprintf("%s  %s: %s  %s", dim(inst.where()), bold(mode), cmd, dim(fmt.Sprintf("(port %d)", port))))
	if o.fg {
		env, err := prepareLaunch(inst, install)
		if err != nil {
			return err
		}
		inst.PID = ""
		inst.save()
		return serveExecFG(dir, inst.launchCmd, env)
	}
	if err := launchInst(inst, install); err != nil {
		return err
	}
	if o.proxy != "" {
		linkServeProxy(inst, o.proxy)
	}
	if err := waitUp(inst, o.wait); err != nil {
		return err
	}
	if o.sandbox && install != "" && groupAlive(inst.pid()) {
		inst.Installed = hash // installed in the container, and it came up
		inst.save()
	}
	if o.open {
		openURL(serveURL(inst))
	}
	return nil
}

// prepareRepo clones or reuses the checkout for a repo address and fills in
// inst's repo fields. It reports whether this is the repo's first run here.
func prepareRepo(inst *serveInst, target string, o *serveOpts) (bool, error) {
	spec, err := parseRepoSpec(target)
	if err != nil {
		return false, err
	}
	if o.ref != "" {
		spec.Ref, spec.tree = o.ref, ""
	}
	if o.subdir != "" {
		spec.Subdir = strings.Trim(o.subdir, "/")
	}
	fresh := !isFile(filepath.Join(spec.mirrorDir(), "HEAD"))
	m, err := ensureMirror(spec, false)
	if err != nil {
		return false, err
	}
	res, rerr := resolveRef(m, spec)
	var ex *serveInst
	if rerr == nil {
		ex = findRepoInst(spec.Source, res.Ref, res.Subdir, o.name)
	}
	if ex == nil && !fresh {
		// A new checkout: start from what the remote has now.
		if _, err := ensureMirror(spec, true); err != nil {
			return false, err
		}
		res, rerr = resolveRef(m, spec)
	}
	if rerr != nil {
		return false, rerr
	}

	first := ex == nil
	if ex != nil {
		*inst = *ex
		inst.Started, inst.PID = "", ""
	} else {
		name := o.name
		if name == "" {
			base := filepath.Base(spec.Path)
			if res.Subdir != "" {
				base = path.Base(res.Subdir) // apps/web → web
			}
			base = regexp.MustCompile(`[^A-Za-z0-9._-]`).ReplaceAllString(base, "-")
			name = base
			taken := func(n string) bool { return serveExistsInst(n) || foreignCheckout(m, checkoutDir(n)) }
			if taken(name) {
				name = base + "-" + refName(orDefault(res.Ref, res.Label))
				for k := 2; taken(name); k++ {
					name = fmt.Sprintf("%s-%s-%d", base, refName(orDefault(res.Ref, res.Label)), k)
				}
			}
		} else if serveExistsInst(name) {
			prev, _ := loadInst(name)
			if prev != nil && groupAlive(prev.pid()) {
				return false, fmt.Errorf("'%s' is already running (alm serve stop %s first)", name, name)
			}
		}
		if err := validateServeName(name); err != nil {
			return false, err
		}
		inst.Name = name
		inst.Checkout = checkoutDir(name)
	}
	if first {
		err = ensureCheckout(m, inst.Checkout, res.Commit, o.force)
	} else {
		res.Commit, err = reuseCheckout(m, inst, res)
	}
	if err != nil {
		return false, err
	}
	inst.Source, inst.URL, inst.Ref, inst.RefKind, inst.Commit, inst.Subdir = spec.Source, spec.URL, res.Ref, res.Kind, res.Commit, res.Subdir
	if inst.Ref == "" {
		inst.Ref = res.Label // the default branch, by name
	}
	inst.Dir = inst.Checkout
	if res.Subdir != "" {
		inst.Dir = filepath.Join(inst.Checkout, filepath.FromSlash(res.Subdir))
		if st, err := os.Stat(inst.Dir); err != nil || !st.IsDir() {
			return false, fmt.Errorf("%s has no folder %s at %s", spec.Source, res.Subdir, res.Label)
		}
	}
	if first {
		copyEnvExample(inst.Dir)
	}
	return first, nil
}

// refLabel says what is checked out: "branch main", "release v1.2 (latest)".
func refLabel(s *serveInst) string {
	ref := strings.TrimPrefix(s.Ref, "release:")
	if s.Ref == "release:latest" {
		if t, err := git(s.Checkout, "describe", "--tags", "--exact-match", "HEAD"); err == nil {
			return "release " + t + " (latest)"
		}
	}
	if s.RefKind == "pr" {
		return "pull request #" + strings.TrimPrefix(s.Ref, "pr:")
	}
	return s.RefKind + " " + ref
}

func findRepoInst(source, ref, subdir, name string) *serveInst {
	for _, s := range serveAll() {
		if (name != "" && s.Name != name) || s.Source != source || s.Subdir != subdir {
			continue
		}
		if s.Ref == ref || (ref == "" && s.RefKind == "branch" && defaultRefMatch(s)) {
			return s
		}
	}
	return nil
}

// defaultRefMatch: an instance made from the bare address runs the default
// branch, stored by name; a bare address finds it again.
func defaultRefMatch(s *serveInst) bool {
	r, err := parseRepoSpec(s.URL)
	if err != nil {
		return false
	}
	head, err := git(r.mirrorDir(), "symbolic-ref", "--short", "HEAD")
	return err == nil && head == s.Ref
}

func copyEnvExample(dir string) {
	if exists(dir, ".env") {
		return
	}
	for _, ex := range []string{".env.example", ".env.sample", ".env.template"} {
		if b, err := os.ReadFile(filepath.Join(dir, ex)); err == nil {
			if os.WriteFile(filepath.Join(dir, ".env"), b, 0o600) == nil {
				say(dim("copied " + ex + " to .env; edit it if the app needs keys (alm serve cd)"))
			}
			return
		}
	}
}

func validateServeName(n string) error {
	if !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(n) {
		return errors.New("names can use letters, digits, . _ and - only")
	}
	return nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// shellJoin quotes args for bash -c, letting a literal '$PORT' through.
func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		if a == "$PORT" || a == "${PORT}" {
			q[i] = a
		} else {
			q[i] = shellQuote(a)
			q[i] = strings.ReplaceAll(q[i], "$PORT", "'\"$PORT\"'")
		}
	}
	return strings.Join(q, " ")
}

func canPrompt() bool {
	f, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func readTTY(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	f, err := os.Open("/dev/tty")
	if err != nil {
		return "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("cancelled")
	}
	return strings.TrimSpace(line), nil
}

func confirm(q string) bool {
	r, err := readTTY(q + " [Y/n] ")
	if err != nil {
		return false
	}
	r = strings.ToLower(r)
	return r == "" || r == "y" || r == "yes"
}

// chooseMode picks how to run dir: the wanted mode, else the last choice for
// dir, else asks, else the first option whose tools are installed.
func chooseMode(dir, want string, ask bool, ctx detectCtx) (string, string, error) {
	opts := serveOptions(dir, ctx)
	has := func(m string) bool {
		for _, o := range opts {
			if o.Mode == m {
				return true
			}
		}
		return false
	}
	if want != "" {
		if want == "build" && !has("build") && has("preview") {
			want = "preview"
		}
		for _, o := range opts {
			if o.Mode == want {
				return o.Mode, o.Cmd, nil
			}
		}
		var modes []string
		for _, o := range opts {
			if !slicesContains(modes, o.Mode) {
				modes = append(modes, o.Mode)
			}
		}
		return "", "", fmt.Errorf("no '%s' here. %s can run: %s", want, tildePath(dir), strings.Join(modes, " "))
	}
	pick := -1
	if last := tsvGet("choices", dir); last != "" {
		for i, o := range opts {
			if o.Mode == last {
				pick = i
				break
			}
		}
	}
	if pick < 0 {
		pick = 0
		for i, o := range opts {
			if t, _ := missingRuntime(o.Cmd); t == "" {
				pick = i
				break
			}
		}
	}
	if len(opts) > 1 && ask && isTTY(os.Stderr) && canPrompt() {
		say("How should " + bold(tildePath(dir)) + " run?")
		for i, o := range opts {
			note := ""
			if t, _ := missingRuntime(o.Cmd); t != "" && o.Mode != "docker" && o.Mode != "compose" {
				note = yellow("  (needs " + t + ")")
			}
			fmt.Fprintf(os.Stderr, "  %s  %-8s %s%s%s\n", bold(strconv.Itoa(i+1)), o.Mode, o.Cmd, dim("  — "+o.What), note)
		}
		r, err := readTTY(fmt.Sprintf("pick 1-%d (Enter = %d): ", len(opts), pick+1))
		if err != nil {
			return "", "", err
		}
		if r != "" {
			n, err := strconv.Atoi(r)
			if err != nil || n < 1 || n > len(opts) {
				return "", "", fmt.Errorf("no option %s", r)
			}
			pick = n - 1
		}
	}
	tsvSet("choices", opts[pick].Mode, dir)
	return opts[pick].Mode, opts[pick].Cmd, nil
}

// ----------------------------------------------------------------- launch --

// launchCmd is filled in by prepareLaunch: the command as it really runs.
func (s *serveInst) envFilePath() string { return filepath.Join(serveDir(), "env", s.Name+".env") }

// serveEnv is the server's environment: alm's own, then its env file, then
// its --env values, then extra.
func serveEnv(s *serveInst, extra []string) []string {
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "ALM_CD_FILE=") && !strings.HasPrefix(e, "ALM_WRAPPED=") {
			env = append(env, e)
		}
	}
	env = append(env, userEnv(s)...)
	return append(env, extra...)
}

func userEnv(s *serveInst) []string {
	var env []string
	if s.EnvFile != "" {
		b, _ := os.ReadFile(s.EnvFile)
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
			if line == "" || line[0] == '#' || !strings.Contains(line, "=") {
				continue
			}
			k, v, _ := strings.Cut(line, "=")
			env = append(env, strings.TrimSpace(k)+"="+strings.Trim(strings.TrimSpace(v), `"'`))
		}
	}
	for _, e := range strings.Split(s.Env, "\n") {
		if e != "" {
			env = append(env, e)
		}
	}
	return env
}

// prepareLaunch writes what a launch needs (env file, compose file, sandbox
// command) and returns the environment.
func prepareLaunch(s *serveInst, install string) ([]string, error) {
	if err := os.MkdirAll(filepath.Dir(s.envFilePath()), 0o700); err != nil {
		return nil, err
	}
	os.WriteFile(s.envFilePath(), []byte(strings.Join(userEnv(s), "\n")+"\n"), 0o600)
	s.launchCmd = s.Cmd
	extra := []string{"PORT=" + s.Port, "SERVE_NAME=" + s.Name, "SERVE_BIN=" + filepath.Join(serveDir(), "bin", s.Name),
		"SERVE_DOCKER=" + s.docker(), "SERVE_ENV_FILE=" + s.envFilePath()}
	switch {
	case s.Mode == "compose":
		f, err := prepareCompose(s)
		if err != nil {
			return nil, err
		}
		extra = append(extra, "SERVE_COMPOSE="+f)
	case s.Sandbox == "1":
		c, err := sandboxWrap(s, s.Cmd, install)
		if err != nil {
			return nil, err
		}
		s.launchCmd = c
	}
	return serveEnv(s, extra), nil
}

func launchInst(s *serveInst, install string) error {
	env, err := prepareLaunch(s, install)
	if err != nil {
		return err
	}
	log := serveLogFile(s.Name)
	if f, err := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintf(f, "\n=== %s  %s  (port %s)\n", time.Now().Format("2006-01-02 15:04:05"), s.Cmd, s.Port)
		f.Close()
	}
	pid, err := serveSpawn(s.Dir, s.launchCmd, env, log)
	if err != nil {
		return err
	}
	s.PID = strconv.Itoa(pid)
	s.Started = strconv.FormatInt(time.Now().Unix(), 10)
	return s.save()
}

var addrInUse = regexp.MustCompile(`(?i)EADDRINUSE|address already in use|port is already allocated|Only one usage of each socket address`)

// waitUp waits for the server to listen and records the port it really uses.
func waitUp(s *serveInst, secs int) error {
	if secs <= 0 {
		say(fmt.Sprintf("started %s → %s (not waiting)", bold(s.Name), serveURL(s)))
		return nil
	}
	for i := 0; i < secs*2; i++ {
		if !groupAlive(s.pid()) {
			tail := logTail(s.Name, 20)
			say(fmt.Sprintf("%s exited. Last lines of its log:", bold(s.Name)))
			say(tail)
			if addrInUse.MatchString(tail) {
				return fmt.Errorf("%s wanted a port that's in use%s; it may ignore $PORT (pick one with -p, or stop the other)", s.Name, whoHoldsFromLog(tail))
			}
			return fmt.Errorf("%s didn't start", s.Name)
		}
		ports := listenPorts(s.pid())
		up := len(ports) > 0
		if up && !intsContain(ports, s.port()) {
			say(dim(fmt.Sprintf("it ignored port %s and listens on %s", s.Port, joinInts(ports))))
			s.Port = strconv.Itoa(ports[0])
			s.save()
		}
		if !up && s.inContainer() && portAnswers(s.port()) {
			up = true // a container: Docker listens, not the server's own processes
		}
		if up {
			msg := fmt.Sprintf("%s %s → %s  %s", green("●"), bold(s.Name), cyan(serveURL(s)), dim("(alm serve logs "+s.Name+")"))
			if s.Extra != "" {
				msg += "\n  " + dim("also: "+strings.ReplaceAll(s.Extra, ",", "  "))
			}
			say(msg)
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	say(fmt.Sprintf("%s is still starting (nothing listening after %ds). Follow it with: alm serve logs %s -f", bold(s.Name), secs, s.Name))
	return nil
}

func whoHolds(p int) string {
	for _, s := range serveAll() {
		if s.port() == p && groupAlive(s.pid()) {
			return " (by " + s.Name + ")"
		}
	}
	return ""
}

var portInLog = regexp.MustCompile(`(?:port|:)\s*(\d{2,5})`)

func whoHoldsFromLog(tail string) string {
	for _, line := range strings.Split(tail, "\n") {
		if !addrInUse.MatchString(line) {
			continue
		}
		if m := portInLog.FindStringSubmatch(line); m != nil {
			p, _ := strconv.Atoi(m[1])
			if w := whoHolds(p); w != "" {
				return fmt.Sprintf(" (%d, held by %s)", p, strings.TrimSuffix(strings.TrimPrefix(w, " (by "), ")"))
			}
			return fmt.Sprintf(" (%d)", p)
		}
	}
	return ""
}

func intsContain(xs []int, x int) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ",")
}

func logTail(name string, n int) string {
	b, err := os.ReadFile(serveLogFile(name))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ------------------------------------------------------------------ proxy --

func serveURL(s *serveInst) string {
	if s.Proxy != "" {
		return s.Proxy
	}
	if r, err := proxyLookup(s.Name, "serve"); err == nil {
		return r.URL()
	}
	return "http://localhost:" + s.Port
}

func linkServeProxy(s *serveInst, host string) {
	if err := proxyAdd(s.Name, host, "serve", false, "", true, "", ""); err != nil {
		say(dim("couldn't link " + host + " (alm proxy): " + err.Error()))
		return
	}
	if r, err := proxyLookup(s.Name, "serve"); err == nil {
		s.Proxy = r.URL()
		s.save()
	}
}

func unlinkServeProxy(name string) {
	st, err := loadProxyState()
	if err != nil {
		return
	}
	is := func(source, target string) bool { return source == "serve" && target == name }
	if slices.ContainsFunc(st.Routes, func(r proxyRoute) bool {
		return is(r.Source, r.Target) || slices.ContainsFunc(r.Rules, func(x proxyRule) bool { return is(x.Source, x.Target) })
	}) {
		proxyRemove([]string{name}, "serve", true)
	}
}

// ----------------------------------------------------------------- manage --

func instRunning(name string) bool {
	s, err := loadInst(name)
	return err == nil && groupAlive(s.pid())
}

// resolveServe finds the named server (by name, port or as Siri hears it),
// or the ones started from here.
func resolveServe(want string) ([]string, error) {
	names := serveNames()
	if want != "" {
		if serveExistsInst(want) {
			return []string{want}, nil
		}
		for _, n := range names {
			if s, err := loadInst(n); err == nil && s.Port == want {
				return []string{n}, nil
			}
		}
		// "PRM", "P R M", "My app." → prm, my-app
		loose := strings.NewReplacer(" ", "", ".", "", "-", "").Replace(strings.ToLower(want))
		for _, n := range names {
			if strings.NewReplacer(".", "", "-", "", " ", "").Replace(strings.ToLower(n)) == loose {
				return []string{n}, nil
			}
		}
		return nil, fmt.Errorf("no server named '%s' (see: alm serve ls)", want)
	}
	here, _ := os.Getwd()
	here, _ = filepath.EvalSymlinks(here)
	var out []string
	for _, s := range serveAll() {
		if s.Dir == here || (s.Checkout != "" && s.Checkout == here) {
			out = append(out, s.Name)
		}
	}
	return out, nil
}

func oneServe(want string) (*serveInst, error) {
	found, err := resolveServe(want)
	if err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, errNoServer
	case 1:
		return loadInst(found[0])
	}
	return nil, fmt.Errorf("several servers started from here: %s", strings.Join(found, " "))
}

func stopInst(s *serveInst, quiet bool) {
	if !groupAlive(s.pid()) {
		if !quiet {
			say(dim(s.Name + " was not running"))
		}
		return
	}
	groupStop(s.pid())
	dockerCleanup(s)
	if !quiet {
		say(fmt.Sprintf("stopped %s (port %s)", bold(s.Name), s.Port))
	}
}

// pickServes finds the servers a command is about: the named ones, with
// --all every running one, else the ones started from here. missing names
// the ones it couldn't find.
func pickServes(p *parsedArgs) (found []*serveInst, missing error) {
	if p.has("all") {
		if len(p.pos) > 0 {
			return nil, errors.New("name servers or use --all, not both at once")
		}
		for _, s := range serveAll() {
			if groupAlive(s.pid()) {
				found = append(found, s)
			}
		}
		return found, nil
	}
	wants := p.pos
	if len(wants) == 0 {
		wants = []string{""}
	} else if len(wants) > 1 { // "my app", as Siri says it
		if whole, err := resolveServe(strings.Join(wants, " ")); err == nil {
			wants = whole
		}
	}
	var errs []string
	for _, w := range wants {
		names, err := resolveServe(w)
		if err != nil {
			errs = append(errs, err.Error())
		}
		for _, n := range names {
			if s, err := loadInst(n); err == nil && !slices.ContainsFunc(found, func(f *serveInst) bool { return f.Name == n }) {
				found = append(found, s)
			}
		}
	}
	if len(errs) > 0 {
		return found, errors.New(strings.Join(errs, "\n"))
	}
	if len(found) == 0 {
		return nil, errors.New("no server started from here; name one, or --all (see: alm serve ls)")
	}
	return found, nil
}

func serveStopCmd(p *parsedArgs) error {
	found, err := pickServes(p)
	for _, s := range found {
		if len(p.pos) > 0 || groupAlive(s.pid()) {
			stopInst(s, false)
		}
	}
	return err
}

func serveRestartCmd(p *parsedArgs, wait int) error {
	found, err := pickServes(p)
	if len(p.pos) == 0 && len(found) > 1 { // from here: the running ones
		running := slices.DeleteFunc(slices.Clone(found), func(s *serveInst) bool { return !groupAlive(s.pid()) })
		if len(running) == 0 {
			var names []string
			for _, s := range found {
				names = append(names, s.Name)
			}
			return fmt.Errorf("several servers started from here, all stopped: %s", strings.Join(names, " "))
		}
		found = running
	}
	errs := []error{err}
	for _, s := range found {
		if err := restartInst(s, "", wait); err != nil {
			if len(found) > 1 {
				err = fmt.Errorf("%s: %w", s.Name, err)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func restartInst(s *serveInst, install string, wait int) error {
	if !serveSupported {
		return errServeUnsupported()
	}
	stopInst(s, false)
	if portBusy(s.port()) {
		s.Port = strconv.Itoa(freePortFrom(s.port(), nil))
	}
	hash := ""
	if s.Sandbox == "1" && install == "" && s.isRepo() {
		in, watch := installCmd(s.Dir, detectCtx{sandbox: true})
		if h := installHash(s.Dir, watch); in != "" && h != s.Installed {
			install, hash = in, h
		}
	}
	if err := launchInst(s, install); err != nil {
		return err
	}
	if err := waitUp(s, wait); err != nil {
		return err
	}
	if hash != "" && groupAlive(s.pid()) {
		s.Installed = hash
		s.save()
	}
	return nil
}

func serveLogsCmd(s *serveInst, p *parsedArgs) error {
	n, err := p.tail()
	if err != nil {
		return err
	}
	log := serveLogFile(s.Name)
	if !isFile(log) {
		return fmt.Errorf("no log for %s yet", s.Name)
	}
	if p.has("follow") {
		c := exec.Command("tail", "-n", strconv.Itoa(n), "-f", log)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		return c.Run()
	}
	fmt.Println(logTail(s.Name, n))
	return nil
}

func serveRmCmd(p *parsedArgs) error {
	if len(p.pos) == 0 {
		return errors.New("usage: alm serve rm NAME… [--purge]")
	}
	found, err := pickServes(p)
	for _, s := range found {
		forgetInst(s, p.has("purge"))
	}
	return err
}

func forgetInst(s *serveInst, purge bool) {
	stopInst(s, true)
	unlinkServeProxy(s.Name)
	if purge {
		removeCheckout(s)
	}
	os.Remove(serveInstFile(s.Name))
	os.Remove(serveLogFile(s.Name))
	os.Remove(s.envFilePath())
	os.Remove(filepath.Join(serveDir(), "compose", s.Name+".json"))
	msg := "forgot " + s.Name
	if s.Checkout != "" && !purge {
		msg += dim("  (its checkout stays at " + tildePath(s.Checkout) + "; --purge deletes it)")
	}
	say(msg)
}

func servePrune() error {
	for _, s := range serveAll() {
		if !groupAlive(s.pid()) {
			forgetInst(s, true)
		}
	}
	// Clones no server uses any more.
	used := map[string]bool{}
	for _, s := range serveAll() {
		if r, err := parseRepoSpec(s.URL); err == nil && s.URL != "" {
			used[r.mirrorDir()] = true
		}
	}
	root := filepath.Join(serveDataDir(), "src")
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || !strings.HasSuffix(p, ".git") {
			return nil
		}
		if !used[p] {
			os.RemoveAll(p)
			say("removed the clone " + tildePath(p))
		}
		return filepath.SkipDir
	})
	// Checkouts left without a server.
	es, _ := os.ReadDir(filepath.Join(serveDataDir(), "checkouts"))
	for _, e := range es {
		if !serveExistsInst(e.Name()) {
			os.RemoveAll(filepath.Join(serveDataDir(), "checkouts", e.Name()))
			say("removed the checkout " + e.Name())
		}
	}
	return nil
}

func servePullCmd(s *serveInst, p *parsedArgs, wait int) error {
	ref := p.get("ref")
	if p.has("release") {
		ref = "release:latest"
		if v := p.get("release"); v != "true" {
			ref = "release:" + v
		}
	}
	if n := p.get("pr"); n != "" {
		ref = "pr:" + strings.TrimPrefix(n, "#")
	}
	if !s.isRepo() {
		return fmt.Errorf("%s runs a folder, not a repo; pull it yourself", s.Name)
	}
	spec, err := parseRepoSpec(s.URL)
	if err != nil {
		return err
	}
	spec.Subdir = s.Subdir
	switch {
	case ref != "":
		spec.Ref = ref
	case pinnedRef(s):
		say(fmt.Sprintf("%s is pinned to %s %s; nothing to pull (switch with --ref, --branch, --tag or --release)", s.Name, s.RefKind, s.Ref))
		return nil
	default:
		spec.Ref = s.Ref
	}
	m, err := ensureMirror(spec, true)
	if err != nil {
		return err
	}
	res, err := resolveRef(m, spec)
	if err != nil {
		return err
	}
	if head := checkoutHead(s.Checkout); head != "" {
		s.Commit = head
	}
	if res.Commit == s.Commit && ref == "" {
		say(fmt.Sprintf("%s is up to date (%s %s)", s.Name, res.Label, dim(short(res.Commit))))
		return nil
	}
	if err := moveCheckout(s.Checkout, res.Commit, p.has("force")); err != nil {
		return err
	}
	say(fmt.Sprintf("%s: %s → %s  %s", bold(s.Name), dim(short(s.Commit)), short(res.Commit), dim(res.Label)))
	s.Commit, s.RefKind = res.Commit, res.Kind
	if ref != "" {
		s.Ref = res.Ref
	}
	// In a sandbox, restartInst installs inside the container when needed.
	if in, watch := installCmd(s.Dir, detectCtx{}); in != "" && !p.has("no-install") && s.Sandbox != "1" {
		if h := installHash(s.Dir, watch); h != s.Installed {
			{
				say(dim("packages changed; installing: " + in))
				c := exec.Command(shellFor(), "-c", in)
				c.Dir, c.Env = s.Dir, serveEnv(s, nil)
				c.Stdout, c.Stderr = os.Stderr, os.Stderr
				if err := c.Run(); err != nil {
					s.save()
					return fmt.Errorf("installing packages failed (%s)", in)
				}
			}
			s.Installed = h
		}
	}
	s.save()
	if groupAlive(s.pid()) {
		return restartInst(s, "", wait)
	}
	return nil
}

var detectList = &listSpec{
	cmd: "serve detect", active: "what each mode would run", off: "missing a tool",
	cols: []listCol{
		{name: "Name", head: "MODE"},
		{name: "Command", head: "COMMAND"},
		{name: "About", head: "ABOUT"},
		{name: "Needs", head: "NEEDS", drop: true},
	},
	keys: map[string]string{"mode": "name"},
}

func serveDetectCmd(args []string) error {
	if wantsHelp(args, false) {
		fmt.Println(serveUsage)
		return nil
	}
	o, err := parseArgs("serve detect", listOptions+"--sandbox", args, false)
	if err != nil {
		return err
	}
	d := "."
	if len(o.pos) > 1 {
		return fmt.Errorf("detect looks at one folder (got %q too)", o.pos[1])
	} else if len(o.pos) == 1 {
		d = o.pos[0]
	}
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return fmt.Errorf("no such folder: %s", d)
	}
	d, _ = filepath.Abs(d)
	d, _ = filepath.EvalSymlinks(d)
	ctx := detectCtx{sandbox: o.has("sandbox")}
	delete(o.opts, "sandbox")
	if len(o.opts) > 0 { // any option of ls: as a list
		lo, err := detectList.read(o)
		if err != nil {
			return err
		}
		type row struct {
			Mode    string `json:"mode"`
			Command string `json:"command"`
			About   string `json:"about"`
			Needs   string `json:"needs,omitempty"` // a tool that isn't installed
		}
		var items []listItem
		for _, op := range serveOptions(d, ctx) {
			needs := ""
			if !ctx.sandbox {
				needs, _ = missingRuntime(op.Cmd)
			}
			items = append(items, listItem{active: needs == "", json: row{op.Mode, op.Cmd, op.What, needs},
				vals: map[string]string{"Name": op.Mode, "Command": op.Cmd, "About": op.What, "Needs": needs}})
		}
		return runList(detectList, lo, items)
	}
	fmt.Fprintf(os.Stderr, "%s can run:\n", tildePath(d))
	for _, op := range serveOptions(d, ctx) {
		note := ""
		if t, _ := missingRuntime(op.Cmd); t != "" && !ctx.sandbox {
			note = "  (needs " + t + ")"
		}
		fmt.Fprintf(os.Stderr, "  %-8s %s  — %s%s\n", op.Mode, op.Cmd, op.What, note)
	}
	if in, _ := installCmd(d, ctx); in != "" {
		fmt.Fprintf(os.Stderr, "  %-8s %s\n", "install", in)
	}
	return nil
}

// -------------------------------------------------------------------- ls --

type serveRow struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Status  string `json:"status"`
	Uptime  string `json:"uptime"`
	Mode    string `json:"mode"`
	Port    int    `json:"port"`
	Source  string `json:"source"`
	Dir     string `json:"dir"`
	Ref     string `json:"ref,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Command string `json:"command"`
}

var serverList = &listSpec{
	cmd: "serve ls", active: "the running servers", off: "stopped",
	empty: "no servers yet. Start one with: alm serve [dev|start|build|static] [DIR|REPO]",
	cols: []listCol{
		{name: "Name", head: "NAME"},
		{name: "URL", head: "URL"},
		{name: "Status", head: "STATUS", values: []string{"running", "starting", "stopped"}},
		{name: "Uptime", head: "UPTIME"},
		{name: "Mode", head: "MODE"},
		{name: "Port", head: "PORT", show: colLong},
		{name: "Ref", head: "REF", show: colLong},
		{name: "Commit", head: "COMMIT", show: colLong},
		{name: "Started", head: "STARTED", show: colLong},
		{name: "Source", head: "SOURCE", max: 40, left: true, dim: true},
		{name: "Command", head: "COMMAND", max: 50, dim: true},
		{name: "Dir", head: "DIR", show: colHidden},
	},
}

func serveList(args []string) error {
	o, err := serverList.parse(args)
	if o == nil {
		return err
	}
	var items []listItem
	for _, s := range serveAll() {
		r := serveRow{Name: s.Name, Mode: s.Mode, Source: s.where(), Dir: s.Dir, Command: s.Cmd, Ref: s.Ref, Commit: short(s.Commit), Uptime: "-"}
		if groupAlive(s.pid()) {
			r.Status = "running"
			ports := listenPorts(s.pid())
			if len(ports) == 0 && !portBusy(s.port()) {
				r.Status = "starting"
			} else if len(ports) > 0 && !intsContain(ports, s.port()) {
				s.Port = strconv.Itoa(ports[0])
			}
			r.URL, r.Uptime = serveURL(s), uptimeOf(s.Started)
		} else {
			r.Status = "stopped"
			r.URL = orDash(s.Proxy)
		}
		r.Port = s.port()
		var started time.Time
		if t, err := strconv.ParseInt(s.Started, 10, 64); err == nil {
			started = time.Unix(t, 0)
		}
		items = append(items, listItem{active: r.Status != "stopped", when: started, json: r, times: map[string]time.Time{"Started": started},
			vals: map[string]string{"Name": r.Name, "URL": r.URL, "Status": r.Status, "Uptime": r.Uptime, "Mode": r.Mode, "Port": strconv.Itoa(r.Port),
				"Ref": r.Ref, "Commit": r.Commit, "Source": r.Source, "Command": r.Command, "Dir": r.Dir}})
	}
	return runList(serverList, o, items)
}

// ------------------------------------------------------------- completion --

func completeServe(prev []string, emit func(name, desc string)) {
	sub := ""
	if len(prev) > 0 {
		sub = verb(prev[0], "ls", "logs", "rm", "update")
	}
	if sub == "ls" || sub == "status" {
		serverList.complete(emit)
		return
	}
	names := func() {
		for _, s := range serveAll() {
			emit(s.Name, s.where())
		}
	}
	switch sub {
	case "stop", "restart", "logs", "open", "url", "cd", "path", "update", "rm":
		names()
		return
	case "":
	default:
		return
	}
	for _, c := range [][2]string{
		{"dev", "Run the dev server"}, {"start", "Run the start script"}, {"build", "Build, then start"},
		{"preview", "Build, then preview"}, {"static", "Serve files as they are"}, {"docker", "Build and run its Dockerfile"},
		{"compose", "docker compose up, ports moved to free ones"}, {"run", "Run your own command with $PORT"},
		{"detect", "Show what each mode would run"}, {"ls", "List servers"}, {"stop", "Stop a server"},
		{"restart", "Restart a server"}, {"logs", "Show a server's output"}, {"open", "Open in the browser"},
		{"url", "Print a server's address"}, {"cd", "Go to a server's folder"}, {"pull", "Update a repo and restart it"},
		{"rm", "Stop and forget a server"}, {"prune", "Forget stopped servers and unused clones"},
	} {
		emit(c[0], c[1])
	}
	seen := map[string]bool{}
	for _, s := range serveAll() {
		if s.Source != "" && !seen[s.Source] {
			seen[s.Source] = true
			emit(s.Source, "repo")
		}
	}
}

// ------------------------------------------------------------- migration --

// migrateServeAlias turns the old serve.sh script alias into `alm serve`,
// so typing serve (and alm run serve) runs the built-in command.
func migrateServeAlias() {
	if os.Getenv("ALM_SERVE_NO_MIGRATE") != "" {
		return
	}
	st, err := loadStore()
	if err != nil {
		return
	}
	a := st.Get("serve")
	if a == nil || a.Script == nil {
		return
	}
	b, err := os.ReadFile(a.scriptFile())
	if err != nil || !strings.Contains(string(b), "serve — run any project") {
		return
	}
	cp := *a
	if _, err := st.Set("serve", "alm serve", "Run projects and git repos in the background on their own port (alm serve)"); err != nil {
		return
	}
	if st.Save() == nil {
		removeScriptCopy(&cp)
		say(dim("serve is built into alm now: your serve alias runs `alm serve` (open a new shell to apply)"))
	}
}

func errServeUnsupported() error {
	return errors.New("alm serve can't run servers on this system yet (alm serve detect works)")
}
