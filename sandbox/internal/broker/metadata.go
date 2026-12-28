package broker

import (
	"encoding/base32"
	"strconv"
	"strings"
)

// Sandbox metadata keys (state Task 7 rebuilds from).
const (
	MetaKey     = "gc.key"      // key ID (16 hex)
	MetaKeyJSON = "gc.key_json" // chunked, see PutMeta
	MetaMounts  = "gc.mounts"   // chunked JSON []Mount
	MetaExtra   = "gc.extra"    // "true" on an extra sandbox
	// MetaInstance names the broker that owns the sandbox. Rebuild adopts
	// only sandboxes of its own instance, so a second broker (the smoke test)
	// never takes over, pauses or deletes the sandboxes of the main broker.
	MetaInstance = "gc.instance"
	// MetaSpec is the fingerprint of the image and the network policy (specID).
	MetaSpec = "gc.spec"
)

// OpenSandbox validates metadata as Kubernetes labels: a value is at most 63
// chars of [A-Za-z0-9._-] and starts and ends alphanumeric
// (server/opensandbox_server/services/validators.py ensure_metadata_labels).
// JSON does not fit, so PutMeta stores b as lowercase unpadded base32 split
// into 63-char chunks: name, name.1, name.2, ...
const metaChunk = 63

var metaEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

func PutMeta(m map[string]string, name string, b []byte) {
	s := strings.ToLower(metaEnc.EncodeToString(b))
	for i := 0; len(s) > 0 || i == 0; i++ {
		n := min(metaChunk, len(s))
		m[chunkKey(name, i)] = s[:n]
		s = s[n:]
	}
}

func GetMeta(m map[string]string, name string) ([]byte, bool) {
	first, ok := m[name]
	if !ok {
		return nil, false
	}
	var sb strings.Builder
	sb.WriteString(first)
	for i := 1; ; i++ {
		v, ok := m[chunkKey(name, i)]
		if !ok {
			break
		}
		sb.WriteString(v)
	}
	b, err := metaEnc.DecodeString(strings.ToUpper(sb.String()))
	if err != nil {
		return nil, false
	}
	return b, true
}

func chunkKey(name string, i int) string {
	if i == 0 {
		return name
	}
	return name + "." + strconv.Itoa(i)
}
