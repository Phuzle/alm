package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// repoSpec is a git source: where to clone it from and what to check out.
type repoSpec struct {
	Source string // shown and matched: github.com/org/repo, or the URL
	URL    string // what git clones
	Host   string
	Path   string // org/repo
	Ref    string // branch, tag, commit, release:latest, release:TAG, pr:N, or ""
	Subdir string
	tree   string // github.com/o/r/tree/<ref/with/slashes/and/subdir>, split once fetched
}

var (
	hostPathRe = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]*\.[a-z]{2,})(:\d+)?/([^/@#]+)/([^/@#]+)(.*)$`)
	schemeRe   = regexp.MustCompile(`^(https?|ssh|git|file)://`)
)

// looksLikeRepo: is s a git address rather than a folder? (A folder that
// exists always wins; the caller checks that first.)
func looksLikeRepo(s string) bool {
	s = strings.TrimPrefix(s, "git+")
	return schemeRe.MatchString(s) || strings.HasPrefix(s, "git@") || hostPathRe.MatchString(strings.ToLower(s))
}

// splitRef takes a trailing @ref or #ref off the last path segment.
func splitRef(s string) (string, string) {
	slash := strings.LastIndexByte(s, '/')
	if i := strings.IndexAny(s[slash+1:], "@#"); i >= 0 {
		return s[:slash+1+i], s[slash+2+i:]
	}
	return s, ""
}

func parseRepoSpec(raw string) (repoSpec, error) {
	s := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(raw), "git+"), "/")
	var r repoSpec
	switch {
	case strings.HasPrefix(s, "git@"): // git@host:org/repo(.git)(@ref)
		hp, path, ok := strings.Cut(strings.TrimPrefix(s, "git@"), ":")
		if !ok {
			return r, fmt.Errorf("can't read %q as a git address", raw)
		}
		path, r.Ref = splitRef(path)
		path = strings.TrimSuffix(path, ".git")
		r.Host, r.Path = strings.ToLower(hp), path
		r.URL = "git@" + hp + ":" + path + ".git"
		r.Source = r.Host + "/" + path
		return r, nil
	case strings.HasPrefix(s, "file://"):
		u, ref := splitRef(s)
		// file:///path/repo@feat/x: the ref may hold slashes; the path exists.
		if i := strings.LastIndex(s, "@"); i > 0 {
			if st, err := os.Stat(strings.TrimPrefix(s[:i], "file://")); err == nil && st.IsDir() {
				u, ref = s[:i], s[i+1:]
			}
		}
		r.URL, r.Ref, r.Source = u, ref, u
		r.Host, r.Path = "local", strings.TrimSuffix(filepath.Base(u), ".git")
		return r, nil
	}
	rest := schemeRe.ReplaceAllString(s, "")
	scheme := "https"
	if m := schemeRe.FindStringSubmatch(s); m != nil && m[1] != "https" {
		scheme = m[1]
	}
	if i := strings.IndexByte(rest, '/'); i > 0 {
		rest = strings.ToLower(rest[:i]) + rest[i:]
	}
	m := hostPathRe.FindStringSubmatch(rest)
	if m == nil {
		return r, fmt.Errorf("can't read %q as a git address (try github.com/ORG/REPO)", raw)
	}
	r.Host = strings.ToLower(m[1]) + m[2]
	org, repo, tail := m[3], m[4], m[5]
	if tail != "" && (tail[0] == '@' || tail[0] == '#') { // repo@feat/login: the rest is the ref
		r.Ref, tail = tail[1:], ""
	}
	repo = strings.TrimSuffix(repo, ".git")
	r.Path = org + "/" + repo
	r.Source = r.Host + "/" + r.Path
	r.URL = scheme + "://" + r.Host + "/" + r.Path + ".git"

	// What a browser address adds: /tree/REF/dir, /commit/SHA, /pull/N …
	parts := strings.Split(strings.Trim(tail, "/"), "/")
	if len(parts) > 0 && parts[0] == "-" { // GitLab: /-/tree/…, /-/merge_requests/N
		parts = parts[1:]
	}
	if tail == "" {
		parts = nil
	}
	switch {
	case len(parts) == 0:
	case (parts[0] == "tree" || parts[0] == "blob") && len(parts) > 1:
		r.tree = strings.Join(parts[1:], "/")
	case parts[0] == "commit" && len(parts) > 1:
		r.Ref = parts[1]
	case parts[0] == "releases" && len(parts) > 1 && parts[1] == "latest":
		r.Ref = "release:latest"
	case parts[0] == "releases" && len(parts) > 2 && parts[1] == "tag":
		r.Ref = "release:" + strings.Join(parts[2:], "/")
	case (parts[0] == "pull" || parts[0] == "merge_requests" || parts[0] == "pulls") && len(parts) > 1:
		r.Ref = "pr:" + parts[1]
	default:
		return r, fmt.Errorf("can't read %q: unknown path /%s", raw, strings.Join(parts, "/"))
	}
	return r, nil
}

