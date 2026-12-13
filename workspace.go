package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// workspaceEntry is one configured directory the file tools may touch.
type workspaceEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// workspaceStore holds the allowed roots and their optional names.
//
// There is deliberately no "current workspace" state: two Gemini tasks may call
// this server at the same time, so a global switch would silently redirect one
// task into the other's project. Tools take an explicit `workspace` argument
// (or use the first entry) and everything is resolved statelessly.
type workspaceStore struct {
	mu      sync.RWMutex
	entries []workspaceEntry
	file    string // persistence path; empty means memory-only
}

func newWorkspaceStore(seed []string) *workspaceStore {
	st := &workspaceStore{}
	for _, p := range seed {
		abs := p
		if a, err := filepath.Abs(p); err == nil {
			abs = a
		}
		name := strings.ToLower(filepath.Base(abs))
		if name == "" || name == "." {
			name = fmt.Sprintf("ws%d", len(st.entries)+1)
		}
		st.entries = append(st.entries, workspaceEntry{Name: uniqueName(st.entries, name), Path: abs})
	}
	return st
}

func uniqueName(existing []workspaceEntry, want string) string {
	seen := map[string]bool{}
	for _, e := range existing {
		seen[strings.ToLower(e.Name)] = true
	}
	if !seen[strings.ToLower(want)] {
		return want
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s%d", want, i)
		if !seen[strings.ToLower(cand)] {
			return cand
		}
	}
}

// loadWorkspaces reads workspaces.json. A missing file is not an error: the
// roots given on the command line are used as-is.
func loadWorkspaces(path string, seed []string) (*workspaceStore, error) {
	st := newWorkspaceStore(seed)
	st.file = path
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return nil, err
	}
	var entries []workspaceEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("parse workspaces: %w", err)
	}
	if len(entries) == 0 {
		return st, nil
	}
	st.entries = nil
	for _, e := range entries {
		if strings.TrimSpace(e.Path) == "" {
			continue
		}
		abs, absErr := filepath.Abs(e.Path)
		if absErr != nil {
			continue
		}
		if real, symErr := filepath.EvalSymlinks(abs); symErr == nil {
			abs = real
		}
		name := strings.TrimSpace(e.Name)
		if name == "" {
			name = strings.ToLower(filepath.Base(abs))
		}
		st.entries = append(st.entries, workspaceEntry{Name: name, Path: abs})
	}
	return st, nil
}

// save snapshots the list and writes it, taking the read lock itself.
func (st *workspaceStore) save() error {
	st.mu.RLock()
	snapshot := append([]workspaceEntry(nil), st.entries...)
	st.mu.RUnlock()
	return st.writeSnapshot(snapshot)
}

// saveLocked must only be called with the write lock held. save() is not
// reentrant: RLock while holding Lock deadlocks.
func (st *workspaceStore) saveLocked() error {
	if st.file == "" {
		return nil
	}
	return st.writeSnapshot(append([]workspaceEntry(nil), st.entries...))
}

func (st *workspaceStore) writeSnapshot(snapshot []workspaceEntry) error {
	if st.file == "" {
		return nil
	}
	raw, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(st.file), 0o700); err != nil {
		return err
	}
	tmp := st.file + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.file)
}

func (st *workspaceStore) list() []workspaceEntry {
	if st == nil {
		return nil
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := append([]workspaceEntry(nil), st.entries...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (st *workspaceStore) paths() []string {
	entries := st.list()
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

// lookup resolves a workspace argument: an exact name, a case-insensitive name,
// or an absolute path that matches a configured entry.
func (st *workspaceStore) lookup(nameOrPath string) (string, bool) {
	nameOrPath = strings.TrimSpace(nameOrPath)
	if nameOrPath == "" {
		return "", false
	}
	entries := st.list()
	for _, e := range entries {
		if strings.EqualFold(e.Name, nameOrPath) {
			return e.Path, true
		}
	}
	clean := filepath.Clean(nameOrPath)
	for _, e := range entries {
		if strings.EqualFold(filepath.Clean(e.Path), clean) {
			return e.Path, true
		}
	}
	return "", false
}

func (st *workspaceStore) defaultPath() string {
	entries := st.list()
	if len(entries) == 0 {
		return "."
	}
	return entries[0].Path
}

// add registers a new directory. The path must exist and not duplicate another
// entry; the name is made unique automatically.
func (st *workspaceStore) add(name, path string) (workspaceEntry, error) {
	abs, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return workspaceEntry{}, err
	}
	if real, symErr := filepath.EvalSymlinks(abs); symErr == nil {
		abs = real
	}
	info, statErr := os.Stat(abs)
	if statErr != nil || !info.IsDir() {
		return workspaceEntry{}, fmt.Errorf("%q is not an existing directory", path)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	for _, e := range st.entries {
		if strings.EqualFold(filepath.Clean(e.Path), filepath.Clean(abs)) {
			return workspaceEntry{}, fmt.Errorf("already configured as %q", e.Name)
		}
	}
	want := strings.TrimSpace(name)
	if want == "" {
		want = strings.ToLower(filepath.Base(abs))
	}
	entry := workspaceEntry{Name: uniqueName(st.entries, want), Path: abs}
	st.entries = append(st.entries, entry)
	if err := st.saveLocked(); err != nil {
		st.entries = st.entries[:len(st.entries)-1]
		return workspaceEntry{}, err
	}
	return entry, nil
}

func (st *workspaceStore) remove(name string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.entries) <= 1 {
		return fmt.Errorf("refusing to remove the last workspace")
	}
	for i, e := range st.entries {
		if strings.EqualFold(e.Name, strings.TrimSpace(name)) {
			removed := append([]workspaceEntry(nil), st.entries...)
			st.entries = append(st.entries[:i], st.entries[i+1:]...)
			if err := st.saveLocked(); err != nil {
				st.entries = removed
				return err
			}
			return nil
		}
	}
	return fmt.Errorf("unknown workspace %q", name)
}

// ---- server helpers ----

func (s *server) workspaceNames() []string {
	if s.workspaces == nil {
		return nil
	}
	out := make([]string, 0)
	for _, e := range s.workspaces.list() {
		out = append(out, e.Name)
	}
	return out
}

func (s *server) currentRoots() []string {
	if s.workspaces == nil {
		return append([]string(nil), s.roots...)
	}
	return s.workspaces.paths()
}

func (s *server) defaultRoot() string {
	if s.workspaces != nil {
		if p := s.workspaces.defaultPath(); p != "" && p != "." {
			return p
		}
	}
	if len(s.roots) > 0 {
		return s.roots[0]
	}
	return "."
}

func (s *server) workspaceLabel(root string) string {
	if s.workspaces != nil {
		for _, entry := range s.workspaces.list() {
			if entry.Path == root {
				return entry.Name
			}
		}
	}
	return ""
}

// baseRoot maps an optional workspace argument to a directory to resolve
// relative paths against.
func (s *server) baseRoot(workspace string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return s.defaultRoot(), nil
	}
	if s.workspaces == nil {
		return "", errf("workspace_unknown", "no workspaces configured")
	}
	if p, ok := s.workspaces.lookup(workspace); ok {
		return p, nil
	}
	names := make([]string, 0)
	for _, e := range s.workspaces.list() {
		names = append(names, e.Name)
	}
	return "", errf("workspace_unknown", "unknown workspace %q; configured: %s", workspace, strings.Join(names, ", "))
}
