package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// The proxy remembers when each link and rule was last used, and nothing else
// about the requests. It keeps this in memory and saves it to activity.json,
// where `alm proxy ls` reads it.

const activityEvery = 10 * time.Second

// linkActivity is about one link or rule with its current target; a new target
// starts afresh. In `ls --json` all of it is left out when it isn't known.
type linkActivity struct {
	TrackedSince    *time.Time `json:"trackedSince,omitempty"`
	LastRequest     *time.Time `json:"lastRequest,omitempty"`
	OpenConnections *int       `json:"openConnections,omitempty"`
}

type linkUse struct {
	since, last time.Time
	open        int
}

type activity struct {
	mu      sync.Mutex
	links   map[string]*linkUse
	changed bool
	saving  sync.Mutex
	file    string
}

func activityKey(host, rule, source, target string) string {
	return host + "\n" + rule + "\n" + source + "\n" + target
}

func (r proxyRoute) activityKey() string { return activityKey(r.Host, r.rule, r.Source, r.Target) }

func activityFile(d string) string { return filepath.Join(d, "activity.json") }

func readActivity(d string) map[string]linkActivity {
	var m map[string]linkActivity
	b, err := os.ReadFile(activityFile(d))
	if err != nil || json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

// newActivity continues from what an earlier proxy saved; its connections are
// gone.
func newActivity(d string) *activity {
	a := &activity{links: map[string]*linkUse{}, file: activityFile(d), changed: true}
	for k, v := range readActivity(d) {
		if v.TrackedSince != nil {
			u := &linkUse{since: *v.TrackedSince}
			if v.LastRequest != nil {
				u.last = *v.LastRequest
			}
			a.links[k] = u
		}
	}
	return a
}

// at returns the entry for a key; a.mu is held.
func (a *activity) at(key string) *linkUse {
	u := a.links[key]
	if u == nil {
		u = &linkUse{since: time.Now()}
		a.links[key] = u
		a.changed = true
	}
	return u
}

// start counts a request for the route. answered is called when its server
// replies, and done when the request is over. A request no server answered
// doesn't count as use: the page for that reloads itself every 2 seconds.
func (a *activity) start(r proxyRoute) (answered, done func()) {
	if a == nil {
		return func() {}, func() {}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	u := a.at(r.activityKey())
	u.open++
	a.changed = true
	ok := false
	return func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			ok, u.last = true, time.Now()
		}, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			u.open--
			if ok {
				u.last = time.Now()
			}
			a.changed = true
		}
}

// sync starts counting for new links and forgets removed ones.
func (a *activity) sync(routes []proxyRoute) {
	a.mu.Lock()
	defer a.mu.Unlock()
	keep := map[string]bool{}
	for _, r := range routes {
		keep[r.activityKey()] = true
		for _, x := range r.Rules {
			keep[activityKey(r.Host, x.String(), x.Source, x.Target)] = true
		}
	}
	for k := range keep {
		a.at(k)
	}
	for k, u := range a.links {
		if !keep[k] && u.open == 0 {
			delete(a.links, k)
			a.changed = true
		}
	}
}

func (a *activity) save() error {
	a.saving.Lock()
	defer a.saving.Unlock()
	a.mu.Lock()
	if !a.changed {
		a.mu.Unlock()
		return nil
	}
	a.changed = false
	out := map[string]linkActivity{}
	for k, u := range a.links {
		since, open := u.since.UTC().Truncate(time.Second), u.open
		v := linkActivity{TrackedSince: &since, OpenConnections: &open}
		if !u.last.IsZero() {
			last := u.last.UTC().Truncate(time.Second)
			v.LastRequest = &last
		}
		out[k] = v
	}
	a.mu.Unlock()
	b, err := json.MarshalIndent(out, "", "  ")
	if err == nil {
		err = replaceFile(a.file, append(b, '\n'), 0o600)
	}
	if err != nil {
		a.mu.Lock()
		a.changed = true
		a.mu.Unlock()
	}
	return err
}

// keepSaving keeps activity.json at most activityEvery old.
func (a *activity) keepSaving(t *routeTable) {
	failed := false
	for ; ; time.Sleep(activityEvery) {
		if routes, ok := t.all(); ok {
			a.sync(routes)
		}
		err := a.save()
		if err != nil && !failed {
			log.Printf("can't save when links were last used: %v", err)
		}
		failed = err != nil
	}
}

// used is the USED column of `alm proxy ls`.
func (a linkActivity) used(now time.Time) string {
	switch {
	case a.OpenConnections == nil:
		return "-"
	case *a.OpenConnections > 0:
		return fmt.Sprintf("now (%d open)", *a.OpenConnections)
	case a.LastRequest == nil:
		return "not yet"
	}
	d := now.Sub(*a.LastRequest)
	i := slices.IndexFunc([]time.Duration{time.Minute, time.Hour, 48 * time.Hour}, func(x time.Duration) bool { return d < x })
	switch i {
	case 0:
		return "just now"
	case 1:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case 2:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}
