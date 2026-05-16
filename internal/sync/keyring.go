//go:build darwin

package sync

import (
	"github.com/zalando/go-keyring"
)

// KeyringService is the service name registered with the macOS Keychain.
// All work-cal-sync credentials are filed under this name; the per-user
// account name is the CalDAV username from Config.
const KeyringService = "work-cal-sync"

// KeyringStore abstracts password storage so the wizard and sync engine
// can run against an in-memory fake in tests instead of touching the
// real Keychain.
type KeyringStore interface {
	Get(account string) (string, error)
	Set(account, password string) error
	Delete(account string) error
}

// realKeyringStore wraps github.com/zalando/go-keyring and stores all
// secrets under the KeyringService service name.
//
// On macOS this resolves to a generic password entry in the user's
// login.keychain (Keychain Access shows it under "Passwords"). The
// underlying library uses the Security.framework SecKeychain* APIs, so
// access prompts behave the same as any other native Keychain client.
type realKeyringStore struct{}

// NewKeyringStore returns a KeyringStore backed by the real macOS
// Keychain via go-keyring. Use this in production; tests should
// substitute a fake to avoid prompting the user or polluting their
// Keychain.
func NewKeyringStore() KeyringStore {
	return realKeyringStore{}
}

// Get retrieves the password stored for account under KeyringService.
func (realKeyringStore) Get(account string) (string, error) {
	return keyring.Get(KeyringService, account)
}

// Set stores password for account under KeyringService, replacing any
// existing entry.
func (realKeyringStore) Set(account, password string) error {
	return keyring.Set(KeyringService, account, password)
}

// Delete removes the entry for account under KeyringService.
func (realKeyringStore) Delete(account string) error {
	return keyring.Delete(KeyringService, account)
}
