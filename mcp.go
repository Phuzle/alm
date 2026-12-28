package main

// `alm mcp` serves alm over the Model Context Protocol (JSON-RPC 2.0, one
// message per line on stdin/stdout), so AI clients such as Claude Code can
// list, run and manage your aliases and scripts.
//
// Tools that change things run alm itself as a subprocess (`alm set …`), so
// they validate and behave exactly like the CLI. Running an alias happens in
// its own session/process group with no terminal, a timeout and captured
// output.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const mcpProtocol = "2025-06-18"

var mcpProtocols = []string{"2024-11-05", "2025-03-26", "2025-06-18"}

const mcpInstructions = `alm manages the user's own shell aliases and scripts: small commands and tools they wrote for their machine (for example a dev-server manager, a file finder, Docker helpers).
Use alm_list to see what exists before writing a one-off command; when an alias already does the job, run it with alm_run rather than re-implementing it.
alm_show prints an alias's command or a script's full source, including its usage text and the subcommands it completes, so read it before running something unfamiliar.
Scripts run without a terminal, so interactive prompts fail; pass explicit arguments (often -y, --first or a name) instead.
Changes made with alm_set / alm_script / alm_remove apply to the user's open shells the next time they run any alm command, or in new shells.
Tools named after anything else (alm_NAME_…) come from alm plugins the user installed.`

type mcpOptions struct {
	readOnly bool // only list and show
	noRun    bool // everything but alm_run
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	run         func(args map[string]any) (string, error)
	writes      bool
	runs        bool
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpCallResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

func cmdMCP(args []string) error {
	var o mcpOptions
	for _, a := range args {
		switch a {
		case "--read-only", "--readonly":
			o.readOnly = true
		case "--no-run":
			o.noRun = true
		default:
			return fmt.Errorf("unknown option %q (usage: alm mcp [--read-only] [--no-run])", a)
		}
	}
	if isTTY(os.Stdin) {
		fmt.Fprintln(os.Stderr, "alm mcp speaks the Model Context Protocol on stdin/stdout; add it to an AI client instead of running it here:")
		fmt.Fprintln(os.Stderr, "  claude mcp add --scope user alm -- alm mcp")
		fmt.Fprintln(os.Stderr, "waiting for JSON-RPC on stdin (Ctrl-D to quit)…")
	}
	return serveMCP(os.Stdin, os.Stdout, o)
}

func serveMCP(in io.Reader, out io.Writer, o mcpOptions) error {
	tools := mcpTools(o)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			enc.Encode(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error: " + err.Error()}})
			continue
		}
		if len(req.ID) == 0 { // a notification: never answered
			continue
		}
		result, rerr := handleMCP(req, tools)
		resp := rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr}
		if rerr == nil && result == nil {
			resp.Result = struct{}{}
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

func handleMCP(req rpcRequest, tools []*mcpTool) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		v := mcpProtocol
		if slices.Contains(mcpProtocols, p.ProtocolVersion) {
			v = p.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "alm", "title": "alm — your aliases and scripts", "version": getVersion()},
			"instructions":    mcpInstructions,
		}, nil
	case "ping":
		return nil, nil
	case "tools/list":
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &rpcError{-32602, "invalid params: " + err.Error()}
		}
		i := slices.IndexFunc(tools, func(t *mcpTool) bool { return t.Name == p.Name })
		if i < 0 {
			return nil, &rpcError{-32602, fmt.Sprintf("unknown tool %q", p.Name)}
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		text, err := tools[i].run(p.Arguments)
		if err != nil {
			if text != "" {
				text += "\n"
			}
			return mcpCallResult{Content: []mcpContent{{"text", text + "error: " + err.Error()}}, IsError: true}, nil
		}
		return mcpCallResult{Content: []mcpContent{{"text", text}}}, nil
	}
	return nil, &rpcError{-32601, "method not found: " + req.Method}
}

// --- tools -----------------------------------------------------------------

