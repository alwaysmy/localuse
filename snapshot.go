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
	Owner     string          `json:"owner,omitempty"`
	State     string          `json:"state,omitempty"`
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

type snapshotSource struct {
	path        string
	before      []byte
	existed     bool
	afterSHA256 string
}

func (m *snapshotManifest) ownerID() string {
	if m.Owner == "" {
		return legacyClientID
	}
	return m.Owner
}

// Snapshot the planned bytes, not another read that could race an editor.
func (s *server) createSnapshot(root, owner string, sources []snapshotSource) (*snapshotManifest, error) {
	id := time.Now().UTC().Format("20060102-150405") + "-" + randomHex(16)
	trashDir := s.trashDirFor(root)
	if err := os.MkdirAll(trashDir, 0o700); err != nil {
		return nil, err
	}
	dir := filepath.Join(trashDir, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(filepath.Join(dir, "files"), 0o700); err != nil {
		return nil, err
	}
	m := &snapshotManifest{TrashDir: trashDir, ID: id, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Tool: "apply_patch", Owner: owner, State: "prepared"}
	for i, source := range sources {
		rel, err := filepath.Rel(root, source.path)
		if err != nil {
			return nil, err
		}
		entry := snapshotEntry{Path: source.path, Rel: filepath.ToSlash(rel), Existed: source.existed, AfterSHA256: source.afterSHA256}
		if entry.Existed {
			entry.BackupRel = filepath.Join("files", fmt.Sprintf("%03d", i))
			if err := os.WriteFile(filepath.Join(dir, entry.BackupRel), source.before, 0o600); err != nil {
				return nil, err
			}
		}
		m.Entries = append(m.Entries, entry)
	}
	if err := saveSnapshotManifest(m); err != nil {
		return nil, err
	}
	return m, nil
}

func saveSnapshotManifest(m *snapshotManifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(m.TrashDir, m.ID, "manifest.json"), b)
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
	if m.ID != id || len(m.Entries) == 0 || len(m.Entries) > 16 {
		return nil, errors.New("invalid snapshot manifest")
	}
	for i, entry := range m.Entries {
		if entry.Existed && entry.BackupRel != filepath.Join("files", fmt.Sprintf("%03d", i)) {
			return nil, errors.New("invalid snapshot backup path")
		}
	}
	m.TrashDir = trashDir
	return &m, nil
}

func (s *server) validateSnapshotTarget(m *snapshotManifest, entry snapshotEntry) error {
	root := filepath.Dir(m.TrashDir)
	if !filepath.IsAbs(entry.Path) {
		return fmt.Errorf("%s: snapshot target is not absolute", entry.Rel)
	}
	path, err := s.resolvePathAt(root, entry.Path)
	if err != nil || !sameWorkspacePath(path, entry.Path) || isProtected(path, protectedPaths(s)) {
		return fmt.Errorf("%s: snapshot target no longer resolves to the original writable workspace path", entry.Rel)
	}
	info, statErr := os.Lstat(path)
	if statErr == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s: snapshot target is no longer a regular file", entry.Rel)
	}
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("%s: could not verify snapshot target: %w", entry.Rel, statErr)
	}
	return nil
}

func snapshotEntryMatchesAfter(entry snapshotEntry) bool {
	if entry.AfterSHA256 == "" {
		return false
	}
	raw, err := os.ReadFile(entry.Path)
	return err == nil && sha256Hex(raw) == entry.AfterSHA256
}

// Restore independently and report every skipped or unsuccessful entry.
func (s *server) restoreSnapshotEntries(m *snapshotManifest, entries []snapshotEntry, force bool) (restored, removed []string, err error) {
	dir := filepath.Join(m.TrashDir, m.ID)
	for _, entry := range entries {
		if targetErr := s.validateSnapshotTarget(m, entry); targetErr != nil {
			err = errors.Join(err, targetErr)
			continue
		}
		if !force && !snapshotEntryMatchesAfter(entry) {
			err = errors.Join(err, fmt.Errorf("%s: output version changed; left untouched", entry.Rel))
			continue
		}
		if entry.Existed {
			raw, readErr := os.ReadFile(filepath.Join(dir, entry.BackupRel))
			if readErr != nil {
				err = errors.Join(err, fmt.Errorf("read backup for %s: %w", entry.Rel, readErr))
				continue
			}
			if writeErr := atomicWrite(entry.Path, raw); writeErr != nil {
				err = errors.Join(err, fmt.Errorf("restore %s: %w", entry.Rel, writeErr))
				continue
			}
			restored = append(restored, entry.Rel)
		} else {
			if removeErr := os.Remove(entry.Path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("remove %s: %w", entry.Rel, removeErr))
				continue
			}
			removed = append(removed, entry.Rel)
		}
	}
	return restored, removed, err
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

// Missing or mismatched post-images are conflicts, not permission to overwrite.
func verifySnapshotBeforeRestore(m *snapshotManifest) []string {
	var modified []string
	for _, e := range m.Entries {
		if !snapshotEntryMatchesAfter(e) {
			modified = append(modified, e.Rel)
		}
	}
	return modified
}
