package main

import (
	"context"
	"encoding/json"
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
				if !strings.HasPrefix(got, want) {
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

	// Phase 2: snapshot, then write atomically. If a write fails midway, restore.
	paths := make([]string, 0, len(plan))
	for _, p := range plan {
		paths = append(paths, p.abs)
	}
	snap, err := s.createSnapshot("apply_patch", paths)
	if err != nil {
		return toolOutput{}, errf("snapshot_failed", "%v", err)
	}

	var written []string
	afterHashes := make(map[string]string, len(plan))
	for i, p := range plan {
		if err := atomicWrite(p.abs, p.after); err != nil {
			_, _, _ = s.restoreSnapshot(snap)
			return toolOutput{}, errf("write_failed", "%s: %v (all edits rolled back)", s.relative(p.abs), err)
		}
		h := sha256Hex(p.after)
		afterHashes[p.abs] = h
		action := "edited"
		if !p.existed {
			action = "created"
		}
		written = append(written, fmt.Sprintf("%s %s (%+d bytes, %d total, sha256:%s)", action, s.relative(p.abs), len(p.after)-len(p.before), len(p.after), h[:16]))
		_ = i
	}
	_ = s.updateSnapshotAfterHashes(snap, afterHashes)

	return toolOutput{Text: fmt.Sprintf("snapshot: %s\n%s", snap.ID, strings.Join(written, "\n"))}, nil
}

func handleRollback(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		SnapshotID string `json:"snapshot_id"`
		Force      bool   `json:"force"`
	}
	_ = json.Unmarshal(args, &a)

	snapID := strings.TrimSpace(a.SnapshotID)
	if snapID == "" || snapID == "last" {
		return toolOutput{}, errf("invalid_args", "snapshot_id is required; pass the exact snapshot id returned by apply_patch")
	}

	s.patchMu.Lock()
	defer s.patchMu.Unlock()

	snap, err := s.loadSnapshot(snapID)
	if err != nil {
		return toolOutput{}, errf("snapshot_not_found", "%v", err)
	}
	if !a.Force {
		if modified := verifySnapshotBeforeRestore(snap); len(modified) > 0 {
			return toolOutput{}, errf("rollback_conflict", "file(s) modified after snapshot %s: %s (inspect changes first or retry with force=true)", snap.ID, strings.Join(modified, ", "))
		}
	}

	restored, removed, err := s.restoreSnapshot(snap)
	if err != nil {
		return toolOutput{}, errf("rollback_failed", "%v", err)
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

var _ = filepath.Separator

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
