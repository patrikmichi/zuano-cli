package keychain_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/patrikmichi/zuano-cli/internal/keychain"
)

func fileStoreHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(keychain.StoreEnv, "file")
	return home
}

func TestFileStoreKeepsASessionInAnOwnerOnlyFileAndNotInTheKeychain(t *testing.T) {
	home := fileStoreHome(t)
	data := keychain.TokenData{AccessToken: "a", RefreshToken: "r"}
	if err := keychain.WriteToken("https://gw.example.com", "user@example.com", data); err != nil {
		t.Fatal(err)
	}
	got, err := keychain.ReadToken("https://gw.example.com", "user@example.com")
	if err != nil || got.RefreshToken != "r" || got.GatewayOrigin != "https://gw.example.com" {
		t.Fatalf("read: %+v %v", got, err)
	}
	files, _ := filepath.Glob(filepath.Join(home, ".config", "zuano", "credentials", "*.json"))
	if len(files) != 1 {
		t.Fatalf("credential files = %v", files)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(files[0]); info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %o", info.Mode().Perm())
		}
	}
	t.Setenv(keychain.StoreEnv, "")
	if _, err := keychain.ReadToken("https://gw.example.com", "user@example.com"); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("the OS keychain holds the session: %v", err)
	}
}

func TestFileStoreIsPerGatewayAndDeletes(t *testing.T) {
	fileStoreHome(t)
	for _, origin := range []string{"https://a.example.com", "https://b.example.com"} {
		if err := keychain.WriteToken(origin, "user@example.com", keychain.TokenData{AccessToken: origin}); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := keychain.ReadToken("https://b.example.com", "user@example.com"); got.AccessToken != "https://b.example.com" {
		t.Errorf("b = %+v", got)
	}
	if err := keychain.DeleteToken("https://a.example.com", "user@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := keychain.ReadToken("https://a.example.com", "user@example.com"); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("deleted session: %v", err)
	}
	if err := keychain.DeleteToken("https://a.example.com", "user@example.com"); err != nil {
		t.Errorf("a second delete: %v", err)
	}
}

func TestFileStoreRefusesAFileOthersCanRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits")
	}
	home := fileStoreHome(t)
	if err := keychain.WriteToken("https://gw.example.com", "user@example.com", keychain.TokenData{AccessToken: "a"}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(home, ".config", "zuano", "credentials", "*.json"))
	if err := os.Chmod(files[0], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := keychain.ReadToken("https://gw.example.com", "user@example.com"); err == nil {
		t.Error("a world-readable credential file was used")
	}
}
