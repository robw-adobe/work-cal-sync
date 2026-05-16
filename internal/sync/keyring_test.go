//go:build darwin

package sync

import (
	"errors"
	"sync"
	"testing"
)

// fakeKeyringStore is an in-memory KeyringStore used by tests so they
// never touch the real macOS Keychain. It is concurrency-safe so a
// single instance can be shared across goroutines without surprises.
type fakeKeyringStore struct {
	mu      sync.Mutex
	entries map[string]string
}

// newFakeKeyringStore returns an empty fakeKeyringStore.
func newFakeKeyringStore() *fakeKeyringStore {
	return &fakeKeyringStore{entries: map[string]string{}}
}

// Compile-time assertion: fakeKeyringStore satisfies KeyringStore.
var _ KeyringStore = (*fakeKeyringStore)(nil)

// errKeyringEntryNotFound is returned by Get/Delete when no entry exists
// for the requested account. It mirrors go-keyring's ErrNotFound
// semantics closely enough for tests without dragging in the dependency.
var errKeyringEntryNotFound = errors.New("keyring: entry not found")

func (f *fakeKeyringStore) Get(account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.entries[account]
	if !ok {
		return "", errKeyringEntryNotFound
	}
	return v, nil
}

func (f *fakeKeyringStore) Set(account, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[account] = password
	return nil
}

func (f *fakeKeyringStore) Delete(account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.entries[account]; !ok {
		return errKeyringEntryNotFound
	}
	delete(f.entries, account)
	return nil
}

func TestFakeKeyringStore_RoundTrip(t *testing.T) {
	ks := newFakeKeyringStore()

	if _, err := ks.Get("alice"); !errors.Is(err, errKeyringEntryNotFound) {
		t.Errorf("Get on empty store err = %v, want errKeyringEntryNotFound", err)
	}

	if err := ks.Set("alice", "hunter2"); err != nil {
		t.Fatalf("Set() error: %v", err)
	}
	got, err := ks.Get("alice")
	if err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	if got != "hunter2" {
		t.Errorf("Get() = %q, want %q", got, "hunter2")
	}

	// Set should replace the existing value.
	if err := ks.Set("alice", "newpass"); err != nil {
		t.Fatalf("Set() replace error: %v", err)
	}
	got, err = ks.Get("alice")
	if err != nil {
		t.Fatalf("Get() after replace error: %v", err)
	}
	if got != "newpass" {
		t.Errorf("Get() after replace = %q, want %q", got, "newpass")
	}

	if err := ks.Delete("alice"); err != nil {
		t.Fatalf("Delete() error: %v", err)
	}
	if _, err := ks.Get("alice"); !errors.Is(err, errKeyringEntryNotFound) {
		t.Errorf("Get after Delete err = %v, want errKeyringEntryNotFound", err)
	}
	if err := ks.Delete("alice"); !errors.Is(err, errKeyringEntryNotFound) {
		t.Errorf("Delete on missing err = %v, want errKeyringEntryNotFound", err)
	}
}

func TestNewKeyringStore_ReturnsRealStore(t *testing.T) {
	// Sanity-check that the production constructor wires up a non-nil
	// implementation. We deliberately do NOT call Get/Set/Delete on it
	// because that would hit the user's real Keychain.
	ks := NewKeyringStore()
	if ks == nil {
		t.Fatal("NewKeyringStore() returned nil")
	}
	if _, ok := ks.(realKeyringStore); !ok {
		t.Errorf("NewKeyringStore() returned %T, want realKeyringStore", ks)
	}
}
