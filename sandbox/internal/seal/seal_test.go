package seal

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	keyA = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	keyB = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestBox(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "d", ".sealed")
	b := &Box{Mark: mark}

	// Before the broker tells it: plain, as an older version reads it.
	if v, err := b.Close("n", []byte("secret")); err != nil || string(v) != "secret" || b.On() || !b.Ready() {
		t.Fatalf("a new box: %q, %v", v, err)
	}
	must(t, b.Use(keyA, false))
	if v, err := b.Close("n", []byte("secret")); err != nil || string(v) != "secret" {
		t.Fatalf("a key and no order to encrypt: %q, %v", v, err)
	}

	must(t, b.Use(keyA, true))
	v, err := b.Close("n", []byte("secret"))
	if err != nil || !Sealed(v) || strings.Contains(string(v), "secret") {
		t.Fatalf("encrypted: %q, %v", v, err)
	}
	if w, err := b.Close("n", v); err != nil || string(w) != string(v) {
		t.Fatalf("an encrypted value is encrypted again: %q, %v", w, err)
	}
	if p, err := b.Open("n", append(v, '\n')); err != nil || string(p) != "secret" {
		t.Fatalf("open: %q, %v", p, err)
	}
	if p, err := b.Open("n", []byte("old plain")); err != nil || string(p) != "old plain" {
		t.Fatalf("a plain value: %q, %v", p, err)
	}
	if _, err := b.Open("other", v); !errors.Is(err, ErrOtherKey) {
		t.Fatalf("a value with a different name: %v", err)
	}

	// A new start of the program: no plain value goes out before the key comes.
	b = &Box{Mark: mark}
	if !b.On() || b.Ready() {
		t.Fatal("the new start forgot that the values are encrypted")
	}
	if _, err := b.Close("n", []byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("close with no key: %v", err)
	}
	if _, err := b.Open("n", v); !errors.Is(err, ErrNoKey) {
		t.Fatalf("open with no key: %v", err)
	}
	// It stays encrypted also when a broker says no.
	must(t, b.Use(keyA, false))
	if w, err := b.Close("n", []byte("x")); err != nil || !Sealed(w) {
		t.Fatalf("after the new start: %q, %v", w, err)
	}
	must(t, b.Use(keyB, true))
	if _, err := b.Open("n", v); !errors.Is(err, ErrOtherKey) {
		t.Fatalf("a lost key: %v", err)
	}
	if err := b.Use("short", true); err == nil {
		t.Fatal("a bad key was taken")
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatal(err)
	}
}

func TestNilBoxIsPlain(t *testing.T) {
	var b *Box
	if v, err := b.Close("n", []byte("x")); err != nil || string(v) != "x" || !b.Ready() {
		t.Fatalf("%q, %v", v, err)
	}
	if v, err := b.Open("n", []byte("x")); err != nil || string(v) != "x" {
		t.Fatalf("%q, %v", v, err)
	}
	if _, err := b.Open("n", []byte(prefix+"AAAA")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("an encrypted value: %v", err)
	}
}

func TestKeyForADifferentUse(t *testing.T) {
	b := &Box{}
	if b.Key("a") != "" {
		t.Fatal("a key from nothing")
	}
	must(t, b.Use(keyA, false))
	if a, c := b.Key("a"), b.Key("b"); len(a) != 64 || a == c || a == keyA || a != b.Key("a") {
		t.Fatalf("keys %q and %q", a, c)
	}
}
