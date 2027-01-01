// Package hostcmd is the program gc-host, the host agent on a Mac with
// Tart, or on a Linux machine. It connects out to the sandbox-broker and does
// what the broker asks: list, create, start, stop and delete of the macOS build
// VMs, commands in a VM ("tart exec"), and the build of the VM image with the
// scripts that are in this program. A Linux machine has no VM: the commands run
// on the machine itself (hostlink.Linux). The program listens on no port, and
// the broker has no SSH key for this computer.
//
//	gc-host [--config ~/.config/gc-host/config.json]
//	gc-host version
//
// There are two builds: cmd/gc-host (LAN only) and meshhost (its own Go
// module, with a built-in Tailscale node). Both call Main.
package hostcmd

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

// Mesh is the optional "mesh" block: the host agent reaches the broker
// through a built-in node of a mesh network (Tailscale), not over the LAN.
type Mesh struct {
	Hostname string   `json:"hostname"`  // the name of this node in the mesh
	StateDir string   `json:"state_dir"` // the identity of the node; default: mesh/ next to the configuration
	Tags     []string `json:"tags"`      // for example ["tag:gc-host"]
}

// MeshFunc starts the mesh node. It returns the dial function of the agent
// and the function that closes the node. The LAN-only build has none.
type MeshFunc func(ctx context.Context, m Mesh, logf func(string, ...any)) (dial func(ctx context.Context, addr string) (net.Conn, error), closeNode func(), err error)

type config struct {
	Name       string `json:"name"`        // the name of this Mac at the broker
	BrokerAddr string `json:"broker_addr"` // host:port
	CertSHA256 string `json:"cert_sha256"` // of the broker certificate
	TokenFile  string `json:"token_file"`
	// TokenStore, Keychain and AskFile: see token.go.
	TokenStore string `json:"token_store"`
	Keychain   string `json:"keychain"`
	AskFile    string `json:"ask_file"`
	TartBin    string `json:"tart_bin"`   // empty on a Linux machine
	BaseImage  string `json:"base_image"` // default gc-base
	LogDir     string `json:"log_dir"`    // default ~/Library/Logs/gc
	Mesh       *Mesh  `json:"mesh"`       // optional
}

// goos is the system of this computer; a test changes it.
var goos = runtime.GOOS

var meshTagRe = regexp.MustCompile(`^tag:[a-z0-9][a-z0-9-]{0,40}$`)

// loadConfig reads and checks the configuration and the token.
func loadConfig(path string) (config, string, error) {
	var c config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, "", err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, "", fmt.Errorf("%s: %w", path, err)
	}
	if !hostlink.HostNameRe.MatchString(c.Name) {
		return c, "", fmt.Errorf("%s: name must be of [a-z0-9-]", path)
	}
	if _, _, err := net.SplitHostPort(c.BrokerAddr); err != nil {
		return c, "", fmt.Errorf("%s: broker_addr must be host:port", path)
	}
	if h, err := hex.DecodeString(strings.ReplaceAll(c.CertSHA256, ":", "")); err != nil || len(h) != 32 {
		return c, "", fmt.Errorf("%s: cert_sha256 must be 64 hex characters", path)
	}
	if c.TartBin == "" && goos == "linux" {
		// The machine itself does the jobs.
	} else if st, err := os.Stat(c.TartBin); err != nil || st.IsDir() {
		return c, "", fmt.Errorf("%s: tart_bin %q is not a file", path, c.TartBin)
	}
	if err := c.checkStore(path); err != nil {
		return c, "", err
	}
	token := ""
	if c.TokenStore == "" {
		if token, err = readTokenFile(c.TokenFile); err != nil {
			return c, "", err
		}
	}
	if m := c.Mesh; m != nil {
		if !hostlink.HostNameRe.MatchString(m.Hostname) {
			return c, "", fmt.Errorf("%s: mesh hostname must be of [a-z0-9-]", path)
		}
		for _, tag := range m.Tags {
			if !meshTagRe.MatchString(tag) {
				return c, "", fmt.Errorf("%s: mesh tag %q must be tag:<name of [a-z0-9-]>", path, tag)
			}
		}
		if m.StateDir == "" {
			m.StateDir = filepath.Join(filepath.Dir(path), "mesh")
		}
	}
	if c.BaseImage == "" {
		c.BaseImage = "gc-base"
	}
	if c.LogDir == "" {
		home, _ := os.UserHomeDir()
		c.LogDir = filepath.Join(home, "Library", "Logs", "gc")
	}
	return c, token, nil
}

// readTokenFile reads the token from a file on the disk (no token_store).
func readTokenFile(file string) (string, error) {
	st, err := os.Stat(file)
	if err != nil {
		return "", fmt.Errorf("token file: %w", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("the token file %s can be read by other users (chmod 600)", file)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("token file: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", fmt.Errorf("the token file %s is empty", file)
	}
	return token, nil
}

// Main runs the program. mesh is nil in the LAN-only build.
func Main(version string, mesh MeshFunc) {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	home, _ := os.UserHomeDir()
	cfgPath := flag.String("config", filepath.Join(home, ".config", "gc-host", "config.json"), "configuration file")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.LUTC)
	c, token, err := loadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("gc-host: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	dial, closeMesh, err := dialFor(ctx, c, mesh, log.Printf)
	if err != nil {
		log.Fatalf("gc-host: %v", err)
	}
	kind, does := "Mac", "tart "+c.TartBin
	a := &hostlink.Agent{Name: c.Name, Version: version, BrokerAddr: c.BrokerAddr, Token: token, TokenStore: c.TokenStore, CertSHA256: c.CertSHA256, Dial: dial}
	if c.TartBin == "" {
		kind, does = "Linux machine", "jobs run on this machine"
		a.Runner = &hostlink.Linux{}
	} else {
		a.Runner = &hostlink.Tart{Bin: c.TartBin, Base: c.BaseImage, LogDir: c.LogDir}
	}
	via := "the LAN"
	if c.Mesh != nil {
		via = "the mesh node " + c.Mesh.Hostname
	}
	log.Printf("gc-host %s: %s %s, broker %s through %s, %s", version, kind, c.Name, c.BrokerAddr, via, does)
	err = c.runAgent(ctx, a)
	closeMesh()
	if err != nil {
		// launchd or systemd starts the program again; the log line says what to correct.
		if errors.Is(err, hostlink.ErrRefused) {
			log.Fatalf("gc-host: %v (join again: make a new join command for %s in the portal)", err, c.Name)
		}
		log.Fatalf("gc-host: %v (join again: make a new join command in the portal)", err)
	}
}

// dialFor gives the dial function of the agent: nil for the LAN, or the one
// of the mesh node. Call the second result after the agent has ended: the
// agent sends the results of its operations while it stops.
func dialFor(ctx context.Context, c config, mesh MeshFunc, logf func(string, ...any)) (func(context.Context, string) (net.Conn, error), func(), error) {
	if c.Mesh == nil {
		return nil, func() {}, nil
	}
	if mesh == nil {
		return nil, nil, errors.New("the configuration has a mesh block, but this build of gc-host has no mesh node (build it with: make -C sandbox host-agent)")
	}
	return mesh(ctx, *c.Mesh, logf)
}
