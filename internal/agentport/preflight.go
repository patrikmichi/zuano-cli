package agentport

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/patrikmichi/zuano-cli/internal/agentport/txn"
)

var (
	ErrWriteConflict = errors.New("destination already has different content")

	ErrDestinationSymlink = errors.New("destination path contains a symlink")

	ErrLedgerUnavailable = errors.New("manifest ledger is unavailable")

	ErrAmbiguousProjectRollback = errors.New("cannot verify this rollback targets the project it was installed into")
)

// verifyPathHasNoSymlinks lstats every path component from root down to
// filepath.Join(root, rel) inclusive (root itself, each intermediate
// directory, and the leaf), rejecting if any already-existing component is
// a symlink. A component that doesn't exist yet is safe: MkdirAll/
// WriteFile/os.Remove create or act on it fresh, so nothing already there
// could be a symlink. Shared by write preflight (destination) and Rollback
// (deletion target) — both need the identical no-follow guarantee.
func verifyPathHasNoSymlinks(root, rel string) error {
	// Defense in depth: confirm the joined path actually stays under root
	// even though every caller is expected to pass an already-cleaned rel
	// (see txn.VerifyNoSymlinks, which shares this exact algorithm).
	rootClean := filepath.Clean(root)
	full := filepath.Join(root, filepath.FromSlash(rel))
	if full != rootClean && !strings.HasPrefix(full, rootClean+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s escapes %s", ErrDestinationSymlink, full, root)
	}

	if info, err := os.Lstat(root); err == nil {
		if txn.IsLinkMode(info.Mode()) {
			return fmt.Errorf("%w: %s", ErrDestinationSymlink, root)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat %s: %w", root, err)
	}

	cur := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("stat %s: %w", cur, err)
		}
		if txn.IsLinkMode(info.Mode()) {
			return fmt.Errorf("%w: %s", ErrDestinationSymlink, cur)
		}
	}
	return nil
}

// ErrCaseAlias means a path to write differs only in letter case from one
// already there: on a case-insensitive filesystem the write would land on the
// other file.
var ErrCaseAlias = errors.New("destination differs only in letter case from an existing path")

// verifyNoCaseAlias refuses a path whose components match an existing entry
// in every letter but case.
func verifyNoCaseAlias(root, rel string) error {
	cur := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" {
			continue
		}
		entries, err := os.ReadDir(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("read %s: %w", cur, err)
		}
		exact := false
		for _, e := range entries {
			if e.Name() == part {
				exact = true
			} else if strings.EqualFold(e.Name(), part) {
				return fmt.Errorf("%w: %s exists, %s was to be written", ErrCaseAlias, filepath.Join(cur, e.Name()), part)
			}
		}
		if !exact {
			return nil
		}
		cur = filepath.Join(cur, part)
	}
	return nil
}

func preflightWrite(targetPaths string, files map[string][]byte, overwrite bool) error {
	if _, err := LoadManifest(); err != nil {
		return fmt.Errorf("%w: %v", ErrLedgerUnavailable, err)
	}
	for rel := range files {
		if err := verifyPathHasNoSymlinks(targetPaths, rel); err != nil {
			return err
		}
		if err := verifyNoCaseAlias(targetPaths, rel); err != nil {
			return err
		}
	}
	if overwrite {
		return nil
	}
	for rel, data := range files {
		dest := filepath.Join(targetPaths, filepath.FromSlash(rel))
		existing, err := os.ReadFile(dest)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("read existing %s: %w", dest, err)
		}
		if !bytes.Equal(existing, data) {
			return fmt.Errorf("%w: %s (roll back or remove the existing artifact before reinstalling)", ErrWriteConflict, dest)
		}
	}
	return nil
}

func PreflightWrite(plan *Plan) error {
	if plan == nil {
		return fmt.Errorf("nil plan")
	}
	return preflightWrite(plan.TargetPaths, plan.Files, plan.Overwrite)
}

// PreflightWriteAgent is the AgentPlan analogue of PreflightWrite.
func PreflightWriteAgent(plan *AgentPlan) error {
	if plan == nil {
		return fmt.Errorf("nil plan")
	}
	for _, loss := range plan.Loss {
		if loss.Security {
			return fmt.Errorf("agent write refused: target cannot preserve security field %s", loss.Field)
		}
	}
	return preflightWrite(plan.TargetPaths, plan.Files, plan.Overwrite)
}

func verifyProjectRollbackTarget(entry ManifestEntry) error {
	if entry.ProjectRoot == "" {
		return fmt.Errorf("%w: manifest entry %s has no recorded project root (legacy project-scope entry)", ErrAmbiguousProjectRollback, entry.ID)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve current directory: %w", err)
	}
	if !sameProjectRoot(runtime.GOOS, cwd, entry.ProjectRoot) {
		return fmt.Errorf("%w: entry %s was installed from %s, current directory is %s", ErrAmbiguousProjectRollback, entry.ID, entry.ProjectRoot, cwd)
	}
	return nil
}

// sameProjectRoot compares two directories by what they are, not how they
// were spelled: symlinks are resolved, and case is ignored where the
// filesystem is case-insensitive by default (Windows, macOS).
func sameProjectRoot(goos, a, b string) bool {
	resolve := func(p string) string {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		return filepath.Clean(p)
	}
	a, b = resolve(a), resolve(b)
	if goos == "windows" || goos == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
