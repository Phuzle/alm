package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The MCP tools run alm as a subprocess via os.Executable, which in tests is
// the test binary: with ALM_TEST_CLI=1 it behaves as alm.
func TestMain(m *testing.M) {
	if os.Getenv("ALM_TEST_CLI") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type mcpSession struct {
	t     *testing.T
	lines []string
	opts  mcpOptions
}

func (s *mcpSession) send(method string, params any) {
	id := len(s.lines) + 1
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	s.lines = append(s.lines, string(b))
}

func (s *mcpSession) call(tool string, args map[string]any) {
	s.send("tools/call", map[string]any{"name": tool, "arguments": args})
}

// replies runs the queued requests and returns the responses by id.
func (s *mcpSession) replies() map[int]map[string]any {
	s.t.Helper()
	in := strings.Join(append(s.lines, `{"jsonrpc":"2.0","method":"notifications/initialized"}`), "\n") + "\n"
	var out bytes.Buffer
	if err := serveMCP(strings.NewReader(in), &out, s.opts); err != nil {
		s.t.Fatal(err)
	}
	got := map[int]map[string]any{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			s.t.Fatalf("bad response %q: %v", l, err)
		}
		got[int(m["id"].(float64))] = m
	}
	if len(got) != len(s.lines) {
		s.t.Fatalf("%d requests, %d responses (notifications must not be answered):\n%s", len(s.lines), len(got), out.String())
	}
	return got
}

func toolText(t *testing.T, m map[string]any) (string, bool) {
	t.Helper()
	r, ok := m["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", m)
	}
	c := r["content"].([]any)[0].(map[string]any)
	isErr, _ := r["isError"].(bool)
	return c["text"].(string), isErr
}

func TestMCPProtocol(t *testing.T) {
	tempStore(t)
	s := &mcpSession{t: t}
	s.send("initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})
	s.send("ping", nil)
	s.send("tools/list", nil)
	s.send("bogus", nil)
	s.call("nope", nil)
	r := s.replies()
	init := r[1]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-03-26" || init["serverInfo"].(map[string]any)["name"] != "alm" || init["instructions"] == "" {
		t.Errorf("initialize = %v", init)
	}
	if _, ok := init["capabilities"].(map[string]any)["tools"]; !ok {
		t.Error("tools capability missing")
	}
	if r[2]["result"] == nil {
		t.Error("ping needs an empty result")
	}
	var names []string
	for _, x := range r[3]["result"].(map[string]any)["tools"].([]any) {
		tool := x.(map[string]any)
		names = append(names, tool["name"].(string))
		if tool["inputSchema"].(map[string]any)["type"] != "object" || tool["description"] == "" {
			t.Errorf("tool %v is incomplete", tool)
		}
	}
	if strings.Join(names, " ") != "alm_list alm_show alm_run alm_set alm_script alm_enable alm_disable alm_rename alm_remove alm_serve_list alm_serve_start alm_serve_stop alm_proxy_list alm_proxy_link alm_proxy_unlink" {
		t.Errorf("tools = %v", names)
	}
	if r[4]["error"].(map[string]any)["code"].(float64) != -32601 || r[5]["error"].(map[string]any)["code"].(float64) != -32602 {
		t.Errorf("errors: %v / %v", r[4], r[5])
	}
}

func TestMCPModes(t *testing.T) {
	count := func(o mcpOptions) int { return len(mcpTools(o)) }
	if count(mcpOptions{readOnly: true}) != 4 || count(mcpOptions{noRun: true}) != 13 || count(mcpOptions{}) != 15 {
		t.Errorf("read-only %d, no-run %d, all %d", count(mcpOptions{readOnly: true}), count(mcpOptions{noRun: true}), count(mcpOptions{}))
	}
	tempStore(t)
	s := &mcpSession{t: t, opts: mcpOptions{readOnly: true}}
	s.call("alm_set", map[string]any{"name": "x", "command": "y"})
	if e := s.replies()[1]["error"]; e == nil {
		t.Error("read-only must refuse alm_set")
	}
}

func TestMCPTools(t *testing.T) {
	tempStore(t)
	t.Setenv("ALM_TEST_CLI", "1")
	if runtime.GOOS == "windows" {
		t.Skip("scripts need sh")
	}
	script := "#!/bin/sh\n# alm:complete: loud[Shout it] soft\necho \"hello $*\"\npwd\n[ \"$1\" = fail ] && exit 3\n[ \"$1\" = slow ] && sleep 20\ntrue\n"
	dir := t.TempDir()
	s := &mcpSession{t: t}
	s.call("alm_set", map[string]any{"name": "gs", "command": "git status -sb", "note": "short status"})  // 1
	s.call("alm_script", map[string]any{"name": "greet", "content": script, "note": "says hi"})           // 2
	s.call("alm_list", nil)                                                                               // 3
	s.call("alm_show", map[string]any{"name": "greet"})                                                   // 4
	s.call("alm_run", map[string]any{"name": "greet", "args": []string{"loud", "two words"}, "cwd": dir}) // 5
	s.call("alm_run", map[string]any{"name": "greet", "args": []string{"fail"}})                          // 6
	s.call("alm_run", map[string]any{"name": "greet", "args": []string{"slow"}, "timeout_seconds": 1})    // 7
	s.call("alm_disable", map[string]any{"names": []string{"gs"}})                                        // 8
	s.call("alm_list", map[string]any{"filter": []string{"status=disabled"}})                             // 9
	s.call("alm_run", map[string]any{"name": "gs"})                                                       // 10
	s.call("alm_rename", map[string]any{"from": "gs", "to": "gst"})                                       // 11
	s.call("alm_remove", map[string]any{"names": []string{"gst"}})                                        // 12
	s.call("alm_set", map[string]any{"name": "bad name", "command": "x"})                                 // 13
	s.call("alm_show", map[string]any{"name": "nope"})                                                    // 14
	r := s.replies()

	want := func(id int, isErr bool, parts ...string) {
		t.Helper()
		text, e := toolText(t, r[id])
		if e != isErr {
			t.Errorf("#%d isError = %v: %s", id, e, text)
		}
		for _, p := range parts {
			if !strings.Contains(text, p) {
				t.Errorf("#%d missing %q in:\n%s", id, p, text)
			}
		}
	}
	want(1, false, "gs")
	want(2, false, "greet")
	want(3, false, `"name": "greet"`, `"type": "script"`, `"note": "short status"`)
	want(4, false, "type: script", "loud — Shout it", "source:\n#!/bin/sh")
	real, _ := filepath.EvalSymlinks(dir)
	want(5, false, "exit code 0", "hello loud two words", real)
	want(6, true, "exit code 3", "hello fail")
	want(7, true, "timeout", "hello slow")
	want(8, false, "gs")
	want(9, false, `"status": "disabled"`)
	want(10, true, "disabled")
	want(11, false, "gst")
	want(12, false, "gst")
	want(13, true, "invalid alias name")
	want(14, true, `no alias named "nope"`)

	st, _ := loadStore()
	if st.Get("gst") != nil || st.Get("greet") == nil {
		t.Error("store not updated")
	}
}
