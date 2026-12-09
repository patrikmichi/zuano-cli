package keychain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/zalando/go-keyring"

	"github.com/patrikmichi/zuano-cli/internal/config"
)

// StoreEnv selects where credentials are kept. Unset, they live in the
// operating system's keychain. The value "file" keeps each one in its own
// owner-only file under the config directory, for a machine with no keychain
// service, such as a headless Linux host; it is an explicit choice because a
// file is protected by permissions alone.
const StoreEnv = "ZUANO_CREDENTIAL_STORE"

var warnFileStore sync.Once

// FileStoreActive reports whether credentials are kept in files.
func FileStoreActive() bool { return os.Getenv(StoreEnv) == "file" }

type storedEntry struct {
	Service string `json:"service"`
	Account string `json:"account"`
	Value   string `json:"value"`
}

func storeDir() (string, error) {
	base, err := config.Dir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "credentials")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func entryPath(service, account string) (string, error) {
	dir, err := storeDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(service + "\x00" + account))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+".json"), nil
}

// backendSet, backendGet and backendDelete are keyring.Set, Get and Delete
// that follow StoreEnv, and fail the same way.
func backendSet(service, account, value string) error {
	if !FileStoreActive() {
		return keyring.Set(service, account, value)
	}
	warnFileStore.Do(func() {
		fmt.Fprintf(os.Stderr, "WARNING: %s=file keeps credentials in files that only your user can read, not in a keychain. Anyone who can read your files can use them.\n", StoreEnv)
	})
	path, err := entryPath(service, account)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(storedEntry{Service: service, Account: account, Value: value})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".entry-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func backendGet(service, account string) (string, error) {
	if !FileStoreActive() {
		return keyring.Get(service, account)
	}
	path, err := entryPath(service, account)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", keyring.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s can be read by others (mode %o); run chmod 600 on it", path, info.Mode().Perm())
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return "", err
	}
	var e storedEntry
	if err := json.Unmarshal(raw, &e); err != nil || e.Service != service || e.Account != account {
		return "", fmt.Errorf("%s is not a credential file", path)
	}
	return e.Value, nil
}

func backendDelete(service, account string) error {
	if !FileStoreActive() {
		return keyring.Delete(service, account)
	}
	path, err := entryPath(service, account)
	if err != nil {
		return err
	}
	if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return keyring.ErrNotFound
	} else if err != nil {
		return err
	}
	return nil
}