// mirrorDir is the shared clone of a repo.
func (r repoSpec) mirrorDir() string {
	if r.Host == "local" {
		h := sha256.Sum256([]byte(r.URL))
		return filepath.Join(serveDataDir(), "src", "local", hex.EncodeToString(h[:4])+"-"+r.Path+".git")
	}
	return filepath.Join(serveDataDir(), "src", strings.ReplaceAll(r.Host, ":", "_"), r.Path+".git")
}

func checkoutDir(name string) string { return filepath.Join(serveDataDir(), "checkouts", name) }

func git(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	if dir != "" {
		c.Dir = dir
	}
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := c.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		if s == "" {
			s = err.Error()
		}
		return s, errors.New(s)
	}
	return s, nil
}

// gitLoud runs git with its progress on stderr.
func gitLoud(dir string, args ...string) error {
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	c.Stdout, c.Stderr = os.Stderr, os.Stderr
	return c.Run()
}

// ensureMirror clones the repo the first time, and fetches when asked.
func ensureMirror(r repoSpec, fetch bool) (string, error) {
	if !have("git") {
		return "", errors.New("git isn't installed")
	}
	m := r.mirrorDir()
	if !isFile(filepath.Join(m, "HEAD")) {
		if err := os.MkdirAll(filepath.Dir(m), 0o755); err != nil {
			return "", err
		}
		say(dim("cloning " + r.Source + " …"))
		args := []string{"clone", "--quiet", "--bare", "--filter=blob:none", r.URL, m}
		if r.Host == "local" {
			args = slices.Delete(args, 3, 4) // a local clone has every object anyway
		}
		if err := gitLoud("", args...); err != nil {
			os.RemoveAll(m)
			hint := ""
			if strings.Contains(r.Host, "github.com") && have("gh") {
				hint = " (private repo? run: gh auth setup-git)"
			}
			return "", fmt.Errorf("couldn't clone %s%s", r.URL, hint)
		}
		git(m, "config", "remote.origin.fetch", "+refs/heads/*:refs/heads/*")
		return m, nil
	}
	if fetch {
		if out, err := git(m, "fetch", "--quiet", "--prune", "--tags", "--force", "origin", "+refs/heads/*:refs/heads/*"); err != nil {
			return "", fmt.Errorf("couldn't fetch %s: %s", r.Source, out)
		}
	}
	return m, nil
}

// resolved is what a ref turned out to be.
type resolvedRef struct {
	Commit, Kind, Label, Ref, Subdir string
}

