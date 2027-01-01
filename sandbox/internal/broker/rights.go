package broker

import (
	"slices"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The owner gives rights to agents by name: in the lists of the tools and of the
// Macs, and with the token files gh_pat_<agent>. An agent of Multica and of this
// computer has its short name or its ID there. An agent of another platform has
// the name of its platform before it, "acme/bot". So an adapter cannot get the
// rights of an agent of a different platform with its name.

func shortNames(platform string) bool {
	switch platform {
	case key.PlatformMultica, key.PlatformLocal, key.PlatformCore:
		return true
	}
	return false
}

// listed tells if a list of agent IDs has the agent of k. "all" is all agents with a
// sandbox: for an own agent, the owner turns on each thing.
func listed(agents []string, k key.Key) bool {
	id := k.Agent
	if !shortNames(k.Platform) {
		id = k.Platform + "/" + k.Agent
	}
	return slices.Contains(agents, "all") && k.Platform != key.PlatformOwn || k.Agent != "" && slices.Contains(agents, id)
}

// splitAgent reads an entry of a list: "bot" or "acme/bot".
func splitAgent(entry string) (platform, name string) {
	entry = strings.TrimSpace(entry)
	if p, n, ok := strings.Cut(entry, "/"); ok && key.ValidPlatform(p) {
		return p, n
	}
	return key.PlatformMultica, entry
}

// nameRef is the form in which the lists that have names or IDs are compared
// ("": no name).
func nameRef(platform, name string) string {
	s := slug(name)
	if s == "" || shortNames(platform) {
		return s
	}
	return platform + "/" + s
}

// taskRef names the task of k. It is the same for all agents of the task.
func taskRef(k key.Key) string {
	s := k.Scope + "|" + string(k.Kind) + "|" + k.TaskID
	if shortNames(k.Platform) {
		return s
	}
	return k.Platform + "|" + s
}

// taskFolder names the folder of the task of k in a build VM. The IDs of a
// different platform can be short numbers, so they are not enough there.
func taskFolder(k key.Key) string {
	if shortNames(k.Platform) {
		return k.TaskID
	}
	k.Agent = ""
	return k.ID()
}
