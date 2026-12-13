package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type patchOp struct {
	Path           string `json:"path"`
	OldText        string `json:"old_text"`
	NewText        string `json:"new_text"`
	Create         bool   `json:"create"`
	ExpectedSHA256 string `json:"expected_sha256"`
	Expect         *int   `json:"expect"`
	Append         bool   `json:"append"`
}

func handleApplyPatch(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		Workspace string    `json:"workspace"`
		Edits     []patchOp `json:"edits"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	if len(a.Edits) == 0 {
		return toolOutput{}, errf("invalid_args", "edits must not be empty")
	}
	if len(a.Edits) > 16 {
		return toolOutput{}, errf("invalid_args", "at most 16 edits per call")
	}

	// Serialising patches keeps the "read bytes -> verify -> write" sequence
	// atomic against other patches. Tool calls may arrive concurrently (Gemini
	// Task mode can fan out), so this is not optional.
	base, baseErr := s.baseRoot(a.Workspace)
	if baseErr != nil {
		return toolOutput{}, baseErr
	}
	observeWorkspace(ctx, s.workspaceLabel(base))

	s.patchMu.Lock()
	defer s.patchMu.Unlock()

	protected := protectedPaths(s)

	// Phase 1: resolve every path and validate every edit without touching disk.
	type resolved struct {
		op      patchOp
		abs     string
		before  []byte
		after   []byte
		existed bool
	}
	var plan []resolved
	seen := map[string]bool{}

	for _, op := range a.Edits {
		abs, err := s.resolvePathAt(base, op.Path)
		if err != nil {
			return toolOutput{}, err
		}
		if isProtected(abs, protected) {
			return toolOutput{}, errf("protected_path", "%s is a control file and cannot be modified", s.relative(abs))
		}
		dedupeKey := abs
		if runtime.GOOS == "windows" {
			dedupeKey = strings.ToLower(abs)
		}
		if seen[dedupeKey] {
			return toolOutput{}, errf("duplicate_path", "%s appears more than once in this patch", s.relative(abs))
		}
		seen[dedupeKey] = true

		var before []byte
		existed := fileExists(abs)
		if existed {
			before, err = os.ReadFile(abs)
			if err != nil {
				return toolOutput{}, errf("read_failed", "%s: %v", s.relative(abs), err)
			}
			if len(before) > maxTextBytes {
				return toolOutput{}, errf("file_too_large", "%s is larger than %d MiB", s.relative(abs), maxTextBytes>>20)
			}
			if op.ExpectedSHA256 != "" {
				got := sha256Hex(before)
				want := strings.ToLower(strings.TrimPrefix(op.ExpectedSHA256, "sha256:"))
				if (len(want) != 16 && len(want) != 64) || !strings.HasPrefix(got, want) {
					return toolOutput{}, errf("sha_mismatch",
						"%s changed since it was read (expected %s, found %s); re-read the file before patching",
						s.relative(abs), want, got[:16])
				}
			}
		}

		var after []byte
		switch {
		case op.Create:
			if existed {
				return toolOutput{}, errf("already_exists", "%s already exists; drop create:true or use read + old_text", s.relative(abs))
			}
			if op.OldText != "" {
				return toolOutput{}, errf("invalid_args", "%s: create:true requires an empty old_text", s.relative(abs))
			}
			after = []byte(op.NewText)
		case op.Append:
			// Chunked write path for large files: append to the existing bytes
			// without matching old_text. The caller should re-read between chunks.
			if !existed {
				return toolOutput{}, errf("not_found", "%s does not exist; pass create:true for the first chunk", s.relative(abs))
			}
			after = append(append([]byte{}, before...), []byte(op.NewText)...)
		default:
			if !existed {
				return toolOutput{}, errf("not_found", "%s does not exist; pass create:true to create it", s.relative(abs))
			}
			if strings.TrimSpace(op.OldText) == "" {
				return toolOutput{}, errf("invalid_args", "%s: old_text must not be empty (pass create:true for new files, append:true to extend)", s.relative(abs))
			}
			crlf := usesCRLF(before)
			content := normalizeNewlines(string(before))
			oldText := normalizeNewlines(op.OldText)
			newText := normalizeNewlines(op.NewText)
			count := strings.Count(content, oldText)
			want := 1
			if op.Expect != nil {
				want = *op.Expect
			}
			if count != want {
				return toolOutput{}, errf("old_text_mismatch",
					"%s: old_text matched %d times, expected %d; include more surrounding context to make it unique",
					s.relative(abs), count, want)
			}
			// Replace exactly `want` occurrences, not a hard-coded 1.
			replaced := strings.Replace(content, oldText, newText, want)
			after = []byte(replaced)
			if crlf {
				after = []byte(toCRLF(replaced))
			}
		}

		if introducesRedactedPlaceholder(op.OldText, op.NewText) {
			return toolOutput{}, errf("redaction_placeholder",
				"%s: the new content contains a [REDACTED] placeholder; never write redacted text back to disk", s.relative(abs))
		}
		plan = append(plan, resolved{op: op, abs: abs, before: before, after: after, existed: existed})
	}

	// Keep exact preimages and expected postimages before the first write.
	// A prepared snapshot is not an advertised, reusable rollback point.
	sources := make([]snapshotSource, 0, len(plan))
	for _, p := range plan {
		sources = append(sources, snapshotSource{path: p.abs, before: p.before, existed: p.existed, afterSHA256: sha256Hex(p.after)})
	}
	snap, err := s.createSnapshot(base, clientFromContext(ctx), sources)
	if err != nil {
		return toolOutput{}, errf("snapshot_failed", "%v", err)
	}
	observeSnapshot(ctx, snap.ID)

	var written []string
	for i, p := range plan {
		entry := snap.Entries[i]
		if err := ctx.Err(); err != nil {
			return toolOutput{}, s.undoPatchWrites(snap, i, "patch_canceled", err)
		}
		if err := s.validateSnapshotTarget(snap, entry); err != nil {
			return toolOutput{}, s.undoPatchWrites(snap, i, "patch_conflict", err)
		}
		if !matchesPatchPreimage(p.abs, p.before, p.existed) {
			return toolOutput{}, s.undoPatchWrites(snap, i, "patch_conflict", fmt.Errorf("%s changed before it could be written", entry.Rel))
		}
		if err := atomicWrite(p.abs, p.after); err != nil {
			return toolOutput{}, s.undoPatchWrites(snap, i, "write_failed", fmt.Errorf("%s: %w", entry.Rel, err))
		}
		action := "edited"
		if !p.existed {
			action = "created"
		}
		written = append(written, fmt.Sprintf("%s %s (%+d bytes, %d total, sha256:%s)", action, entry.Rel, len(p.after)-len(p.before), len(p.after), entry.AfterSHA256[:16]))
	}
	snap.State = "ready"
	if err := saveSnapshotManifest(snap); err != nil {
		return toolOutput{}, s.undoPatchWrites(snap, len(plan), "snapshot_failed", fmt.Errorf("could not finalize snapshot: %w", err))
	}

	return toolOutput{Text: fmt.Sprintf("snapshot: %s\n%s", snap.ID, strings.Join(written, "\n"))}, nil
}

func matchesPatchPreimage(path string, before []byte, existed bool) bool {
	if !existed {
		_, err := os.Lstat(path)
		return errors.Is(err, os.ErrNotExist)
	}
	current, err := os.ReadFile(path)
	return err == nil && sha256Hex(current) == sha256Hex(before)
}

func summarizeRecovery(restored, removed []string) string {
	return fmt.Sprintf("restored %d file(s) [%s]; removed %d created file(s) [%s]",
		len(restored), strings.Join(restored, ", "), len(removed), strings.Join(removed, ", "))
}

func (s *server) undoPatchWrites(snap *snapshotManifest, count int, code string, cause error) *toolError {
	restored, removed, restoreErr := s.restoreSnapshotEntries(snap, snap.Entries[:count], false)
	snap.State = "rolled_back"
	if restoreErr != nil {
		snap.State = "recovery_required"
	}
	saveErr := saveSnapshotManifest(snap)
	report := summarizeRecovery(restored, removed)
	if restoreErr != nil || saveErr != nil {
		return errf("recovery_required", "patch error: %v; %s; snapshot %s needs review: %v",
			cause, report, snap.ID, errors.Join(restoreErr, saveErr))
	}
	return errf(code, "patch error: %v; %s; snapshot %s had no outstanding edits", cause, report, snap.ID)
}

func handleRollback(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		SnapshotID string `json:"snapshot_id"`
		Force      bool   `json:"force"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}

	snapID := strings.TrimSpace(a.SnapshotID)
	if snapID == "" || snapID == "last" {
		return toolOutput{}, errf("invalid_args", "snapshot_id is required; pass the exact snapshot id returned by apply_patch")
	}

	s.patchMu.Lock()
	defer s.patchMu.Unlock()

	snap, err := s.loadSnapshot(snapID)
	if err != nil {
		return toolOutput{}, errf("snapshot_not_found", "unknown snapshot")
	}
	if snap.ownerID() != clientFromContext(ctx) {
		s.auditRequest(ctx, auditRecord{Event: "snapshot_access_denied", Code: "not_owner"})
		return toolOutput{}, errf("snapshot_not_found", "unknown snapshot")
	}
	observeSnapshot(ctx, snap.ID)
	observeWorkspace(ctx, s.workspaceLabel(filepath.Dir(snap.TrashDir)))
	if snap.State != "" && snap.State != "ready" {
		if snap.State == "rolled_back" {
			return toolOutput{}, errf("snapshot_already_rolled_back", "snapshot %s has already been rolled back", snap.ID)
		}
		return toolOutput{}, errf("recovery_required", "snapshot %s was not finalized; inspect its backups before attempting recovery", snap.ID)
	}
	for _, entry := range snap.Entries {
		if err := s.validateSnapshotTarget(snap, entry); err != nil {
			return toolOutput{}, errf("invalid_snapshot", "%v", err)
		}
	}
	if !a.Force {
		if modified := verifySnapshotBeforeRestore(snap); len(modified) > 0 {
			return toolOutput{}, errf("rollback_conflict", "file(s) modified after snapshot %s: %s (inspect changes first or retry with force=true)", snap.ID, strings.Join(modified, ", "))
		}
	}

	restored, removed, err := s.restoreSnapshotEntries(snap, snap.Entries, a.Force)
	snap.State = "rolled_back"
	if err != nil {
		snap.State = "recovery_required"
	}
	if saveErr := saveSnapshotManifest(snap); err != nil || saveErr != nil {
		return toolOutput{}, errf("recovery_required", "rollback of snapshot %s: %s; review required: %v",
			snap.ID, summarizeRecovery(restored, removed), errors.Join(err, saveErr))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "rolled back snapshot %s (created %s)\n", snap.ID, snap.CreatedAt)
	for _, p := range restored {
		fmt.Fprintf(&b, "  restored %s\n", p)
	}
	for _, p := range removed {
		fmt.Fprintf(&b, "  removed  %s\n", p)
	}
	return toolOutput{Text: b.String()}, nil
}

