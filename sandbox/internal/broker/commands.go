package broker

import "strings"

// Commands gives the commands of the Docker host that the page and the steps show.
// Prefix is how a person calls the command groundcrew: "groundcrew", with the name of a
// container before it, or with the path of the repository. With no Prefix they are the
// scripts of the repository folder.
type Commands struct {
	Prefix     string
	Repository bool // the installation is from a repository, not from a release
}

// NewCommands gives the commands of the version of the broker.
func NewCommands(prefix, version string) Commands {
	return Commands{Prefix: prefix, Repository: !isRelease(version)}
}

// CommandsView is the part of GET /api/onboarding for the page.
type CommandsView struct {
	Install string `json:"install"`
	Update  string `json:"update"`
	Open    string `json:"open"` // makes a new link for the sign-in
	// CLI installs the command groundcrew on the Docker host. Empty: a release has it
	// already, or the repository is in a container. With all of a release in one
	// container, the host does not have it.
	CLI string `json:"cli"`
	// Folder: the commands run in the repository folder.
	Folder bool `json:"folder"`
}

func (c Commands) line(words ...string) string {
	prefix := c.Prefix
	if prefix == "" {
		prefix = "sh scripts/onboard.sh"
	}
	return prefix + " " + strings.Join(words, " ")
}

func (c Commands) Install() string                { return c.line("install") }
func (c Commands) Update() string                 { return c.line("update") }
func (c Commands) MacJoin(name string) string     { return c.line("mac-join", name) }
func (c Commands) PlatformAdd(name string) string { return c.line("platform add", name) }

func (c Commands) PlatformRemove(name string) string {
	return c.line("platform remove", name)
}

func (c Commands) Network(open bool) string {
	if open {
		return c.line("network", "open")
	}
	return c.line("network", "close")
}

func (c Commands) Open() string {
	if c.Prefix == "" {
		return c.line("portal-link")
	}
	return c.line("open")
}

func (c Commands) Unlock() string      { return c.unlock("unlock") }
func (c Commands) UnlockSetup() string { return c.unlock("unlock", "--setup") }

// unlock gives a command that needs the keychain or the TPM of the computer. A repository
// in a container has the same folder on the computer, and the command there finds the
// container. The broker does not know the path of that folder.
func (c Commands) unlock(words ...string) string {
	if c.Prefix == "" || c.Repository && c.inContainer() {
		return "sh scripts/groundcrew " + strings.Join(words, " ")
	}
	return c.line(words...)
}

func (c Commands) inContainer() bool { return strings.HasPrefix(c.Prefix, "docker exec ") }

// Logs gives the command that shows the log of a service.
func (c Commands) Logs(service string) string {
	if c.Prefix == "" {
		return "docker compose logs " + service
	}
	return c.line("logs", service)
}

func (c Commands) View() CommandsView {
	v := CommandsView{Install: c.Install(), Update: c.Update(), Open: c.Open()}
	switch {
	case c.Prefix == "":
		v.CLI, v.Folder = c.line("cli"), true
	case c.Repository && !c.inContainer():
		v.CLI = c.line("cli")
	case c.inContainer() && !c.Repository:
		v.CLI = "curl -fsSL https://ez2.dev/groundcrew/install.sh | sh"
	}
	return v
}

// otherVersion tells if the installed files and the broker are of two different
// versions. The version of a release has a point and is compared as it is. Of two
// commits, one can be the short form of the other.
func otherVersion(files, version string) bool {
	if files == "" || version == "" || version == "dev" {
		return false
	}
	if isRelease(files) || isRelease(version) {
		return files != version
	}
	return !strings.HasPrefix(files, version) && !strings.HasPrefix(version, files)
}

func isRelease(version string) bool { return strings.Contains(version, ".") }
