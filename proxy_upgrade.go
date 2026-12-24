package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The background proxy keeps running when alm is upgraded. It watches its own
// program file, and replaces itself with the new one when nobody is using it.

// proxyUse counts the requests being answered, including open WebSockets.
type proxyUse struct {
	mu   sync.Mutex
	open int
	last time.Time // when the latest one started
}

func (u *proxyUse) count(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.open++
		u.last = time.Now()
		u.mu.Unlock()
		defer func() {
			u.mu.Lock()
			u.open--
			u.mu.Unlock()
		}()
		h.ServeHTTP(w, r)
	})
}

// maxUpgradeWait is how long connections that never end, like a dev server's
// live reload, can hold an upgrade back.
const maxUpgradeWait = 12 * time.Hour

// free reports whether a restart would bother nobody. After maxUpgradeWait, a
// minute without new requests is enough.
func (u *proxyUse) free(waited time.Duration) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.open == 0 || (waited > maxUpgradeWait && time.Since(u.last) > time.Minute)
}

// ownPath is the path this process was started by. It isn't resolved: after a
// Homebrew upgrade the same path leads to the new version.
func ownPath() string {
	p, err := exec.LookPath(os.Args[0])
	if err != nil {
		return ""
	}
	if p, err = filepath.Abs(p); err != nil {
		return ""
	}
	return p
}

func sameProgram(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

// watchUpgrade sends the program's path once it has been replaced by another
// alm that works, and the proxy is free.
func watchUpgrade(exe string, use *proxyUse, every time.Duration, found chan<- string) {
	was, err := os.Stat(exe)
	if err != nil {
		return
	}
	var seen os.FileInfo // the replacement, as of the last look
	var since time.Time
	ok := false
	for range time.Tick(every) {
		now, err := os.Stat(exe)
		if err != nil || sameProgram(now, was) { // gone for now, or not replaced
			seen = nil
			continue
		}
		if seen == nil || !sameProgram(now, seen) { // it may still be being written
			seen, since, ok = now, time.Now(), false
			continue
		}
		if !ok {
			ver, err := programVersion(exe)
			if err == nil {
				err = canServe(exe)
			}
			if err != nil {
				log.Printf("alm was upgraded, but the proxy stays on %s: %v", getVersion(), err)
				was, seen = now, nil // say it once; look again when the file changes
				continue
			}
			log.Printf("alm was upgraded to %s; restarting when no request is open", ver)
			ok = true
		}
		if use.free(time.Since(since)) {
			found <- exe
			return
		}
	}
}

func programVersion(exe string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, "version").Output()
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "alm "), err
}

// become replaces this process with the program at exe, keeping its arguments,
// environment and process id. It returns only if that fails.
func become(exe string, servers ...*http.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(ctx) // stops listening, and lets a last request finish
	}
	return syscall.Exec(exe, append([]string{exe}, os.Args[1:]...), os.Environ())
}
