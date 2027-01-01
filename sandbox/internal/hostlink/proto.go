// Package hostlink is the connection between the broker and the host agent
// (gc-host) on a Mac. The host agent connects out to the broker; the Mac
// listens on no port, and there is no SSH.
//
// The host agent keeps one control WebSocket to the broker. For each
// operation the broker sends an "open" message on it, and the host agent
// opens one more WebSocket (a stream) for that operation. A stream is one
// gate command (list, create, start, stop, delete of a VM) or one command in
// a VM. One TCP connection for each stream: no multiplex code, and TCP gives
// the flow control.
//
// The first message of the host agent on the control connection is "hello":
// its version and the verbs that it knows. A host agent that does not send it
// is an old one.
package hostlink

import "regexp"

// Paths on the broker.
const (
	ControlPath = "/v1/host"
	StreamPath  = "/v1/host/stream"
)

// Open is the message from the broker on the control connection ("op":"open")
// and the keep-alive of the two sides ("op":"ping").
type Open struct {
	Op       string `json:"op"`
	ID       string `json:"id,omitempty"`
	Kind     string `json:"kind,omitempty"` // "gate" or "exec"
	Verb     string `json:"verb,omitempty"` // gate: a verb of gateVerbs or imageVerbs
	Name     string `json:"name,omitempty"` // VM name
	CPU      int    `json:"cpu,omitempty"`
	MemoryMB int    `json:"memory_mb,omitempty"`
	// DiskGB is the disk size of a new VM in GB (create; 0: the size of the base image).
	DiskGB int    `json:"disk_gb,omitempty"`
	Cmd    string `json:"cmd,omitempty"` // exec: one bash command
}

// Hello is the first message of the host agent on the control connection
// ("op":"hello"). A broker that does not know it ignores it.
type Hello struct {
	Op      string   `json:"op"`
	Version string   `json:"version"`
	Verbs   []string `json:"verbs"`
	// TokenStore is where the machine keeps its token: "keychain", "tpm" or "memory".
	// It is empty when the token is in a file on the disk.
	TokenStore string `json:"token_store,omitempty"`
}

// GateResult is the one frame of a gate stream, from the host.
type GateResult struct {
	OK    bool   `json:"ok"`
	Out   string `json:"out,omitempty"`
	Error string `json:"error,omitempty"`
}

// Ctl is a text frame of an exec stream: "stdin_close" (broker to host) or
// "exit" (host to broker, the last frame).
type Ctl struct {
	Type  string `json:"type"`
	Code  int    `json:"code"`
	Error string `json:"error,omitempty"`
}

// The first byte of a binary frame of an exec stream.
const (
	FrameStdin  byte = 0 // broker to host
	FrameStdout byte = 1 // host to broker
	FrameStderr byte = 2 // host to broker
)

// chunk is the largest data part of one frame.
const chunk = 32 << 10

// maxFrame is the largest message that the broker accepts from a Mac. The largest
// binary frame of a host agent is 1+chunk bytes. Its JSON messages are smaller: the
// texts in them are cut, and the list of the build VMs has about 30 bytes for each
// VM. A larger message ends its connection, so it cannot fill the memory of the
// broker.
const maxFrame = 32 * chunk

// VMNameRe is the only form of a VM name that the two sides accept.
var VMNameRe = regexp.MustCompile(`^gc-[0-9a-f]{16}$`)

// HostNameRe is the form of a host name.
var HostNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

var gateVerbs = map[string]bool{"list": true, "create": true, "start": true, "stop": true, "delete": true}

// The verbs about the VM image of the Mac. They have no parameter.
const (
	verbImageStatus = "image-status"
	verbImageBuild  = "image-build"
)

var imageVerbs = map[string]bool{verbImageStatus: true, verbImageBuild: true}
