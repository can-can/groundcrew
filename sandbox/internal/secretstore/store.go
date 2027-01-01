// Package secretstore is the secret store of the broker: the one place for
// each secret that the owner gives. The broker calls the interface Store and
// does not know where the secrets are. The built-in store (Builtin) keeps
// encrypted files. A different store can take its place.
package secretstore

import (
	"errors"
	"regexp"
	"time"
)

// MaxValue is the largest value of a secret, in bytes. It fits the secret
// stores of the large clouds.
const MaxValue = 24 * 1024

var (
	// ErrNotFound: the store does not have the name.
	ErrNotFound = errors.New("secret store: the store does not have this secret")
	// ErrChanged: PutIf named a version that is not the version in the store.
	ErrChanged = errors.New("secret store: the secret changed")
	// ErrTooLarge: the value is larger than MaxValue.
	ErrTooLarge = errors.New("secret store: the value is larger than 24 KB")
	// ErrBadName: the name is not a good name.
	ErrBadName = errors.New("secret store: the name is not lower-case letters, digits and hyphens")
	// ErrLocked: the store is locked until its key arrives.
	ErrLocked = errors.New("secret store: the store is locked")
)

var nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)

// GoodName tells if a store can have a secret with this name: lower-case
// letters, digits and hyphens, for example signin-claude.
func GoodName(name string) bool { return nameRe.MatchString(name) }

// Entry is one secret in a list. It has no value.
type Entry struct {
	Name    string
	Version string
	Time    time.Time // the time of the last put
}

// Info is what a store tells about itself.
type Info struct {
	Title     string // for example "built-in"
	Place     string // one sentence for the owner: where the secrets are
	Writable  bool
	Encrypted bool // the secrets are not plain text where they are kept
}

// Store is a secret store. Each store must do this:
//
//   - After Put answers, Get gives the new value. A renew token works one
//     time: a store that loses a write loses the sign-in.
//   - PutIf replaces only the version that it names. Then two writers cannot
//     put an old sign-in on a newer one.
//   - A value has MaxValue bytes or less. A name is good for GoodName.
//   - No value is in a log line or in an error text.
type Store interface {
	// Get gives the value and its version. The error is ErrNotFound when the
	// store does not have the name.
	Get(name string) (value []byte, version string, err error)
	// Put saves the value and gives its new version.
	Put(name string, value []byte) (version string, err error)
	// PutIf is Put when the store has the version ifVersion of the name.
	// With ifVersion "", the store must not have the name. If not, the error
	// is ErrChanged and the store does not change.
	PutIf(name string, value []byte, ifVersion string) (version string, err error)
	// Delete removes the name. It is not an error when the store does not
	// have it.
	Delete(name string) error
	// List gives the names, sorted, with no value.
	List() ([]Entry, error)
	// Describe tells where the secrets are.
	Describe() Info
}
