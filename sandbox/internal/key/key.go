// Package key defines the stable sandbox key of a task.
package key

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
)

// Names of platforms. Each other name is an adapter.
const (
	PlatformLocal   = "local" // the portal and the command groundcrew
	PlatformMultica = "multica"
	PlatformCore    = "groundcrew" // the keys that the broker makes for itself
	PlatformOwn     = "own"        // the own agents: no sandbox and no run
)

type Kind string

const (
	KindIssue     Kind = "issue"
	KindChat      Kind = "chat"
	KindAutopilot Kind = "autopilot"
	KindTask      Kind = "task"
	KindSession   Kind = "session"
	KindJob       Kind = "job"
	// KindBuild is the key of the build VM for macOS jobs (BuildVM). The broker
	// makes it; Validate refuses it, so a request cannot use it.
	KindBuild Kind = "build"
	// KindProbe is the key of the model-probe sandbox. The broker makes it;
	// Validate refuses it, so a request cannot use it.
	KindProbe Kind = "probe"
	// KindSignIn is the key of a sign-in sandbox: the broker runs the sign-in
	// command of a program there. The broker makes it; Validate and
	// ValidateStored refuse it, so no run can use it and a restarted broker
	// never adopts such a sandbox (it deletes it).
	KindSignIn Kind = "signin"
	// KindMacCheck is the key of the jobs with which the broker checks a Mac
	// (MacCheck). The broker makes it; Validate and ValidateStored refuse it, so
	// no run can use it.
	KindMacCheck Kind = "mac_check"
)

// probePrograms are the programs that have a probe sandbox. Kept local so
// this package does not import wire.
var probePrograms = []string{"agy", "claude", "codex", "grok"}

// Local returns the key of a local task (portal or command groundcrew).
func Local(agent, task string) Key {
	return Key{Platform: PlatformLocal, Scope: PlatformLocal, Agent: agent, Kind: KindTask, TaskID: task}
}

// ProbeKey returns the key of the probe sandbox for program.
func ProbeKey(program string) Key {
	return Key{Platform: PlatformCore, Scope: "probe", Agent: "probe", Kind: KindProbe, TaskID: program}
}

// SignInKey returns the key of the sign-in sandbox for program.
func SignInKey(program string) Key {
	return Key{Platform: PlatformCore, Scope: "signin", Agent: "signin", Kind: KindSignIn, TaskID: program}
}

// BuildVM returns the key of the build VM of a Mac. The jobs of all agents and
// platforms use the same build VM.
func BuildVM() Key {
	return Key{Platform: PlatformCore, Scope: "macos", Agent: "macos", Kind: KindBuild, TaskID: "macos"}
}

// MacCheck returns the key of the check jobs of the Mac name.
func MacCheck(name string) Key {
	return Key{Platform: PlatformCore, Scope: "macos", Agent: "macos", Kind: KindMacCheck, TaskID: name}
}

// ValidateStored accepts what Validate accepts, plus the four probe keys.
func (k Key) ValidateStored() error {
	if k.Validate() == nil {
		return nil
	}
	for _, p := range probePrograms {
		if k == ProbeKey(p) {
			return nil
		}
	}
	return fmt.Errorf("invalid stored key: %+v", k)
}

type Key struct {
	Platform string
	Scope    string // workspace, repository or team of the platform
	Agent    string
	Kind     Kind
	TaskID   string // the ID of the task at the platform
}

