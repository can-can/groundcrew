package hostcmd

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, p, s string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfig(t *testing.T) {
	d := t.TempDir()
	tok, cfg, tart := filepath.Join(d, "token"), filepath.Join(d, "config.json"), filepath.Join(d, "tart")
	write(t, tok, "the-token\n", 0o600)
	write(t, tart, "#!/bin/sh\n", 0o755)
	good := `{"name":"mini","broker_addr":"studio.local:8093","cert_sha256":"` + strings.Repeat("ab", 32) + `","token_file":"` + tok + `","tart_bin":"` + tart + `"}`
	write(t, cfg, good, 0o600)
	c, token, err := loadConfig(cfg)
	if err != nil || c.Name != "mini" || c.BrokerAddr != "studio.local:8093" || token != "the-token" || c.BaseImage != "gc-base" {
		t.Fatalf("%+v %q %v", c, token, err)
	}
	for _, bad := range []struct{ from, to, want string }{
		{`"name":"mini"`, `"name":"Mini!"`, "name"},
		{`studio.local:8093`, `studio.local`, "broker_addr"},
		{strings.Repeat("ab", 32), "abcd", "cert_sha256"},
		{tok, tok + ".none", "token"},
		{tart, tart + ".none", "tart_bin"},
		{`{"name"`, `{"extra":1,"name"`, "unknown field"},
	} {
		write(t, cfg, strings.Replace(good, bad.from, bad.to, 1), 0o600)
		if _, _, err := loadConfig(cfg); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: %v", bad.want, err)
		}
	}
	// Other users of the Mac must not read the token.
	write(t, cfg, good, 0o600)
	write(t, tok, "the-token\n", 0o644)
	if _, _, err := loadConfig(cfg); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("open token file: %v", err)
	}
	write(t, tok, "\n", 0o600)
	if _, _, err := loadConfig(cfg); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty token: %v", err)
	}
}

// Only a Linux machine can work with no Tart: there the jobs run on the machine.
func TestNoTartIsOnlyForLinux(t *testing.T) {
	d := t.TempDir()
	tok, cfg := filepath.Join(d, "token"), filepath.Join(d, "config.json")
	write(t, tok, "the-token\n", 0o600)
	write(t, cfg, `{"name":"box","broker_addr":"studio.local:8093","cert_sha256":"`+strings.Repeat("ab", 32)+`","token_file":"`+tok+`"}`, 0o600)
	t.Cleanup(func(was string) func() { return func() { goos = was } }(goos))
	goos = "linux"
	if _, _, err := loadConfig(cfg); err != nil {
		t.Errorf("linux: %v", err)
	}
	goos = "darwin"
	if _, _, err := loadConfig(cfg); err == nil || !strings.Contains(err.Error(), "tart_bin") {
		t.Errorf("a Mac: %v", err)
	}
}

func TestLoadConfigMesh(t *testing.T) {
	d := t.TempDir()
	tok, cfg, tart := filepath.Join(d, "token"), filepath.Join(d, "config.json"), filepath.Join(d, "tart")
	write(t, tok, "the-token\n", 0o600)
	write(t, tart, "#!/bin/sh\n", 0o755)
	base := `{"name":"mini","broker_addr":"multica-stack:8093","cert_sha256":"` + strings.Repeat("ab", 32) + `","token_file":"` + tok + `","tart_bin":"` + tart + `","mesh":MESH}`
	set := func(mesh string) { write(t, cfg, strings.Replace(base, "MESH", mesh, 1), 0o600) }
	set(`{"hostname":"gc-mini","tags":["tag:gc-host"]}`)
	c, _, err := loadConfig(cfg)
	if err != nil || c.Mesh == nil || c.Mesh.Hostname != "gc-mini" || c.Mesh.StateDir != filepath.Join(d, "mesh") || len(c.Mesh.Tags) != 1 {
		t.Fatalf("%+v %v", c.Mesh, err)
	}
	for mesh, want := range map[string]string{
		`{"hostname":"Bad Name"}`: "mesh hostname",
		`{}`:                      "mesh hostname",
		`{"hostname":"gc-mini","tags":["gc-host"]}`: "mesh tag",
		`{"hostname":"gc-mini","key":"x"}`:          "unknown field",
	} {
		set(mesh)
		if _, _, err := loadConfig(cfg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", mesh, err)
		}
	}
}

// A configuration with a mesh block needs the build that has the mesh node.
func TestMeshBlockNeedsTheMeshBuild(t *testing.T) {
	c := config{Mesh: &Mesh{Hostname: "gc-mini"}}
	if _, _, err := dialFor(context.Background(), c, nil, t.Logf); err == nil || !strings.Contains(err.Error(), "no mesh") {
		t.Fatalf("%v", err)
	}
	d, closeMesh, err := dialFor(context.Background(), config{}, nil, t.Logf)
	if d != nil || err != nil {
		t.Fatalf("LAN: %v", err)
	}
	closeMesh() // no mesh: nothing to close
	called, closed := false, false
	mesh := func(context.Context, Mesh, func(string, ...any)) (func(context.Context, string) (net.Conn, error), func(), error) {
		called = true
		return func(context.Context, string) (net.Conn, error) { return nil, nil }, func() { closed = true }, nil
	}
	d, closeMesh, err = dialFor(context.Background(), c, mesh, t.Logf)
	if d == nil || err != nil || !called {
		t.Fatalf("mesh: %v %v", called, err)
	}
	// The program closes the node after the agent has ended its operations.
	if closeMesh(); !closed {
		t.Fatal("the mesh node was not closed")
	}
}
