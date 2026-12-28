package secretstore

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"sync"
	"time"
)

// Memory is a store that keeps the secrets in the memory of the program. It
// is for a broker with no folder for the store, and for tests.
type Memory struct {
	mu sync.Mutex
	m  map[string]memSecret
}

type memSecret struct {
	value   []byte
	version string
	at      time.Time
}

// Get gives the value of name and its version.
func (s *Memory) Get(name string) ([]byte, string, error) {
	if !GoodName(name) {
		return nil, "", ErrBadName
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[name]
	if !ok {
		return nil, "", ErrNotFound
	}
	return append([]byte(nil), e.value...), e.version, nil
}

// Put saves value as name.
func (s *Memory) Put(name string, value []byte) (string, error) {
	return s.put(name, value, nil, time.Now())
}

// PutIf saves value as name when the store has the version ifVersion of it.
func (s *Memory) PutIf(name string, value []byte, ifVersion string) (string, error) {
	return s.put(name, value, &ifVersion, time.Now())
}

// PutAt is Put with the time at.
func (s *Memory) PutAt(name string, value []byte, at time.Time) (string, error) {
	return s.put(name, value, nil, at)
}

func (s *Memory) put(name string, value []byte, ifVersion *string, at time.Time) (string, error) {
	if !GoodName(name) {
		return "", ErrBadName
	}
	if len(value) > MaxValue {
		return "", ErrTooLarge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ifVersion != nil && s.m[name].version != *ifVersion {
		return "", ErrChanged
	}
	ver := make([]byte, 12)
	_, _ = rand.Read(ver) // it never gives an error
	if s.m == nil {
		s.m = map[string]memSecret{}
	}
	e := memSecret{value: append([]byte(nil), value...), version: hex.EncodeToString(ver), at: at.UTC().Round(0)}
	s.m[name] = e
	return e.version, nil
}

// Delete removes name.
func (s *Memory) Delete(name string) error {
	if !GoodName(name) {
		return ErrBadName
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
	return nil
}

// List gives the secrets, sorted by name.
func (s *Memory) List() ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Entry, 0, len(s.m))
	for n, e := range s.m {
		out = append(out, Entry{Name: n, Version: e.version, Time: e.at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Describe tells where the secrets are.
func (s *Memory) Describe() Info {
	return Info{Title: "memory", Place: "In the memory of the broker. A new start of the broker loses them.", Writable: true}
}
