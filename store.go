package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Alias is a single managed shell alias.
type Alias struct {
	Name        string    `json:"name"`
	Command     string    `json:"command"`
	Enabled     bool      `json:"enabled"`
	Description string    `json:"description,omitempty"`
	Script      *Script   `json:"script,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Script marks an alias that runs a saved shell script via `alm run`.
type Script struct {
	// Path is relative to the scripts directory for copies, absolute when Linked.
	Path   string `json:"path"`
	Linked bool   `json:"linked,omitempty"`
	// Shell runs the script when it has no #! line (default: bash, else sh).
	Shell string `json:"shell,omitempty"`
	// ID names the script's own folder ($ALM_SCRIPT_HOME). It is fixed when
	// the script is first saved, so renaming the alias keeps its data.
	ID string `json:"id,omitempty"`
}

// scriptID is the stable id of a script alias.
func (a Alias) scriptID() string {
	if a.Script != nil && a.Script.ID != "" {
		return a.Script.ID
	}
	return a.Name
}

// scriptHome is the per-script folder for config and state, exposed to the
// script as $ALM_SCRIPT_HOME: <alm config dir>/<script id>/.
func (a Alias) scriptHome() string {
	p, err := storePath()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(p), a.scriptID())
}

// newScriptID picks an id that can't collide with alm's own files.
func newScriptID(name string) string {
	switch name {
	case "scripts", "aliases.json", "plugins", "proxy", "serve":
		return name + "-script"
	}
	return name
}

// shellCommand is the text the shell alias expands to.
func (a Alias) shellCommand() string {
	if a.Script != nil {
		return "alm run " + a.Name
	}
	return a.Command
}

// runTarget reports whether a plain alias is just `alm run <name> [args]`,
// returning the target alias and preset arguments.
func (a Alias) runTarget() (string, []string, bool) {
	if a.Script != nil || strings.ContainsAny(a.Command, "'\"\\$;&|<>()`") {
		return "", nil, false
	}
	f := strings.Fields(a.Command)
	if len(f) < 3 || f[0] != "alm" || f[1] != "run" || f[2] == a.Name {
		return "", nil, false
	}
	return f[2], f[3:], true
}

// scriptFile returns the absolute path of an alias's script.
func (a Alias) scriptFile() string {
	if a.Script == nil {
		return ""
	}
	if a.Script.Linked || filepath.IsAbs(a.Script.Path) {
		return a.Script.Path
	}
	dir, err := scriptsDir()
	if err != nil {
		return a.Script.Path
	}
	return filepath.Join(dir, filepath.FromSlash(a.Script.Path))
}

// scriptsDir is where copied scripts live, next to the alias store.
func scriptsDir() (string, error) {
	p, err := storePath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "scripts"), nil
}

// Store is the on-disk database of aliases.
type Store struct {
	Version int     `json:"version"`
	Aliases []Alias `json:"aliases"`

	path string
}

const storeVersion = 1

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+@%,-]*$`)

var reservedNames = map[string]bool{"alm": true, "command": true, "builtin": true, "alias": true, "unalias": true}

// validateName reports whether name is a safe, portable alias name.
func validateName(name string) error {
	if name == "" {
		return errors.New("alias name cannot be empty")
	}
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid alias name %q (allowed: letters, digits and _ . + @ %% , - ; must not start with a symbol)", name)
	}
	if reservedNames[name] {
		return fmt.Errorf("%q is reserved and cannot be used as an alias name", name)
	}
	return nil
}

// storePath resolves where aliases are stored.
// Order: $ALM_FILE, $XDG_CONFIG_HOME/alm/aliases.json, then
// %APPDATA%\alm\aliases.json on Windows or ~/.config/alm/aliases.json elsewhere.
func storePath() (string, error) {
	if p := os.Getenv("ALM_FILE"); p != "" {
		return p, nil
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "alm", "aliases.json"), nil
	}
	if runtime.GOOS == "windows" {
		if d, err := os.UserConfigDir(); err == nil {
			return filepath.Join(d, "alm", "aliases.json"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".config", "alm", "aliases.json"), nil
}

func loadStore() (*Store, error) {
	p, err := storePath()
	if err != nil {
		return nil, err
	}
	s := &Store{Version: storeVersion, path: p}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("corrupt store %s: %w", p, err)
	}
	s.path = p
	return s, nil
}

// Save writes the store atomically.
func (s *Store) Save() error {
	sort.Slice(s.Aliases, func(i, j int) bool { return s.Aliases[i].Name < s.Aliases[j].Name })
	s.Version = storeVersion
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".aliases-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

func (s *Store) index(name string) int {
	for i := range s.Aliases {
		if s.Aliases[i].Name == name {
			return i
		}
	}
	return -1
}

// Get returns the alias with the given name, or nil.
func (s *Store) Get(name string) *Alias {
	if i := s.index(name); i >= 0 {
		return &s.Aliases[i]
	}
	return nil
}

// Set creates or updates an alias and enables it. It reports whether it was newly created.
func (s *Store) Set(name, command, desc string) (created bool, err error) {
	if err := validateName(name); err != nil {
		return false, err
	}
	if command == "" {
		return false, errors.New("alias command cannot be empty")
	}
	now := time.Now().UTC().Truncate(time.Second)
	if a := s.Get(name); a != nil {
		a.Command = command
		a.Script = nil
		a.Enabled = true
		if desc != "" {
			a.Description = desc
		}
		a.UpdatedAt = now
		return false, nil
	}
	s.Aliases = append(s.Aliases, Alias{
		Name: name, Command: command, Enabled: true, Description: desc,
		CreatedAt: now, UpdatedAt: now,
	})
	return true, nil
}

// SetScript creates or updates a script-backed alias and enables it.
func (s *Store) SetScript(name string, sc Script, desc string) (created bool, err error) {
	if err := validateName(name); err != nil {
		return false, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	if a := s.Get(name); a != nil {
		if sc.ID == "" && a.Script != nil {
			sc.ID = a.scriptID()
		}
		if sc.ID == "" {
			sc.ID = newScriptID(name)
		}
		a.Script, a.Command, a.Enabled, a.UpdatedAt = &sc, "", true, now
		if desc != "" {
			a.Description = desc
		}
		return false, nil
	}
	if sc.ID == "" {
		sc.ID = newScriptID(name)
	}
	s.Aliases = append(s.Aliases, Alias{
		Name: name, Script: &sc, Enabled: true, Description: desc,
		CreatedAt: now, UpdatedAt: now,
	})
	return true, nil
}

// Remove deletes an alias entirely.
func (s *Store) Remove(name string) bool {
	i := s.index(name)
	if i < 0 {
		return false
	}
	s.Aliases = append(s.Aliases[:i], s.Aliases[i+1:]...)
	return true
}

// Rename moves an alias to a new name.
func (s *Store) Rename(from, to string) error {
	if err := validateName(to); err != nil {
		return err
	}
	a := s.Get(from)
	if a == nil {
		return fmt.Errorf("no alias named %q", from)
	}
	if s.Get(to) != nil {
		return fmt.Errorf("alias %q already exists", to)
	}
	a.Name = to
	a.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	return nil
}

// Filter returns aliases matching the given state (sorted by name).
func (s *Store) Filter(f func(Alias) bool) []Alias {
	out := make([]Alias, 0, len(s.Aliases))
	for _, a := range s.Aliases {
		if f == nil || f(a) {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func isEnabled(a Alias) bool  { return a.Enabled }
func isDisabled(a Alias) bool { return !a.Enabled }
