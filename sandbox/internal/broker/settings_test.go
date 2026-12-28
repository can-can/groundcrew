package broker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func TestSettingsExtraHosts(t *testing.T) {
	s := &SettingsService{File: filepath.Join(t.TempDir(), "x", "settings.json")}
	for _, bad := range []string{"10.0.0.1", "localhost", "pypi.org:443", "pypi.org/simple", "*.com", "*", "http://pypi.org", "db.internal", "printer.local", "a b.org"} {
		if err := s.SetExtraHosts([]string{bad}); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
	must(t, s.SetExtraHosts([]string{" PyPI.org ", "*.pythonhosted.org", "pypi.org", ""}))
	want := []string{"*.pythonhosted.org", "pypi.org"}
	if got := s.ExtraHosts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("hosts %v", got)
	}
	// The hosts stay through a restart.
	if got := (&SettingsService{File: s.File}).ExtraHosts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the restart: %v", got)
	}
	var none *SettingsService
	if none.ExtraHosts() != nil {
		t.Fatal("nil service")
	}
}

func TestExtraHostsGoIntoTheNetworkPolicy(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.ExtraHosts = func() []string { return []string{"pypi.org"} }
	p := m.networkPolicy(wire.RunRequest{Program: "claude"})
	found := false
	for _, r := range p.Egress {
		if r.Target == "pypi.org" && r.Action == "allow" {
			found = true
		}
	}
	if !found || p.DefaultAction != "deny" {
		t.Fatalf("policy %+v", p)
	}
}

func TestSettingsPageAPI(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"healthy"}`))
		case "/version":
			_, _ = w.Write([]byte(`{"version":"1.2.1"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()
	s := &SettingsService{BrokerVersion: "abc", OpenSandboxURL: up.URL + "/v1", ConnectorURL: "http://127.0.0.1:1"}
	mux := http.NewServeMux()
	s.routes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	page := httptest.NewServer(mux)
	defer page.Close()
	if code, body := pageCall(t, "POST", page.URL+"/api/settings/hosts", `{"hosts":["10.1.2.3"]}`); code != 400 || !strings.Contains(body, "not a host name") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/settings/hosts", `{"hosts":["crates.io"]}`); code != 204 {
		t.Fatal(code)
	}
	v := s.View(context.Background())
	if !reflect.DeepEqual(v.ExtraHosts, []string{"crates.io"}) || len(v.FixedHosts["github"]) == 0 || len(v.FixedHosts["claude"]) == 0 {
		t.Fatalf("view %+v", v)
	}
	if len(v.Versions) != 3 || v.Versions[1].Version != "1.2.1" || !v.Versions[1].OK || v.Versions[2].OK || v.Versions[2].Error == "" {
		t.Fatalf("versions %+v", v.Versions)
	}
}
