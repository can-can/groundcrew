package broker

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
)

// RemoteEntry is the only part of the broker that the internet can reach: one path, for
// the remote agents (an agent in the cloud, for example Claude Duet). It has a listener of
// its own, which is open only while the owner has the switch on. So the API of the own
// agents (own_api.go) keeps its rule: it answers only at the name localhost.
//
// The way from the internet is the tunnel of the owner (compose.tunnel.yml): cloudflared
// connects out, and it can reach only the relay "door", which goes only to this listener.
// The setup helper starts and removes these two containers.
type RemoteEntry struct {
	Agents     *OwnAgents // with RemoteScope and RemoteTokenHead
	Connectors *ConnectorAdmin
	Store      *Secrets
	Helper     *Helper
	Locked     func() bool // nil: never
	File       string      // the switch and the address. "": only in memory
	TokenFile  string      // in memory, for cloudflared. "": none
	Listen     string
	Version    string
	Now        func() time.Time
	// Client asks the public address. nil: a client that follows no redirect.
	Client *http.Client

	// For tests. 0: the constants below.
	reachTime, retryTime, closeTime time.Duration

	schemas *mcp.SchemaCache

	mu      sync.Mutex
	ctx     context.Context // of Run; nil: Run did not start
	loaded  bool
	st      remoteState
	srv     *http.Server
	addr    net.Addr
	opening bool
	fault   string    // why the door is not open, or why there is no connection
	seen    time.Time // the last good answer at the public address
	lost    time.Time // since when there is no answer (zero: there is one)
	turn    int       // the number of the last change of the switch
	check   remoteCheck
}

// remoteState is the state file. It has no secret: the key of the tunnel is in the secret
// store.
type remoteState struct {
	On   bool   `json:"on"`
	Host string `json:"host"` // the name of the public address
	// Tunnel tells that the containers of the tunnel are there, or can be there.
	Tunnel bool `json:"tunnel"`
}

// remoteCheck is a key that is good one time: the broker calls its own public address with
// it, and only this broker knows the answer.
type remoteCheck struct{ key, answer string }

const (
	RemoteScope     = "remote"
	RemoteTokenHead = "gcr_"
	remoteCheckHead = "gcx_"
	remotePath      = "/mcp"

	// remoteReach is how long the broker tries to reach its new public address.
	remoteReach = 90 * time.Second
	remoteRetry = 3 * time.Second
	// remoteEvery is the time between two looks at the public address.
	remoteEvery = time.Minute
	// remoteClose is the time between two tries to remove the tunnel.
	remoteClose = 10 * time.Second
	remoteHead  = 16 << 10 // bytes of the headers of a request
	remoteBody  = 4 << 20  // bytes of the body of a request
)

func (e *RemoteEntry) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *RemoteEntry) locked() bool { return e.Locked != nil && e.Locked() }

// load reads the file one time. With a file that is not readable, the entry is off. e.mu is
// held.
func (e *RemoteEntry) load() {
	if e.loaded {
		return
	}
	e.loaded = true
	if e.File == "" {
		return
	}
	b, err := os.ReadFile(e.File)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(b, &e.st)
	}
	if err != nil {
		e.st = remoteState{Tunnel: true} // remove a tunnel that can be there
		setAside(e.File, err, log.Printf)
	}
}

// save writes the file. e.mu is held.
func (e *RemoteEntry) save() error {
	if e.File == "" {
		return nil
	}
	b, err := json.Marshal(e.st)
	if err != nil {
		return err
	}
	return filestore.Write(e.File, b)
}

// keep is save for a caller that continues without the file. e.mu is held.
func (e *RemoteEntry) keep() {
	if err := e.save(); err != nil {
		log.Printf("remote entry: the state was not saved: %v", err)
	}
}

// Run opens the entry when the switch is on, and looks at the public address, until ctx ends.
func (e *RemoteEntry) Run(ctx context.Context) {
	e.mu.Lock()
	e.load()
	e.ctx = ctx
	e.apply()
	if !e.st.On && e.st.Tunnel {
		go e.removeTunnel(ctx, e.turn)
	}
	e.mu.Unlock()
	t := time.NewTicker(remoteEvery)
	defer t.Stop()
	for {
		e.look(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Refresh opens or closes the entry after a change of the secret store: it is closed while
// the store is locked, and when the key of the tunnel is gone.
func (e *RemoteEntry) Refresh() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx != nil {
		e.apply()
	}
}

// Shutdown ends the requests in progress at the stop of the broker. The state stays.
func (e *RemoteEntry) Shutdown(ctx context.Context) {
	e.mu.Lock()
	srv := e.srv
	e.srv = nil
	e.mu.Unlock()
	if srv != nil {
		_ = srv.Shutdown(ctx)
	}
}

// apply makes the listener and the file for cloudflared as the switch and the secret store
// say. e.mu is held.
func (e *RemoteEntry) apply() {
	e.load()
	token := ""
	if e.st.On && !e.locked() {
		token, _ = e.Store.Get(secretTunnelKey)
	}
	if token == "" {
		e.shut()
		return
	}
	if e.TokenFile != "" {
		if err := filestore.Write(e.TokenFile, []byte(token)); err != nil {
			log.Printf("remote entry: no key for the tunnel: %v", err)
			e.fault = "The broker cannot give the tunnel its key. Look at the log of the broker."
			e.shut()
			return
		}
	}
	if e.srv != nil {
		return
	}
	ln, err := net.Listen("tcp", e.Listen)
	if err != nil {
		log.Printf("remote entry: %v", err)
		e.fault = "The broker cannot open the remote entry. Look at the log of the broker."
		return
	}
	srv := &http.Server{Handler: e.handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: remoteHead}
	e.srv, e.addr = srv, ln.Addr()
	log.Printf("remote entry: open on %s", ln.Addr())
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("remote entry: %v", err)
		}
	}()
}