func schema(required []string, props map[string]any) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func strs(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func mcpTools(o mcpOptions) []*mcpTool {
	ro := map[string]any{"readOnlyHint": true, "openWorldHint": false}
	all := []*mcpTool{
		{
			Name: "alm_list", Title: "List aliases",
			Description: "List the user's alm aliases and scripts: name, type (alias, script, linked), status, the command or script path, and the user's note describing it. Disabled aliases are left out unless all is true.",
			InputSchema: schema(nil, map[string]any{
				"all":    map[string]any{"type": "boolean", "description": "Include disabled aliases"},
				"filter": strs("Filters like the CLI's `alm ls -f`: name=git*, type=script, status=disabled, command=docker, note=deploy. A bare word filters by name."),
			}),
			Annotations: ro, run: mcpList,
		},
		{
			Name: "alm_show", Title: "Show an alias or script",
			Description: "Show one alias: its command, or for a script its path, its own data folder ($ALM_SCRIPT_HOME), the subcommands and flags it completes, and its full source (which usually starts with usage text).",
			InputSchema: schema([]string{"name"}, map[string]any{"name": str("Alias name")}),
			Annotations: ro, run: mcpShow,
		},
		{
			Name: "alm_run", Title: "Run an alias or script",
			Description: "Run an alias or script with arguments, like `alm run NAME ARGS…` in the given folder, and return its exit code and output. There is no terminal: interactive prompts fail, so pass explicit arguments. Long-running servers should be started with the user's own background tools (for example a `serve` script) rather than run here.",
			InputSchema: schema([]string{"name"}, map[string]any{
				"name":            str("Alias name"),
				"args":            strs("Arguments, one per item (not shell-split)"),
				"cwd":             str("Folder to run in (default: the folder the MCP server was started in)"),
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 1800, "description": "Stop it after this many seconds (default 120)"},
			}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "openWorldHint": true},
			run:         mcpRun, runs: true,
		},
		{
			Name: "alm_set", Title: "Create or update an alias",
			Description: "Create or update a shell alias: typing NAME in the user's shell runs COMMAND, with any extra words appended. Overwrites an existing alias of that name.",
			InputSchema: schema([]string{"name", "command"}, map[string]any{
				"name":    str("Alias name (letters, digits, - _ . : +)"),
				"command": str("The shell command it runs"),
				"note":    str("A short description shown in `alm ls`"),
			}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
			run:         mcpSet, writes: true,
		},
		{
			Name: "alm_script", Title: "Save a script as an alias",
			Description: "Save a script under a name: typing NAME in the user's shell runs it with its arguments, and it gets tab completion from `# alm:complete: word[desc] …` comment lines. Without a #! line it runs with bash. alm passes $ALM_SCRIPT_HOME (a folder of its own for config and state). Replaces an existing script of that name.",
			InputSchema: schema([]string{"name", "content"}, map[string]any{
				"name":    str("Alias name"),
				"content": str("The script's full source"),
				"note":    str("A short description shown in `alm ls`"),
			}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
			run:         mcpScript, writes: true,
		},
		{
			Name: "alm_enable", Title: "Enable aliases",
			Description: "Re-activate disabled aliases.",
			InputSchema: schema([]string{"names"}, map[string]any{"names": strs("Alias names")}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
			run:         func(a map[string]any) (string, error) { return mcpNames(a, "enable") }, writes: true,
		},
		{
			Name: "alm_disable", Title: "Disable aliases",
			Description: "Deactivate aliases but keep them saved (alm_enable brings them back).",
			InputSchema: schema([]string{"names"}, map[string]any{"names": strs("Alias names")}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
			run:         func(a map[string]any) (string, error) { return mcpNames(a, "disable") }, writes: true,
		},
		{
			Name: "alm_rename", Title: "Rename an alias",
			Description: "Rename an alias or script (a script keeps its data folder).",
			InputSchema: schema([]string{"from", "to"}, map[string]any{"from": str("Current name"), "to": str("New name")}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false},
			run:         mcpRename, writes: true,
		},
		{
			Name: "alm_remove", Title: "Delete aliases",
			Description: "Delete aliases permanently (a script's saved copy is deleted too; its data folder is kept). Prefer alm_disable when unsure.",
			InputSchema: schema([]string{"names"}, map[string]any{"names": strs("Alias names")}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
			run:         func(a map[string]any) (string, error) { return mcpNames(a, "rm") }, writes: true,
		},
		{
			Name: "alm_serve_list", Title: "List servers",
			Description: "List the servers `alm serve` runs in the background: name, URL, status, mode, port, and where each comes from (a folder, or a git repo and ref).",
			InputSchema: schema(nil, map[string]any{}),
			Annotations: ro, run: func(map[string]any) (string, error) { return almChange("serve", "ls", "-a", "--json") },
		},
		{
			Name: "alm_serve_start", Title: "Start a server",
			Description: "Run a project in the background on its own port: `alm serve [MODE] TARGET -y`. target is a folder, or a git repo such as github.com/ORG/REPO (cloned into a folder of its own, packages installed). It works out the runtime (bun, npm, pnpm, Python, Go, Rust, Ruby, PHP, Docker, compose, a Makefile) and returns the URL. Running a repo runs its code on the user's machine; pass sandbox to run it in a container instead.",
			InputSchema: schema([]string{"target"}, map[string]any{
				"target":  str("A folder path, or a git repo address (github.com/ORG/REPO, https://…, git@…)"),
				"mode":    map[string]any{"type": "string", "enum": []string{"dev", "start", "build", "preview", "static", "docker", "compose"}, "description": "How to run it (default: the best fit)"},
				"ref":     str("For a repo: a branch, tag, commit, release:latest, release:TAG or pr:N"),
				"name":    str("Name for the server (default: the folder's or repo's name)"),
				"port":    str("Port to use (default: a free one from 42000)"),
				"proxy":   str("Also serve it at this hostname through alm proxy, such as app.localhost"),
				"subdir":  str("For a repo: the folder inside it to run"),
				"sandbox": map[string]any{"type": "boolean", "description": "Run it in a Docker container with only its folder mounted"},
			}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
			run: func(a map[string]any) (string, error) {
				args := []string{"serve"}
				if m := argString(a, "mode"); m != "" {
					args = append(args, m)
				}
				for _, f := range []string{"ref", "name", "port", "proxy", "subdir"} {
					if v := argString(a, f); v != "" {
						args = append(args, "--"+f+"="+v)
					}
				}
				if b, _ := a["sandbox"].(bool); b {
					args = append(args, "--sandbox")
				}
				return almChange(append(args, "-y", argString(a, "target"))...)
			},
			runs: true,
		},
		{
			Name: "alm_serve_stop", Title: "Stop servers",
			Description: "Stop servers that `alm serve` runs, by name or port. forget also removes them from the list (and unlinks their proxy names).",
			InputSchema: schema([]string{"names"}, map[string]any{
				"names":  strs("Server names or ports"),
				"forget": map[string]any{"type": "boolean", "description": "Also forget them (alm serve rm)"},
			}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
			run: func(a map[string]any) (string, error) {
				names, err := argStrings(a, "names")
				if err != nil || len(names) == 0 {
					return "", errors.New("names is required")
				}
				var out []string
				for _, n := range names {
					verb := "stop"
					if b, _ := a["forget"].(bool); b {
						verb = "rm"
					}
					o, err := almChange("serve", verb, n)
					if err != nil {
						return strings.Join(out, "\n"), err
					}
					out = append(out, o)
				}
				return strings.Join(out, "\n"), nil
			},
			writes: true,
		},
		{
			Name: "alm_proxy_list", Title: "List proxy links",
			Description: "List the hostnames `alm proxy` serves (like https://pr.git), what each points at (a serve instance, a Docker container or a port), where that is now, and whether it answers. rules are requests of a link that go to another target. lastRequest is when it was last used (unknown if trackedSince is missing too).",
			InputSchema: schema(nil, map[string]any{"group": str("Only this group's links and rules (faster)")}),
			Annotations: ro, run: func(a map[string]any) (string, error) {
				args := []string{"proxy", "ls", "-a", "--json"}
				if g := argString(a, "group"); g != "" {
					args = append(args, "--group="+g)
				}
				return almChange(args...)
			},
		},
		{
			Name: "alm_proxy_link", Title: "Link a hostname",
			Description: "Give a local server an https name: `alm proxy TARGET HOSTNAME`. target is a serve instance name, a Docker container (container:PORT picks a port) or a port like :5173. The link follows the source when it restarts on another port. A new domain ending (.git, .db…) or a real one (.com) shows the user a macOS password dialog once; names ending in .localhost need none. To send only some requests of a linked name elsewhere, add a path to the hostname (app.localhost/api), if_header or if_cookie; the longest path wins, then header, then cookie.",
			InputSchema: schema([]string{"target", "hostname"}, map[string]any{
				"target":    str("serve instance name, Docker container, or :port"),
				"hostname":  str("Hostname such as pr.git or app.localhost (http://name for plain HTTP)"),
				"source":    map[string]any{"type": "string", "enum": []string{"serve", "docker", "port"}, "description": "What target is (guessed when left out)"},
				"if_header": str("Only requests with this header, as NAME: VALUE"),
				"if_cookie": str("Only requests with this cookie, as NAME=VALUE"),
			}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
			run: func(a map[string]any) (string, error) {
				args := []string{"proxy"}
				if s := argString(a, "source"); s != "" {
					args = append(args, "--source="+s)
				}
				args = append(args, proxyCondArgs(a)...)
				return almChange(append(args, "--", argString(a, "target"), argString(a, "hostname"))...)
			},
			writes: true,
		},
		{
			Name: "alm_proxy_unlink", Title: "Unlink hostnames",
			Description: "Remove proxy links by hostname or by target. hostname/path, if_header or if_cookie remove only that rule of the link.",
			InputSchema: schema([]string{"names"}, map[string]any{
				"names":     strs("Hostnames, hostname/path or targets"),
				"if_header": str("Remove the rule for this header, as NAME: VALUE"),
				"if_cookie": str("Remove the rule for this cookie, as NAME=VALUE"),
			}),
			Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
			run: func(a map[string]any) (string, error) {
				names, err := argStrings(a, "names")
				if err != nil || len(names) == 0 {
					return "", errors.New("names is required")
				}
				return almChange(append(append([]string{"proxy", "rm"}, proxyCondArgs(a)...), append([]string{"--"}, names...)...)...)
			},
			writes: true,
		},
	}
	var out []*mcpTool
	seen := map[string]bool{}
	for _, t := range append(all, pluginMCPTools()...) {
		if seen[t.Name] {
			continue
		}
		seen[t.Name] = true
		if (o.readOnly && (t.writes || t.runs)) || (o.noRun && t.runs) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func argString(a map[string]any, key string) string {
	if v, ok := a[key].(string); ok {
		return v
	}
	return ""
}

func argStrings(a map[string]any, key string) ([]string, error) {
	switch v := a[key].(type) {
	case nil:
		return nil, nil
	case string:
		return []string{v}, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			switch x := x.(type) {
			case string:
				out = append(out, x)
			case float64, bool:
				out = append(out, fmt.Sprint(x))
			default:
				return nil, fmt.Errorf("%s must be a list of strings", key)
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s must be a list of strings", key)
}

func mcpList(a map[string]any) (string, error) {
	terms, err := argStrings(a, "filter")
	if err != nil {
		return "", err
	}
	f, err := aliasList.parseFilter(terms)
	if err != nil {
		return "", err
	}
	s, err := loadStore()
	if err != nil {
		return "", err
	}
	all, _ := a["all"].(bool)
	all = all || len(f["Status"]) > 0
	type item struct {
		Name    string `json:"name"`
		Type    string `json:"type"`
		Status  string `json:"status"`
		Command string `json:"command"`
		Note    string `json:"note,omitempty"`
	}
	items := []item{}
	for _, x := range s.Filter(nil) {
		it := aliasItem(x)
		if (!all && !x.Enabled) || !aliasList.matches(it, f, nil) {
			continue
		}
		r := it.vals
		items = append(items, item{r["Name"], r["Type"], r["Status"], r["Command"], r["Note"]})
	}
	b, err := json.MarshalIndent(items, "", "  ")
	return string(b), err
}

func mcpShow(a map[string]any) (string, error) {
	name := argString(a, "name")
	s, err := loadStore()
	if err != nil {
		return "", err
	}
	x := s.Get(name)
	if x == nil {
		return "", fmt.Errorf("no alias named %q (see alm_list)", name)
	}
	r := aliasItem(*x).vals
	var b strings.Builder
	fmt.Fprintf(&b, "name: %s\ntype: %s\nstatus: %s\n", r["Name"], r["Type"], r["Status"])
	if r["Note"] != "" {
		fmt.Fprintf(&b, "note: %s\n", r["Note"])
	}
	if x.Script == nil {
		fmt.Fprintf(&b, "command: %s\n", x.Command)
		if target, preset, ok := x.runTarget(); ok {
			with := ""
			if len(preset) > 0 {
				with = " with " + strings.Join(preset, " ")
			}
			fmt.Fprintf(&b, "runs: the %q alias%s\n", target, with)
		}
		return b.String(), nil
	}
	fmt.Fprintf(&b, "path: %s\ndata folder ($ALM_SCRIPT_HOME): %s\n", x.scriptFile(), x.scriptHome())
	if words, _ := almOutput(context.Background(), "", "__complete", "script", "fish", name, ""); strings.TrimSpace(words) != "" {
		b.WriteString("completes (first argument):\n")
		for _, l := range strings.Split(strings.TrimSpace(words), "\n") {
			if strings.HasPrefix(l, "@") {
				continue
			}
			w, d, _ := strings.Cut(l, "\t")
			if d != "" {
				fmt.Fprintf(&b, "  %s — %s\n", w, d)
			} else {
				fmt.Fprintf(&b, "  %s\n", w)
			}
		}
	}
	src, err := os.ReadFile(x.scriptFile())
	if err != nil {
		return b.String(), err
	}
	b.WriteString("source:\n")
	b.Write(src)
	return b.String(), nil
}

func mcpSet(a map[string]any) (string, error) {
	name, command := argString(a, "name"), argString(a, "command")
	if name == "" || strings.TrimSpace(command) == "" {
		return "", errors.New("name and command are required")
	}
	args := []string{"set"}
	if n := argString(a, "note"); n != "" {
		args = append(args, "-m", n)
	}
	return almChange(append(args, "--", name, command)...)
}

func mcpScript(a map[string]any) (string, error) {
	name, content := argString(a, "name"), argString(a, "content")
	if name == "" || strings.TrimSpace(content) == "" {
		return "", errors.New("name and content are required")
	}
	f, err := os.CreateTemp("", "alm-mcp-*.sh")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return "", err
	}
	f.Close()
	args := []string{"script"}
	if n := argString(a, "note"); n != "" {
		args = append(args, "-m", n)
	}
	return almChange(append(args, name, f.Name())...)
}

func mcpNames(a map[string]any, verb string) (string, error) {
	names, err := argStrings(a, "names")
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "", errors.New("names is required")
	}
	return almChange(append([]string{verb}, names...)...)
}

func mcpRename(a map[string]any) (string, error) {
	return almChange("rename", argString(a, "from"), argString(a, "to"))
}

// almChange runs a mutating alm command and returns what it printed.
func proxyCondArgs(a map[string]any) (out []string) {
	if h := argString(a, "if_header"); h != "" {
		out = append(out, "--if-header="+h)
	}
	if c := argString(a, "if_cookie"); c != "" {
		out = append(out, "--if-cookie="+c)
	}
	return out
}

func almChange(args ...string) (string, error) {
	out, err := almOutput(context.Background(), "", args...)
	return strings.TrimSpace(out), err
}

// almOutput runs this alm binary with args and returns stdout+stderr.
func almOutput(ctx context.Context, dir string, args ...string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "ALM_WRAPPED=1", "NO_COLOR=1")
	cmd.Stdin = nil
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		msg := strings.TrimSpace(buf.String())
		msg = strings.TrimPrefix(msg, "alm: ")
		return "", errors.New(msg)
	}
	return buf.String(), err
}

// capped keeps the last n bytes of what is written to it.
type capped struct {
	buf  []byte
	n    int
	lost int
}

func (c *capped) Write(p []byte) (int, error) {
	c.buf = append(c.buf, p...)
	if over := len(c.buf) - c.n; over > 0 {
		c.lost += over
		c.buf = append(c.buf[:0:0], c.buf[over:]...)
	}
	return len(p), nil
}

func (c *capped) String() string {
	s := strings.TrimRight(string(c.buf), "\n")
	if c.lost > 0 {
		s = fmt.Sprintf("[… %d earlier bytes cut]\n", c.lost) + s
	}
	return s
}

func mcpRun(a map[string]any) (string, error) {
	name := argString(a, "name")
	if name == "" {
		return "", errors.New("name is required")
	}
	s, err := loadStore()
	if err != nil {
		return "", err
	}
	x := s.Get(name)
	if x == nil {
		return "", fmt.Errorf("no alias named %q (see alm_list)", name)
	}
	if !x.Enabled {
		return "", fmt.Errorf("%q is disabled (alm_enable turns it back on)", name)
	}
	args, err := argStrings(a, "args")
	if err != nil {
		return "", err
	}
	dir := argString(a, "cwd")
	if dir != "" {
		if strings.HasPrefix(dir, "~/") || dir == "~" {
			home, _ := os.UserHomeDir()
			dir = home + dir[1:]
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("no such folder: %s", dir)
		}
	}
	timeout := 120 * time.Second
	if v, ok := a["timeout_seconds"].(float64); ok && v >= 1 {
		timeout = time.Duration(min(v, 1800)) * time.Second
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(exe, append([]string{"run", name}, args...)...)
	cmd.Dir = dir
	// NO_COLOR keeps escape codes out of the output; no ALM_CD_FILE, so
	// scripts that would cd print the folder instead.
	cmd.Env = append(os.Environ(), "ALM_WRAPPED=1", "NO_COLOR=1", "TERM=dumb", "CI=1")
	stdout, stderr := &capped{n: 64 << 10}, &capped{n: 32 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	detach(cmd)
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timedOut := false
	select {
	case err = <-done:
	case <-time.After(timeout):
		timedOut = true
		killTree(cmd)
		err = <-done
	}
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		return "", err
	}
	var b strings.Builder
	switch {
	case timedOut:
		fmt.Fprintf(&b, "stopped after %s (timeout); output so far:\n", timeout)
	default:
		fmt.Fprintf(&b, "exit code %d (%s)\n", code, time.Since(start).Round(10*time.Millisecond))
	}
	if o := stdout.String(); o != "" {
		b.WriteString("--- stdout\n" + o + "\n")
	}
	if e := stderr.String(); e != "" {
		b.WriteString("--- stderr\n" + e + "\n")
	}
	out := strings.TrimRight(b.String(), "\n")
	if timedOut || code != 0 {
		return out, errors.New("the command did not succeed")
	}
	return out, nil
}
