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
// file is protected by permissions alone. A session saved that way records the
// choice (storeChoiceFile), so the commands after the login, which have no
// such variable, read the same place. The value "keychain" overrides the
// record, and a session saved to the keychain removes it.
const StoreEnv = "ZUANO_CREDENTIAL_STORE"

// storeChoiceFile is the file in the config directory that records a login
// made with StoreEnv=file.
const storeChoiceFile = "credential-store"

var warnFileStore sync.Once

// FileStoreActive reports whether credentials are kept in files.
func FileStoreActive() bool {
	switch os.Getenv(StoreEnv) {
	case "file":
		return true
	case "keychain":
		return false
	}
	dir, err := config.Dir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, storeChoiceFile))
	return err == nil
}

func recordFileStoreChoice() error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, storeChoiceFile), []byte("file\n"), 0o600)
}

func clearFileStoreChoice() {
	if dir, err := config.Dir(); err == nil {
		_ = os.Remove(filepath.Join(dir, storeChoiceFile))
	}
}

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
		if err := keyring.Set(service, account, value); err != nil {
			return err
		}
		if os.Getenv(StoreEnv) == "keychain" {
			clearFileStoreChoice()
		}
		return nil
	}
	warnFileStore.Do(func() {
		fmt.Fprintf(os.Stderr, "WARNING: %s=file keeps credentials in files that only your user can read, not in a keychain. Anyone who can read your files can use them. Later commands use these files until you sign in again with %s=keychain.\n", StoreEnv, StoreEnv)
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
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return recordFileStoreChoice()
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
