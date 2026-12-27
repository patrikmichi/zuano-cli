package keychain

import (
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

// A keychain service that accepts a write and keeps nothing must not look like
// a saved login.
func TestWriteTokenFailsWhenTheStoreForgetsWhatItWasGiven(t *testing.T) {
	setOld, getOld := storeSet, storeGet
	t.Cleanup(func() { storeSet, storeGet = setOld, getOld })
	storeSet = func(service, account, value string) error { return nil }
	storeGet = func(service, account string) (string, error) { return "", keyring.ErrNotFound }

	err := WriteToken("https://gw.example.com", "user@example.com", TokenData{AccessToken: "a", RefreshToken: "r"})
	if err == nil {
		t.Fatal("a session the store did not keep was reported as saved")
	}
	for _, want := range []string{"could not be read back", StoreEnv + "=file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
}

func TestWriteTokenFailsWhenTheStoreReturnsSomethingElse(t *testing.T) {
	setOld, getOld := storeSet, storeGet
	t.Cleanup(func() { storeSet, storeGet = setOld, getOld })
	storeSet = func(service, account, value string) error { return nil }
	storeGet = func(service, account string) (string, error) { return `{"access_token":"other"}`, nil }
	if err := WriteToken("https://gw.example.com", "user@example.com", TokenData{AccessToken: "a"}); err == nil {
		t.Fatal("a different stored value was accepted")
	}
}
