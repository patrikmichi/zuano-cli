package keychain_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/patrikmichi/zuano-cli/internal/keychain"
)

func TestSecretsRoundTripAndMissingOnesSayWhichIsMissing(t *testing.T) {
	keyring.MockInit()
	if err := keychain.WriteSecret("github", "TOKEN", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if got, err := keychain.ReadSecret("github", "TOKEN"); err != nil || got != "s3cret" {
		t.Fatalf("read = %q, %v", got, err)
	}
	_, err := keychain.ReadSecret("github", "OTHER")
	if !errors.Is(err, keyring.ErrNotFound) || err == nil || !strings.Contains(err.Error(), "OTHER for github is not in the system keychain") {
		t.Errorf("missing: %v", err)
	}
}

func TestSecretsFollowTheFileStoreAndAFailingKeychainIsUnavailable(t *testing.T) {
	fileStoreHome(t)
	if err := keychain.WriteSecret("s", "N", "v"); err != nil {
		t.Fatal(err)
	}
	if got, err := keychain.ReadSecret("s", "N"); err != nil || got != "v" {
		t.Fatalf("file store read = %q, %v", got, err)
	}
	t.Setenv(keychain.StoreEnv, "keychain")
	keyring.MockInitWithError(errors.New("locked"))
	t.Cleanup(keyring.MockInit)
	_, err := keychain.ReadSecret("s", "N")
	var unavailable *keychain.UnavailableError
	if !errors.As(err, &unavailable) || errors.Unwrap(unavailable) == nil {
		t.Errorf("err = %v", err)
	}
	if err := keychain.WriteSecret("s", "N", "v"); err == nil {
		t.Error("a failing keychain stored a secret")
	}
}