// usesCRLF reports whether the file's newlines are predominantly CRLF, so a
// one-line edit does not rewrite every line ending and destroy the git diff.
func usesCRLF(b []byte) bool {
	const lf = byte(10)
	const cr = byte(13)
	crlf := 0
	bareLF := 0
	for i := 0; i < len(b); i++ {
		if b[i] != lf {
			continue
		}
		if i > 0 && b[i-1] == cr {
			crlf++
		} else {
			bareLF++
		}
	}
	return crlf > bareLF
}

func toCRLF(s string) string {
	return strings.ReplaceAll(s, string(rune(10)), string([]byte{13, 10}))
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, string([]byte{13, 10}), string(rune(10)))
}

// introducesRedactedPlaceholder reports whether newText introduces any line
// containing a redaction placeholder that was not already present in oldText.
// This allows editing files that legitimately contain the literal (such as
// redaction code or tests) while blocking both net-new placeholders and
// equal-count swaps.
func introducesRedactedPlaceholder(oldText, newText string) bool {
	if !strings.Contains(newText, "[REDACTED") {
		return false
	}
	oldCounts := map[string]int{}
	for _, line := range strings.Split(normalizeNewlines(oldText), "\n") {
		if strings.Contains(line, "[REDACTED") {
			oldCounts[line]++
		}
	}
	newCounts := map[string]int{}
	for _, line := range strings.Split(normalizeNewlines(newText), "\n") {
		if strings.Contains(line, "[REDACTED") {
			newCounts[line]++
		}
	}
	for line, n := range newCounts {
		if n > oldCounts[line] {
			return true
		}
	}
	return false
}