// shut closes the listener with all its connections, and takes the key of the tunnel away.
// e.mu is held.
func (e *RemoteEntry) shut() {
	if e.TokenFile != "" {
		if err := os.Remove(e.TokenFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("remote entry: the key of the tunnel is in memory still: %v", err)
		}
	}
	e.seen, e.lost = time.Time{}, time.Time{}
	if e.srv != nil {
		_ = e.srv.Close()
		e.srv = nil
		log.Printf("remote entry: closed")
	}
}

// Open turns the switch on. An empty address or key is the one from before. It returns
// when the setup helper has the work; the view tells how it goes on.
func (e *RemoteEntry) Open(address, tunnelKey string) error {
	host := ""
	if strings.TrimSpace(address) != "" {
		var err error
		if host, err = remoteHost(address); err != nil {
			return err
		}
	}
	token := ""
	if strings.TrimSpace(tunnelKey) != "" {
		var err error
		if token, err = tunnelToken(tunnelKey); err != nil {
			return err
		}
	}
	if e.locked() {
		return errBusy("The secret store is locked. Unlock Groundcrew first.")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	if e.ctx == nil {
		return errBusy("The broker starts. Try again.")
	}
	if e.opening {
		return errBusy("The remote entry opens now.")
	}
	if host == "" && e.st.Host == "" {
		return errBadInput("Give the public address of the tunnel, for example https://agents.example.com.")
	}
	if token == "" {
		if _, err := e.Store.Get(secretTunnelKey); err != nil {
			return errBadInput("Give the key of the tunnel. Cloudflare shows it when you make the tunnel.")
		}
	} else if err := e.Store.Set(secretTunnelKey, token); err != nil {
		return err
	}
	old := e.st
	if host != "" {
		e.st.Host = host
	}
	// The address stays also when the helper cannot start.
	if err := e.Helper.AskTunnel(true); err != nil {
		e.keep()
		return err
	}
	e.st.On, e.st.Tunnel = true, true
	if err := e.save(); err != nil {
		e.st = old
		return err
	}
	e.turn++
	e.opening, e.fault, e.seen, e.lost = true, "", time.Time{}, time.Time{}
	e.apply()
	log.Printf("remote entry: the owner opens it")
	go e.finishOpen(e.ctx, e.turn)
	return nil
}

// finishOpen waits for the tunnel, and then for an answer at the public address. With no
// answer, the door closes again.
func (e *RemoteEntry) finishOpen(ctx context.Context, turn int) {
	err := e.waitHelper(ctx)
	if err == nil {
		end := time.Now().Add(orTime(e.reachTime, remoteReach))
		for {
			if err = e.ask(ctx); err == nil || time.Now().After(end) || !e.same(turn) || !pause(ctx, orTime(e.retryTime, remoteRetry)) {
				break
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.turn != turn || ctx.Err() != nil {
		return // the owner changed the switch, or the broker stops
	}
	e.opening = false
	if err == nil {
		e.seen = e.now()
		log.Printf("remote entry: the public address answers")
		return
	}
	log.Printf("remote entry: it did not open: %v", err)
	e.fault, e.st.On = err.Error(), false
	e.keep()
	e.apply()
	go e.removeTunnel(ctx, turn)
}

// Close turns the switch off. The listener closes at once; the tunnel goes after that.
func (e *RemoteEntry) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	if !e.st.On {
		return nil
	}
	e.st.On, e.opening, e.fault = false, false, ""
	e.turn++
	e.apply()
	log.Printf("remote entry: the owner closed it")
	if e.ctx != nil {
		go e.removeTunnel(e.ctx, e.turn)
	}
	if err := e.save(); err != nil {
		return remoteFault("The remote entry is closed, but the broker cannot save this. A new start would open it again: %v", err)
	}
	return nil
}

// removeTunnel asks the setup helper to remove the containers, until they are gone or the
// owner opens the entry again. With no tunnel key in memory and no listener, a container
// that is there still gives nothing to anybody.
func (e *RemoteEntry) removeTunnel(ctx context.Context, turn int) {
	for e.same(turn) {
		err := e.Helper.AskTunnel(false)
		if err == nil {
			err = e.waitHelper(ctx)
		}
		if err == nil && ctx.Err() == nil {
			e.mu.Lock()
			if e.turn == turn {
				e.st.Tunnel = false
				e.keep()
			}
			e.mu.Unlock()
			return
		}
		if !pause(ctx, orTime(e.closeTime, remoteClose)) {
			return
		}
	}
}

func (e *RemoteEntry) same(turn int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.turn == turn
}

// waitHelper waits for the end of the job of the setup helper.
func (e *RemoteEntry) waitHelper(ctx context.Context) error {
	for {
		if ended, err := e.Helper.tunnelEnd(); ended {
			return err
		}
		if !pause(ctx, min(time.Second, orTime(e.retryTime, time.Second))) {
			return ctx.Err()
		}
	}
}

// pause waits for d. It is false when ctx ends before.
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// look asks the public address while the entry is open, for the page.
func (e *RemoteEntry) look(ctx context.Context) {
	e.mu.Lock()
	skip := e.srv == nil || e.opening
	turn := e.turn
	e.mu.Unlock()
	if skip {
		return
	}
	err := e.ask(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.turn != turn || e.srv == nil || ctx.Err() != nil {
		return
	}
	if err == nil {
		if !e.lost.IsZero() {
			log.Printf("remote entry: the public address answers again")
		}
		e.seen, e.lost, e.fault = e.now(), time.Time{}, ""
		return
	}
	if e.lost.IsZero() {
		e.lost = e.now()
		log.Printf("remote entry: no connection: %v", err)
	}
	e.fault = err.Error()
}

var remoteClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// ask calls the public address as a remote agent does, with a key that is good one time. So
// it sees if the address comes to this broker. The error says what the owner can correct.
func (e *RemoteEntry) ask(ctx context.Context) error {
	c := remoteCheck{key: remoteCheckHead + randomText(), answer: randomText()}
	e.mu.Lock()
	host := e.st.Host
	e.check = c
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		if e.check == c {
			e.check = remoteCheck{}
		}
		e.mu.Unlock()
	}()
	rq, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+remotePath, nil)
	if err != nil {
		return err
	}
	rq.Header.Set("Authorization", "Bearer "+c.key)
	rq.Header.Set("User-Agent", "groundcrew")
	client := e.Client
	if client == nil {
		client = remoteClient
	}
	resp, err := client.Do(rq)
	if err != nil {
		var dns *net.DNSError
		if errors.As(err, &dns) && dns.IsNotFound {
			return remoteFault("Nobody knows the address %s. In Cloudflare, add it to the routes of the tunnel, as a published application.", host)
		}
		return remoteFault("The address %s gives no answer.", host)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	switch {
	case resp.StatusCode == http.StatusOK && subtle.ConstantTimeCompare(b, []byte(c.answer)) == 1:
		return nil
	case resp.StatusCode == 530: // of Cloudflare: no program is connected to the tunnel
		return remoteFault("The tunnel of %s has no connection. The key is not correct, or it is the key of a different tunnel.", host)
	case resp.StatusCode == http.StatusBadGateway:
		return remoteFault("The tunnel works, but %s does not come to Groundcrew. In Cloudflare, the service of this address must be %s.", host, RemoteTarget)
	}
	return remoteFault("Something else answers at %s (HTTP %d). In Cloudflare, the service of this address must be %s, with no sign-in of its own.", host, resp.StatusCode, RemoteTarget)
}

// RemoteTarget is what the owner writes at Cloudflare as the service of the address: the
// relay of compose.tunnel.yml.
const RemoteTarget = "http://door:8094"

// remoteFault makes an error for the page.
func remoteFault(format string, args ...any) error { return errBusy(fmt.Sprintf(format, args...)) }

func randomText() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never gives an error
	return base64.RawURLEncoding.EncodeToString(b)
}

var remoteHostRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

// remoteHost gives the name in the public address: https://agents.example.com, also with no
// https:// and with /mcp at its end.
func remoteHost(address string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(address))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), remotePath)
	if len(s) > 253 || !remoteHostRe.MatchString(s) || strings.HasSuffix(s, ".localhost") {
		return "", errBadInput("The address is not correct. It must be a name on the internet, for example https://agents.example.com.")
	}
	return s, nil
}

// tunnelToken gives the key of a tunnel. Cloudflare shows it inside a command, so a person
// can paste the full command.
func tunnelToken(s string) (string, error) {
	bad := errBadInput("The tunnel key is not correct. Copy it from the page of the tunnel at Cloudflare: it is the long text that starts with eyJ.")
	if len(s) > 8192 {
		return "", bad
	}
	for _, w := range strings.Fields(s) {
		w = strings.Trim(w, `"'`)
		b, err := base64.StdEncoding.DecodeString(w)
		if err != nil {
			continue
		}
		var t struct {
			Account string `json:"a"`
			Tunnel  string `json:"t"`
			Secret  string `json:"s"`
		}
		if json.Unmarshal(b, &t) == nil && t.Account != "" && t.Tunnel != "" && t.Secret != "" {
			return w, nil
		}
	}
	return "", bad
}