func revParse(m, ref string) string {
	out, err := git(m, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

// resolveRef finds the commit for r.Ref in mirror m.
func resolveRef(m string, r repoSpec) (resolvedRef, error) {
	ref := r.Ref
	if r.tree != "" && ref == "" {
		// /tree/feat/login/apps/web: the longest leading part that is a ref.
		parts := strings.Split(r.tree, "/")
		for i := len(parts); i >= 1; i-- {
			cand := strings.Join(parts[:i], "/")
			if revParse(m, "refs/heads/"+cand) != "" || revParse(m, "refs/tags/"+cand) != "" {
				ref, r.Subdir = cand, strings.Join(parts[i:], "/")
				break
			}
		}
		if ref == "" {
			ref, r.Subdir = parts[0], strings.Join(parts[1:], "/")
		}
	}
	out := resolvedRef{Ref: ref, Subdir: r.Subdir}
	switch {
	case ref == "":
		head, err := git(m, "symbolic-ref", "--short", "HEAD")
		if err != nil {
			return out, fmt.Errorf("%s has no default branch", r.Source)
		}
		out.Commit, out.Kind, out.Label = revParse(m, "refs/heads/"+head), "branch", head
		out.Ref = ""
	case ref == "release:latest" || ref == "release":
		tag := latestRelease(m, r)
		if tag == "" {
			return out, fmt.Errorf("%s has no releases or tags", r.Source)
		}
		out.Commit, out.Kind, out.Label = revParse(m, "refs/tags/"+tag), "release", "release "+tag+" (latest)"
		out.Ref = "release:latest"
	case strings.HasPrefix(ref, "release:"):
		tag := strings.TrimPrefix(ref, "release:")
		out.Commit, out.Kind, out.Label = revParse(m, "refs/tags/"+tag), "release", "release "+tag
	case strings.HasPrefix(ref, "pr:"):
		n := strings.TrimPrefix(ref, "pr:")
		local := "refs/alm/pr/" + n
		var err error
		for _, remote := range []string{"refs/pull/" + n + "/head", "refs/merge-requests/" + n + "/head"} {
			if _, err = git(m, "fetch", "--quiet", "--force", "origin", "+"+remote+":"+local); err == nil {
				break
			}
		}
		if err != nil {
			return out, fmt.Errorf("no pull request %s in %s", n, r.Source)
		}
		out.Commit, out.Kind, out.Label = revParse(m, local), "pr", "pull request #"+n
	default:
		switch {
		case revParse(m, "refs/heads/"+ref) != "":
			out.Commit, out.Kind, out.Label = revParse(m, "refs/heads/"+ref), "branch", ref
		case revParse(m, "refs/tags/"+ref) != "":
			out.Commit, out.Kind, out.Label = revParse(m, "refs/tags/"+ref), "tag", "tag "+ref
		case revParse(m, ref) != "":
			out.Commit, out.Kind, out.Label = revParse(m, ref), "commit", "commit "+short(ref)
		default:
			// A commit the clone hasn't seen yet: ask for it by id.
			if regexp.MustCompile(`^[0-9a-f]{7,40}$`).MatchString(ref) {
				if _, err := git(m, "fetch", "--quiet", "origin", ref); err == nil {
					out.Commit, out.Kind, out.Label = revParse(m, "FETCH_HEAD"), "commit", "commit "+short(ref)
				}
			}
		}
	}
	if out.Commit == "" {
		return out, fmt.Errorf("no branch, tag or commit named %q in %s", ref, r.Source)
	}
	return out, nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// latestRelease: GitHub's latest release, else the highest version tag.
func latestRelease(m string, r repoSpec) string {
	if r.Host == "github.com" {
		if have("gh") {
			if out, err := exec.Command("gh", "api", "repos/"+r.Path+"/releases/latest", "--jq", ".tag_name").Output(); err == nil {
				if t := strings.TrimSpace(string(out)); t != "" && revParse(m, "refs/tags/"+t) != "" {
					return t
				}
			}
		}
		cl := &http.Client{Timeout: 10 * time.Second}
		if resp, err := cl.Get("https://api.github.com/repos/" + r.Path + "/releases/latest"); err == nil {
			var v struct {
				Tag string `json:"tag_name"`
			}
			json.NewDecoder(resp.Body).Decode(&v)
			resp.Body.Close()
			if v.Tag != "" && revParse(m, "refs/tags/"+v.Tag) != "" {
				return v.Tag
			}
		}
	}
	out, _ := git(m, "tag", "--sort=-v:refname")
	for _, t := range strings.Split(out, "\n") {
		if t = strings.TrimSpace(t); t != "" {
			return t
		}
	}
	return ""
}

// checkoutHead is the commit dir is at, or "" when git can't tell.
func checkoutHead(dir string) string {
	if !isFile(filepath.Join(dir, ".git")) { // else git looks in the folders above
		return ""
	}
	out, err := git(dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return ""
	}
	return out
}

// foreignCheckout: is there a checkout in dir that isn't one of mirror m's?
func foreignCheckout(m, dir string) bool {
	if !isFile(filepath.Join(dir, ".git")) {
		return false
	}
	common, err := git(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return true
	}
	a, err1 := os.Stat(common)
	b, err2 := os.Stat(m)
	return err1 != nil || err2 != nil || !os.SameFile(a, b)
}

// checkoutEdits says what moving the checkout would lose, or "".
func checkoutEdits(dir string) string {
	if out, _ := git(dir, "status", "--porcelain", "--untracked-files=no"); out != "" {
		return "files in " + tildePath(dir) + " were changed; commit them elsewhere or undo them"
	}
	// alm only ever checks out, so a commit as the last step is somebody's.
	if out, err := git(dir, "log", "--walk-reflogs", "-1", "--format=%gs", "HEAD"); err == nil && strings.HasPrefix(out, "commit") {
		return tildePath(dir) + " has commits of its own; push them or put them on a branch"
	}
	return ""
}

// ensureCheckout makes dir a worktree of mirror m at commit: a new one, or the
// one an earlier server left there.
func ensureCheckout(m, dir, commit string, force bool) error {
	if foreignCheckout(m, dir) {
		if !force {
			return fmt.Errorf("%s is the checkout of another repo; use another --name, or pass --force to replace it", tildePath(dir))
		}
		os.RemoveAll(dir)
	}
	if isFile(filepath.Join(dir, ".git")) {
		if checkoutHead(dir) == commit {
			return nil
		}
		return moveCheckout(dir, commit, force)
	}
	if _, err := os.Stat(dir); err == nil {
		// Left over from a checkout git no longer knows: start again.
		if !strings.HasPrefix(dir, filepath.Join(serveDataDir(), "checkouts")+string(os.PathSeparator)) {
			return fmt.Errorf("%s is in the way", dir)
		}
		os.RemoveAll(dir)
	}
	git(m, "worktree", "prune")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if out, err := git(m, "worktree", "add", "--quiet", "--detach", "--force", dir, commit); err != nil {
		return fmt.Errorf("couldn't check out %s: %s", short(commit), out)
	}
	return nil
}

// reuseCheckout gets the checkout of a server that's started again, and
// returns the commit it runs: the recorded one, as only pull moves a branch.
// One with edits stays as it is. res is what the server's ref is now.
func reuseCheckout(m string, s *serveInst, res resolvedRef) (string, error) {
	want := s.Commit
	if pinnedRef(s) || want == "" || revParse(m, want) == "" {
		want = res.Commit
	}
	if !isFile(filepath.Join(s.Checkout, ".git")) {
		return want, ensureCheckout(m, s.Checkout, want, false)
	}
	head := checkoutHead(s.Checkout)
	if head == "" {
		return s.Commit, nil // its clone was deleted; the files still run
	}
	if head != want && checkoutEdits(s.Checkout) == "" {
		// alm 0.15.2 and older left it elsewhere, or a start was cancelled.
		return want, moveCheckout(s.Checkout, want, false)
	}
	return head, nil
}

// pinnedRef: a tag, commit or named release, which pull doesn't move.
func pinnedRef(s *serveInst) bool {
	return s.RefKind == "tag" || s.RefKind == "commit" || (s.RefKind == "release" && s.Ref != "release:latest")
}

// moveCheckout points the worktree at another commit, refusing to drop edits.
func moveCheckout(dir, commit string, force bool) error {
	if !force {
		if lost := checkoutEdits(dir); lost != "" {
			return errors.New(lost + ", or pass --force to drop them")
		}
	}
	args := []string{"checkout", "--quiet", "--detach"}
	if force {
		args = append(args, "--force")
	}
	if out, err := git(dir, append(args, commit)...); err != nil {
		return fmt.Errorf("couldn't move to %s: %s", short(commit), out)
	}
	return nil
}

func removeCheckout(s *serveInst) {
	if s.Checkout == "" {
		return
	}
	if r, err := parseRepoSpec(s.URL); err == nil {
		git(r.mirrorDir(), "worktree", "remove", "--force", s.Checkout)
		git(r.mirrorDir(), "worktree", "prune")
	}
	if strings.HasPrefix(s.Checkout, filepath.Join(serveDataDir(), "checkouts")) {
		os.RemoveAll(s.Checkout)
	}
}

// refName turns a ref into something a name can hold.
func refName(ref string) string {
	ref = strings.TrimPrefix(ref, "release:")
	ref = strings.ReplaceAll(ref, "pr:", "pr")
	ref = regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(ref, "-")
	return strings.Trim(ref, "-.")
}
