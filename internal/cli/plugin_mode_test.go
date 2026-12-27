package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A hook script a plugin ships runs with the mode the plugin asked for, not
// with whatever mode a file of that name already had.
func TestReplacingAFileCanSetItsModeExplicitly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes do not apply")
	}
	path := filepath.Join(t.TempDir(), "hooks", "run.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomicMode(path, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o755 {
		t.Errorf("mode = %o, want 755", info.Mode().Perm())
	}
	if err := writeFileAtomicMode(path, []byte("newer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %o, want 644", info.Mode().Perm())
	}
	if b, _ := os.ReadFile(path); string(b) != "newer" {
		t.Errorf("content %q", b)
	}
	// Editing a settings file keeps the mode its owner gave it.
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Errorf("an edit changed the mode to %o", info.Mode().Perm())
	}
}