// ID returns the first 16 hex chars of sha256 over the versioned key fields.
func (k Key) ID() string {
	var raw string
	switch k.Platform {
	case PlatformMultica, PlatformLocal, PlatformCore:
		raw = "v1|" + k.Scope + "|" + k.Agent + "|" + string(k.Kind) + "|" + k.TaskID
	default:
		raw = "v2|" + k.Platform + "|" + k.Scope + "|" + k.Agent + "|" + string(k.Kind) + "|" + k.TaskID
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

type keyJSON struct {
	Platform    string `json:"platform"`
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id"`
	Kind        Kind   `json:"kind"`
	ParentID    string `json:"parent_id"`
}

// MarshalJSON writes the old field names for old clients and adds platform.
func (k Key) MarshalJSON() ([]byte, error) {
	return json.Marshal(keyJSON{
		Platform:    k.Platform,
		WorkspaceID: k.Scope,
		AgentID:     k.Agent,
		Kind:        k.Kind,
		ParentID:    k.TaskID,
	})
}

type keyRaw struct {
	Platform    *string `json:"platform"`
	WorkspaceID *string `json:"workspace_id"`
	Scope       *string `json:"scope"`
	AgentID     *string `json:"agent_id"`
	Agent       *string `json:"agent"`
	Kind        Kind    `json:"kind"`
	ParentID    *string `json:"parent_id"`
	TaskID      *string `json:"task_id"`
}

func pickKeyField(oldName, newName string, oldVal, newVal *string) (string, error) {
	switch {
	case oldVal != nil && newVal != nil:
		if *oldVal != *newVal {
			return "", fmt.Errorf("invalid key: %s and %s have different values", oldName, newName)
		}
		return *oldVal, nil
	case newVal != nil:
		return *newVal, nil
	case oldVal != nil:
		return *oldVal, nil
	default:
		return "", nil
	}
}

func isCoreKind(k Kind) bool {
	switch k {
	case KindProbe, KindSignIn, KindBuild, KindMacCheck:
		return true
	}
	return false
}

// UnmarshalJSON accepts both the old field names (workspace_id, agent_id,
// parent_id) and the new names (scope, agent, task_id), and fills platform
// when it is not in the input.
func (k *Key) UnmarshalJSON(b []byte) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return nil
	}
	var raw keyRaw
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	scope, err := pickKeyField("workspace_id", "scope", raw.WorkspaceID, raw.Scope)
	if err != nil {
		return err
	}
	agent, err := pickKeyField("agent_id", "agent", raw.AgentID, raw.Agent)
	if err != nil {
		return err
	}
	taskID, err := pickKeyField("parent_id", "task_id", raw.ParentID, raw.TaskID)
	if err != nil {
		return err
	}
	var platform string
	if raw.Platform != nil {
		platform = *raw.Platform
	} else {
		switch {
		case isCoreKind(raw.Kind):
			platform = PlatformCore
		case scope == PlatformLocal:
			platform = PlatformLocal
		default:
			platform = PlatformMultica
		}
	}
	*k = Key{
		Platform: platform,
		Scope:    scope,
		Agent:    agent,
		Kind:     raw.Kind,
		TaskID:   taskID,
	}
	return nil
}

var (
	platformRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	idRe       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// ValidPlatform tells if name can be the name of a platform.
func ValidPlatform(name string) bool { return platformRe.MatchString(name) }

// ValidID tells if s can be a scope, agent or task ID of a key.
func ValidID(s string) bool { return idRe.MatchString(s) }

// Validate refuses keys that could share a sandbox by mistake: an invalid
// platform, empty or invalid fields, an unknown kind for the platform, or a
// reserved scope on multica or a non-local scope on local.
func (k Key) Validate() error {
	if !ValidPlatform(k.Platform) {
		return fmt.Errorf("invalid key: platform %q must match ^[a-z][a-z0-9-]{0,31}$", k.Platform)
	}
	if k.Platform == PlatformCore {
		return fmt.Errorf("invalid key: platform %q is reserved", k.Platform)
	}
	for _, f := range []struct{ name, v string }{
		{"workspace_id", k.Scope}, {"agent_id", k.Agent}, {"parent_id", k.TaskID},
	} {
		if !idRe.MatchString(f.v) {
			return fmt.Errorf("invalid key: %s %q must be 1-128 chars of [A-Za-z0-9_-]", f.name, f.v)
		}
	}
	switch k.Platform {
	case PlatformMultica:
		switch k.Scope {
		case PlatformLocal, "probe", "signin", "macos":
			return fmt.Errorf("invalid key: scope %q is reserved for %s", k.Scope, k.Platform)
		}
		switch k.Kind {
		case KindIssue, KindChat, KindAutopilot, KindTask:
		default:
			return fmt.Errorf("invalid key: unknown kind %q for platform %q", k.Kind, k.Platform)
		}
	case PlatformLocal:
		if k.Scope != PlatformLocal {
			return fmt.Errorf("invalid key: scope %q must be %q for platform %q", k.Scope, PlatformLocal, PlatformLocal)
		}
		if k.Kind != KindTask {
			return fmt.Errorf("invalid key: unknown kind %q for platform %q", k.Kind, k.Platform)
		}
	default:
		switch k.Kind {
		case KindTask, KindSession, KindJob:
		default:
			return fmt.Errorf("invalid key: unknown kind %q for platform %q", k.Kind, k.Platform)
		}
	}
	return nil
}
