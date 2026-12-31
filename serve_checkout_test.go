package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func commitIn(t *testing.T, dir, version string) string {
	t.Helper()
	writeFiles(t, dir, map[string]string{"VERSION": version})
	if out, err := git(dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", version); err != nil {
		t.Fatal(out)
	}
	out, _ := git(dir, "rev-parse", "HEAD")
	return out
}

func versionIn(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "VERSION"))
	return string(b)
}

// A checkout can be there already, from a server that was removed or stopped.
// What runs is always what was asked for and what's recorded, and nobody's
// edits are lost.
func TestServeReusesCheckout(t *testing.T) {
	if !serveSupported || !have("git") {
		t.Skip("needs process groups and git")
	}
	serveTestEnv(t)
	src := gitRepo(t)
	repo := "file://" + src
	first, _ := git(src, "rev-parse", "v1")
	if out, err := git(src, "update-ref", "refs/pull/7/head", "feat/x"); err != nil {
		t.Fatal(out)
	}
	prepare := func(target string, o *serveOpts) (*serveInst, error) {
		t.Helper()
		inst := &serveInst{}
		_, err := prepareRepo(inst, target, o)
		if err == nil {
			err = inst.save()
		}
		return inst, err
	}
	check := func(what string, s *serveInst, err error, want string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		head, _ := git(s.Checkout, "rev-parse", "HEAD")
		if got := versionIn(s.Checkout); got != want || head != s.Commit {
			t.Errorf("%s: runs %q at %s, want %q; recorded %s", what, got, short(head), want, short(s.Commit))
		}
	}
	app := &serveOpts{name: "app"}
	refs := []struct{ ref, want string }{
		{"main", "two"}, {"v1", "one"}, {"feat/x", "feat"}, {first, "one"}, {"pr:7", "feat"}, {"release:v1", "one"}, {"", "two"}, {"release:latest", "one"},
	}
	for _, gone := range []bool{true, false} { // after rm, and after stop
		for _, r := range refs {
			s, err := prepare(strings.TrimSuffix(repo+"@"+r.ref, "@"), app)
			check("start "+r.ref, s, err, r.want)
			writeFiles(t, s.Checkout, map[string]string{".env": "KEY=mine"})
			if gone {
				forgetInst(s, false)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(checkoutDir("app"), ".env")); string(b) != "KEY=mine" {
			t.Errorf("the .env is gone (removed: %v)", gone)
		}
	}

	// Edits stop the move, and stay.
	for _, gone := range []bool{false, true} {
		s, err := prepare(repo+"@v1", app)
		check("v1 again", s, err, "one")
		writeFiles(t, s.Checkout, map[string]string{"VERSION": "edited"})
		if gone {
			forgetInst(s, false)
		}
		if _, err := prepare(repo+"@main", app); err == nil || !strings.Contains(err.Error(), "were changed") {
			t.Errorf("with edits (removed: %v): %v", gone, err)
		}
		if got := versionIn(s.Checkout); got != "edited" {
			t.Errorf("the edit is gone: %q", got)
		}
		if _, err := prepare(repo+"@v1", app); err != nil || versionIn(s.Checkout) != "edited" {
			t.Errorf("the same version with edits: %v, %q", err, versionIn(s.Checkout))
		}
		git(s.Checkout, "checkout", "-q", "--", ".")
	}
	// So does a commit made in the checkout.
	own := commitIn(t, checkoutDir("app"), "own")
	if _, err := prepare(repo+"@main", app); err == nil || !strings.Contains(err.Error(), "commits") {
		t.Errorf("with a commit: %v", err)
	}
	s, err := prepare(repo+"@v1", app)
	check("its own version with a commit", s, err, "own")
	if s.Commit != own {
		t.Errorf("recorded %s, want the commit made there", short(s.Commit))
	}
	forced := &serveOpts{name: "app", force: true}
	s, err = prepare(repo+"@main", forced)
	check("--force", s, err, "two")
	forgetInst(s, true)

	// Another repo's checkout under the name is left alone.
	other := gitRepo(t)
	commitIn(t, other, "other")
	s, err = prepare(repo+"@v1", app)
	check("v1", s, err, "one")
	for _, gone := range []bool{false, true} {
		if gone {
			forgetInst(s, false)
		}
		if _, err := prepare("file://"+other, app); err == nil || !strings.Contains(err.Error(), "another repo") {
			t.Errorf("another repo (removed: %v): %v", gone, err)
		}
		if got := versionIn(s.Checkout); got != "one" {
			t.Errorf("another repo's checkout changed to %q", got)
		}
	}
	s, err = prepare("file://"+other, forced)
	check("another repo with --force", s, err, "other")
	forgetInst(s, true)
	s, err = prepare(repo+"@v1", app)
	check("back to the first", s, err, "one")
	forgetInst(s, false)
	base := filepath.Base(other) // without --name, another name is found
	if err := os.Rename(s.Checkout, checkoutDir(base)); err != nil {
		t.Fatal(err)
	}
	if out, err := git(checkoutDir(base), "worktree", "repair"); err != nil {
		t.Fatal(out)
	}
	s, err = prepare("file://"+other, &serveOpts{})
	check("another repo, no name", s, err, "other")
	if s.Name == base {
		t.Errorf("took over the checkout %s", base)
	}
}

// Starting a branch again stays where it is, though another server of the
// repo fetched newer commits; pull moves it.
func TestServeStartKeepsCommit(t *testing.T) {
	if !serveSupported || !have("git") {
		t.Skip("needs process groups and git")
	}
	serveTestEnv(t)
	src := gitRepo(t)
	repo := "file://" + src
	start := func(target, name string) *serveInst {
		t.Helper()
		s := &serveInst{}
		if _, err := prepareRepo(s, target, &serveOpts{name: name}); err != nil {
			t.Fatal(err)
		}
		if err := s.save(); err != nil {
			t.Fatal(err)
		}
		return s
	}
	a := start(repo, "a")
	next := commitIn(t, src, "three")
	start(repo+"@v1", "b") // fetches
	again := start(repo, "a")
	if versionIn(a.Checkout) != "two" || again.Commit != a.Commit {
		t.Errorf("start runs %q and recorded %s, want %s", versionIn(a.Checkout), short(again.Commit), short(a.Commit))
	}
	// A start at another version that was cancelled moved only the files.
	if _, err := prepareRepo(&serveInst{}, repo+"@feat/x", &serveOpts{name: "a"}); err != nil || versionIn(a.Checkout) != "feat" {
		t.Fatalf("%v, %q", err, versionIn(a.Checkout))
	}
	if again = start(repo, "a"); versionIn(a.Checkout) != "two" || again.Commit != a.Commit {
		t.Errorf("after a cancelled start: %q, recorded %s", versionIn(a.Checkout), short(again.Commit))
	}
	// As older versions recorded it.
	again.Commit = next
	again.save()
	if err := cmdServe([]string{"pull", "a"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := loadInst("a"); versionIn(a.Checkout) != "three" || s.Commit != next {
		t.Errorf("after pull: %q, recorded %s", versionIn(a.Checkout), short(s.Commit))
	}
	// A pinned version that an older alm left at the wrong commit.
	if out, err := exec.Command("git", "-C", checkoutDir("b"), "checkout", "-q", "--detach", next).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	if b := start(repo+"@v1", "b"); versionIn(b.Checkout) != "one" {
		t.Errorf("v1 runs %q", versionIn(b.Checkout))
	}
}
