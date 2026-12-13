package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type snapshotEntry struct {
	Path        string `json:"path"`    // absolute path
	Rel         string `json:"rel"`     // workspace-relative display path
	Existed     bool   `json:"existed"` // whether the file existed before the patch
	BackupRel   string `json:"backup_rel,omitempty"`
	AfterSHA256 string `json:"after_sha256,omitempty"` // sha256 recorded right after apply_patch wrote the file
}

type snapshotManifest struct {
	// TrashDir is where this snapshot was read from; not persisted.
	TrashDir  string          `json:"-"`
	ID        string          `json:"id"`
	CreatedAt string          `json:"created_at"`
	Tool      string          `json:"tool"`
	Entries   []snapshotEntry `json:"entries"`
}

// trashDir is the snapshot store for one workspace. Snapshots live next to the
// files they protect so a rollback never has to cross workspaces.
func (s *server) trashDir() string {
	return s.trashDirFor(s.defaultRoot())
}

func (s *server) trashDirFor(root string) string {
	if strings.TrimSpace(root) == "" {
		root = s.defaultRoot()
	}
	return filepath.Join(root, ".mcp-trash")
}

// createSnapshot copies the current bytes of every affected path into
// .mcp-trash/<id>/ so the change can be reversed later.
func (s *server) createSnapshot(tool string, paths []string) (*snapshotManifest, error) {
	id := fmt.Sprintf("%s-%s", time.Now().Format("20060102-150405"), randomHex(4))
	// Snapshots live beside the files they protect: use the workspace that owns
	// the first edited path, not whatever the default happens to be.
	root := s.defaultRoot()
	if len(paths) > 0 {
		for _, candidate := range s.currentRoots() {
			if hasPathPrefix(paths[0], candidate) {
				root = candidate
				break
			}
		}
	}
	dir := filepath.Join(s.trashDirFor(root), id)
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
		return nil, err
	}
	m := &snapshotManifest{TrashDir: s.trashDirFor(root), ID: id, CreatedAt: time.Now().Format(time.RFC3339), Tool: tool}

	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		entry := snapshotEntry{Path: p, Rel: s.relative(p)}
		info, err := os.Stat(p)
		switch {
		case err == nil && !info.IsDir():
			entry.Existed = true
			entry.BackupRel = filepath.Join("files", fmt.Sprintf("%03d", len(m.Entries)))
			raw, readErr := os.ReadFile(p)
			if readErr != nil {
				return nil, readErr
			}
			if writeErr := os.WriteFile(filepath.Join(dir, entry.BackupRel), raw, 0o600); writeErr != nil {
				return nil, writeErr
			}
		case err == nil && info.IsDir():
			return nil, fmt.Errorf("%s is a directory; only files can be patched", entry.Rel)
		case errors.Is(err, os.ErrNotExist):
			entry.Existed = false
		default:
			return nil, err
		}
		m.Entries = append(m.Entries, entry)
	}

	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o600); err != nil {
		return nil, err
	}
	return m, nil
}

// latestSnapshot finds the newest snapshot across every workspace.
func (s *server) latestSnapshot() (*snapshotManifest, error) {
	var best *snapshotManifest
	for _, root := range s.currentRoots() {
		dir := s.trashDirFor(root)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var ids []string
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				ids = append(ids, e.Name())
			}
		}
		if len(ids) == 0 {
			continue
		}
		sort.Strings(ids)
		m, loadErr := s.loadSnapshotFrom(dir, ids[len(ids)-1])
		if loadErr != nil {
			continue
		}
		if best == nil || m.CreatedAt > best.CreatedAt {
			best = m
		}
	}
	if best == nil {
		return nil, errors.New("no snapshots available")
	}
	return best, nil
}

// loadSnapshot looks an id up in every workspace's trash directory.
func (s *server) loadSnapshot(id string) (*snapshotManifest, error) {
	if id == "" {
		return nil, errors.New("snapshot id is required")
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return nil, errors.New("invalid snapshot id")
	}
	for _, root := range s.currentRoots() {
		if m, err := s.loadSnapshotFrom(s.trashDirFor(root), id); err == nil {
			return m, nil
		}
	}
	return nil, fmt.Errorf("snapshot %q not found in any workspace", id)
}

func (s *server) loadSnapshotFrom(trashDir, id string) (*snapshotManifest, error) {
	raw, err := os.ReadFile(filepath.Join(trashDir, id, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m snapshotManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	m.TrashDir = trashDir
	return &m, nil
}

// restoreSnapshot writes every entry back to its pre-patch state. Files that
// did not exist before the patch are removed.
func (s *server) restoreSnapshot(m *snapshotManifest) (restored, removed []string, err error) {
	trash := m.TrashDir
	if trash == "" {
		trash = s.trashDir()
	}
	dir := filepath.Join(trash, m.ID)
	for _, e := range m.Entries {
		if e.Existed {
			raw, readErr := os.ReadFile(filepath.Join(dir, e.BackupRel))
			if readErr != nil {
				return restored, removed, fmt.Errorf("read backup for %s: %w", e.Rel, readErr)
			}
			if writeErr := atomicWrite(e.Path, raw); writeErr != nil {
				return restored, removed, fmt.Errorf("restore %s: %w", e.Rel, writeErr)
			}
			restored = append(restored, e.Rel)
		} else {
			if removeErr := os.Remove(e.Path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return restored, removed, fmt.Errorf("remove %s: %w", e.Rel, removeErr)
			}
			removed = append(removed, e.Rel)
		}
	}
	return restored, removed, nil
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".patch-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// updateSnapshotAfterHashes records post-write file hashes in manifest.json so
// rollback can detect external edits made after apply_patch.
func (s *server) updateSnapshotAfterHashes(m *snapshotManifest, afterByPath map[string]string) error {
	for i := range m.Entries {
		if h, ok := afterByPath[m.Entries[i].Path]; ok {
			m.Entries[i].AfterSHA256 = h
		}
	}
	trash := m.TrashDir
	if trash == "" {
		trash = s.trashDir()
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(trash, m.ID, "manifest.json"), b)
}

// verifySnapshotBeforeRestore checks that every file touched by the snapshot
// still matches its post-patch hash (so rollback won't clobber later user edits).
func verifySnapshotBeforeRestore(m *snapshotManifest) []string {
	var modified []string
	for _, e := range m.Entries {
		if e.AfterSHA256 == "" {
			continue
		}
		raw, err := os.ReadFile(e.Path)
		if err != nil {
			modified = append(modified, fmt.Sprintf("%s (unreadable/deleted)", e.Rel))
			continue
		}
		if sha256Hex(raw) != e.AfterSHA256 {
			modified = append(modified, e.Rel)
		}
	}
	return modified
}
