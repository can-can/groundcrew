package broker

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// The portal and the status show the commands of this installation: those of the
// repository, or those of a release.
func TestCommands(t *testing.T) {
	repo, release := NewCommands("", "33b2147"), NewCommands("groundcrew", "0.1.0")
	big := NewCommands("docker exec gc groundcrew", "0.1.0")
	// A repository with its complete command, also when it is in a container.
	whole := NewCommands("sh ~/groundcrew/scripts/groundcrew", "dev")
	inside := NewCommands("docker exec 0123456789ab groundcrew", "33b2147")
	for _, c := range []struct{ name, got, want string }{
		{"install", repo.Install(), "sh scripts/onboard.sh install"},
		{"install, release", release.Install(), "groundcrew install"},
		{"install, one container", big.Install(), "docker exec gc groundcrew install"},
		{"update", repo.Update(), "sh scripts/onboard.sh update"},
		{"update, release", release.Update(), "groundcrew update"},
		{"open", repo.Open(), "sh scripts/onboard.sh portal-link"},
		{"open, release", release.Open(), "groundcrew open"},
		{"logs", repo.Logs("broker"), "docker compose logs broker"},
		{"logs, release", release.Logs("broker"), "groundcrew logs broker"},
		{"mac-join", repo.MacJoin("mini"), "sh scripts/onboard.sh mac-join mini"},
		{"mac-join, release", release.MacJoin("mini"), "groundcrew mac-join mini"},
		{"platform add", repo.PlatformAdd("acme"), "sh scripts/onboard.sh platform add acme"},
		{"platform add, release", release.PlatformAdd("acme"), "groundcrew platform add acme"},
		{"cli", repo.View().CLI, "sh scripts/onboard.sh cli"},
		{"cli, release", release.View().CLI, ""},
		{"install, whole command", whole.Install(), "sh ~/groundcrew/scripts/groundcrew install"},
		{"open, whole command", whole.Open(), "sh ~/groundcrew/scripts/groundcrew open"},
		{"logs, whole command", whole.Logs("broker"), "sh ~/groundcrew/scripts/groundcrew logs broker"},
		{"cli, whole command", whole.View().CLI, "sh ~/groundcrew/scripts/groundcrew cli"},
		{"open, repository in a container", inside.Open(), "docker exec 0123456789ab groundcrew open"},
		{"cli, repository in a container", inside.View().CLI, ""},
		// The keychain and the TPM are not in the container.
		{"unlock, repository in a container", inside.Unlock(), "sh scripts/groundcrew unlock"},
		{"unlock --setup, repository in a container", inside.UnlockSetup(), "sh scripts/groundcrew unlock --setup"},
		{"unlock --setup", repo.UnlockSetup(), "sh scripts/groundcrew unlock --setup"},
		{"unlock --setup, whole command", whole.UnlockSetup(), "sh ~/groundcrew/scripts/groundcrew unlock --setup"},
		{"unlock --setup, release", release.UnlockSetup(), "groundcrew unlock --setup"},
		{"unlock --setup, one container", big.UnlockSetup(), "docker exec gc groundcrew unlock --setup"},
		{"cli, one container", big.View().CLI, "curl -fsSL https://ez2.dev/groundcrew/install.sh | sh"},
	} {
		if c.got != c.want {
			t.Errorf("%s: %q, want %q", c.name, c.got, c.want)
		}
	}
	want := CommandsView{Install: "groundcrew install", Update: "groundcrew update", Open: "groundcrew open"}
	if v := release.View(); v != want {
		t.Errorf("view: %+v", v)
	}
	if !repo.View().Folder || whole.View().Folder || inside.View().Folder {
		t.Error("only a command with no path runs in the folder of the repository")
	}
}

func TestOtherVersion(t *testing.T) {
	for _, c := range []struct {
		folder, broker string
		want           bool
	}{
		{"", "0.1.0", false},
		{"0.1.0", "", false},
		{"33b2147", "dev", false},
		{"33b2147", "33b2147", false},
		{"33b2147aa", "33b2147", false},
		{"33b2147", "33b2147aa", false},
		{"85e5dc0", "33b2147", true},
		{"0.1.0", "0.1.0", false},
		{"0.1.1", "0.1.10", true}, // not the short form of one commit
		{"0.1.10", "0.1.1", true},
		{"0.1.0", "33b2147", true},
	} {
		if got := otherVersion(c.folder, c.broker); got != c.want {
			t.Errorf("otherVersion(%q, %q) = %v", c.folder, c.broker, got)
		}
	}
}

// The page for the sign-in has no session, so it cannot ask for the command. It is
// in the page itself.
func TestPageHasTheOpenCommand(t *testing.T) {
	files := fstest.MapFS{"index.html": {Data: []byte(`<body><div id="root"></div></body>`)}}
	for _, c := range []struct{ open, want string }{
		{"groundcrew open", `<body><div id="root" data-open="groundcrew open"></div></body>`},
		{`docker exec "a<b" groundcrew open`, `<body><div id="root" data-open="docker exec &#34;a&lt;b&#34; groundcrew open"></div></body>`},
	} {
		mux := http.NewServeMux()
		portalRoutes(mux, files, c.open)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		b, err := io.ReadAll(w.Body)
		if err != nil || strings.TrimSpace(string(b)) != c.want {
			t.Errorf("page: %s %v", b, err)
		}
	}
}
