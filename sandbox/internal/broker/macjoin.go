package broker

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

// The join of a Mac: the owner adds a Mac in the portal and gets one command
// with a one-time code. The Mac gets the join script, the host agent and the
// install script from the TLS listener for the Macs, and changes the code for
// its token there.

// hostsCertLife is the life of the certificate that the broker makes. The Macs
// know its fingerprint, so a new certificate needs a new join of each Mac.
const hostsCertLife = 10 * 365 * 24 * time.Hour

// CertPins gives the two values that a Mac checks of a certificate (DER): the
// SHA-256 of the certificate in hex for the host agent, and the SHA-256 of its
// public key in base64 for curl. They are empty when der is not a certificate.
func CertPins(der []byte) (certSHA256Hex, spkiSHA256Base64 string) {
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return "", ""
	}
	cert, spki := sha256.Sum256(der), sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(cert[:]), base64.StdEncoding.EncodeToString(spki[:])
}

// loadHostsCert gives the certificate of the listener for the Macs. The files
// certFile and keyFile (scripts/add-mac.sh makes them) win when one of them is
// there. If not, the broker uses its own certificate, and makes it one time:
// in the secret store, or with no store in the folder dir.
func loadHostsCert(certFile, keyFile, dir string, store *Secrets) (tls.Certificate, error) {
	own, ownKey := filepath.Join(dir, "hosts_cert.pem"), filepath.Join(dir, "hosts_key.pem")
	there := func(file string) bool {
		if file == "" {
			return false
		}
		_, err := os.Stat(file)
		return !errors.Is(err, os.ErrNotExist)
	}
	inStore := func() ([]byte, bool) {
		b, err := store.Read(secretMachinesCert)
		return b, store != nil && !errors.Is(err, os.ErrNotExist)
	}
	if there(certFile) || there(keyFile) {
		if _, has := inStore(); has || store == nil && there(own) {
			log.Printf("host agents: the certificate %s is used, not the certificate of the broker: a Mac that joined with the other one must join again", certFile)
		}
		return tls.LoadX509KeyPair(certFile, keyFile)
	}
	if store != nil {
		pair, err := store.Read(secretMachinesCert)
		if errors.Is(err, secretstore.ErrLocked) {
			return tls.Certificate{}, err
		}
		if errors.Is(err, os.ErrNotExist) {
			certPEM, keyPEM, err := newHostsCert()
			if err != nil {
				return tls.Certificate{}, fmt.Errorf("make the certificate for the Macs: %w", err)
			}
			pair = append(certPEM, keyPEM...)
			if err := store.Write(secretMachinesCert, pair); err != nil {
				return tls.Certificate{}, fmt.Errorf("make the certificate for the Macs: %w", err)
			}
			log.Printf("host agents: made the certificate for the Macs, in the secret store")
		} else if err != nil {
			return tls.Certificate{}, errors.New("the certificate for the Macs in the secret store cannot be read")
		}
		c, err := tls.X509KeyPair(pair, pair)
		if err != nil {
			// The error could have parts of the key.
			return tls.Certificate{}, errors.New("the certificate for the Macs in the secret store cannot be read")
		}
		return c, nil
	}
	// The key is written first: a certificate that is there has its key.
	if !there(own) {
		certPEM, keyPEM, err := newHostsCert()
		if err == nil {
			// filestore.Write gives the mode 0600.
			err = filestore.Write(ownKey, keyPEM)
		}
		if err == nil {
			err = filestore.Write(own, certPEM)
		}
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("make the certificate for the Macs: %w", err)
		}
		log.Printf("host agents: made the certificate for the Macs: %s", own)
	}
	return tls.LoadX509KeyPair(own, ownKey)
}

// newHostsCert makes a certificate for the listener for the Macs and its key,
// each as PEM.
func newHostsCert() (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	c := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "groundcrew-broker"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(hostsCertLife),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), nil
}

const (
	joinCodeLife = 30 * time.Minute
	// joinCodeChars has no 0, 1, I, L and O: a person can read a code aloud.
	joinCodeChars = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	// After joinMaxFails bad codes in joinFailWindow, all open codes end. This
	// makes a search for a short code useless.
	joinMaxFails   = 10
	joinFailWindow = 10 * time.Minute
)

// JoinCodes are the codes that let a Mac join, one for each Mac. A code is good
// one time.
type JoinCodes struct {
	Now func() time.Time // nil: time.Now

	mu    sync.Mutex
	codes map[string]linkCode // by the name of the Mac
	fails []time.Time         // the bad codes of the last joinFailWindow

	// The log gets the first bad code and the first end of the codes in each
	// joinFailWindow: a stranger cannot fill it.
	quiet    time.Time // the end of the window with the last first bad code
	quietEnd bool      // the window has its line about the end
}

func (c *JoinCodes) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// New makes a code for the Mac name. It ends the code that this Mac had.
func (c *JoinCodes) New(name string) (code string, until time.Time) {
	b := make([]byte, 0, 9)
	for i := range 8 {
		if i == 4 {
			b = append(b, '-')
		}
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(joinCodeChars)))) // it never gives an error
		b = append(b, joinCodeChars[n.Int64()])
	}
	code = string(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.codes == nil {
		c.codes = map[string]linkCode{}
	}
	until = c.now().Add(joinCodeLife)
	c.codes[name] = linkCode{sum: sha256.Sum256(b), end: until}
	return code, until
}

// Use gives the name of the Mac of a good code, and ends the code. from is the
// address of the Mac, for the log.
func (c *JoinCodes) Use(code, from string) (name string, ok bool) {
	sum := sha256.Sum256([]byte(strings.ToUpper(strings.TrimSpace(code))))
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for n, k := range c.codes {
		if k.sum == sum && now.Before(k.end) {
			delete(c.codes, n)
			return n, true
		}
	}
	kept := c.fails[:0]
	for _, t := range c.fails {
		if t.After(now.Add(-joinFailWindow)) {
			kept = append(kept, t)
		}
	}
	c.fails = append(kept, now)
	if !now.Before(c.quiet) {
		log.Printf("host agents: a join with a bad code was refused (%s). The log has only the first one in %s", from, joinFailWindow)
		c.quiet, c.quietEnd = now.Add(joinFailWindow), false
	}
	if len(c.fails) >= joinMaxFails {
		if len(c.codes) > 0 && !c.quietEnd {
			log.Printf("host agents: %d bad join codes in %s: all open join codes end", joinMaxFails, joinFailWindow)
			c.quietEnd = true
		}
		c.codes, c.fails = nil, nil
	}
	return "", false
}

// End ends the code of the Mac name.
func (c *JoinCodes) End(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.codes, name)
}

// Until gives the end of the code that the Mac name can use now (nil: there is
// none).
func (c *JoinCodes) Until(name string) *time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	k, ok := c.codes[name]
	if !ok || !c.now().Before(k.end) {
		return nil
	}
	end := k.end.UTC()
	return &end
}

// Open reports if there is a code that a Mac can use now.
func (c *JoinCodes) Open() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range c.codes {
		if c.now().Before(k.end) {
			return true
		}
	}
	return false
}

// portLimits are the limits for a connection to the port for the Macs. They end
// at the upgrade of a request with a good token: a host agent has none of them.
type portLimits struct {
	header time.Duration // the TLS handshake, and then the headers
	read   time.Duration // the full request
	write  time.Duration // the answer; the longest one is the program gc-host
	shut   time.Duration // the answers in progress, after the port closes
	// strangers is the number of connections with no token. One more ends the
	// oldest one, so a Mac can always connect.
	strangers int
}

var macPortLimits = portLimits{header: 10 * time.Second, read: 20 * time.Second, write: 10 * time.Minute, shut: 10 * time.Second, strangers: 128}

// strangerListener keeps the number of connections with no token below max.
type strangerListener struct {
	net.Listener
	max int

	mu    sync.Mutex
	open  []*strangerConn // the oldest one first
	quiet time.Time       // no log line about the limit before this time
}

type strangerConn struct {
	net.Conn
	l *strangerListener
}

func (l *strangerListener) Accept() (net.Conn, error) {
	nc, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	c := &strangerConn{nc, l}
	l.mu.Lock()
	l.open = append(l.open, c)
	var oldest *strangerConn
	if len(l.open) > l.max {
		oldest = l.open[0]
		if now := time.Now(); !now.Before(l.quiet) {
			log.Printf("host agents: more than %d connections with no token: the oldest ones end. The log has only the first time in %s", l.max, joinFailWindow)
			l.quiet = now.Add(joinFailWindow)
		}
	}
	l.mu.Unlock()
	if oldest != nil {
		oldest.Close()
	}
	return c, nil
}

// known takes a connection out of the count.
func (c *strangerConn) known() {
	c.l.mu.Lock()
	defer c.l.mu.Unlock()
	if i := slices.Index(c.l.open, c); i >= 0 {
		c.l.open = slices.Delete(c.l.open, i, i+1)
	}
}

func (c *strangerConn) Close() error {
	c.known()
	return c.Conn.Close()
}

// MacJoin has the TLS listener for the Macs and the routes of the join. The
// listener is open only while a Mac can connect or a join code is open.
type MacJoin struct {
	Macs *MacService
	// Listen is the address of the listener ("": the port is off).
	Listen string
	// Port is the port that the Docker host publishes for the listener.
	Port int
	// CertFile and KeyFile are the certificate of scripts/add-mac.sh. The
	// certificate of the broker is in Secrets, or with no Secrets in CertDir
	// (loadHostsCert).
	CertFile, KeyFile, CertDir string
	Secrets                    *Secrets
	// Files is the folder with join.sh, install-host-agent.sh and gc-host.
	Files string
	// Addresses gives the LAN addresses of the Docker host (nil: not known).
	Addresses func() []string
	Now       func() time.Time // for the codes; nil: time.Now
	Every     time.Duration    // between two looks for a code that ended; 0: 10 s

	codes  JoinCodes
	asks   macAsks
	limits portLimits // the zero value: macPortLimits

	mu     sync.Mutex
	cert   *tls.Certificate
	ln     net.Listener // nil: the port is closed
	srv    *http.Server
	ended  bool   // the broker stops
	logged string // the last fault in the log
}

// Start opens the listener when it is necessary now, and keeps it so until ctx
// ends.
func (j *MacJoin) Start(ctx context.Context) {
	j.codes.Now, j.asks.now = j.Now, j.Now
	j.Macs.Link.Routes = j.macRoutes
	_ = j.update()
	every := j.Every
	if every == 0 {
		every = 10 * time.Second
	}
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				j.mu.Lock()
				defer j.mu.Unlock()
				j.ended = true
				j.Macs.Link.Close()
				if j.srv != nil {
					_ = j.srv.Close()
					j.ln, j.srv = nil, nil
				}
				return
			case <-t.C:
				_ = j.update()
			}
		}
	}()
}

// addr gives the address of the open listener ("": it is closed).
func (j *MacJoin) addr() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.ln == nil {
		return ""
	}
	return j.ln.Addr().String()
}

// update opens or closes the listener. A fault goes to the log one time, and
// the next look tries again.
func (j *MacJoin) update() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	want := !j.ended && (j.Macs.CanConnect() || j.codes.Open())
	if want == (j.ln != nil) {
		return nil
	}
	if !want {
		log.Printf("host agents: no Mac and no join code: %s is closed", j.Listen)
		ln, srv := j.ln, j.srv
		j.ln, j.srv = nil, nil
		ln.Close()
		shut := cmp.Or(j.limits, macPortLimits).shut
		go func() { // the answers in progress go out, and then all connections end
			ctx, cancel := context.WithTimeout(context.Background(), shut)
			defer cancel()
			if srv.Shutdown(ctx) != nil {
				_ = srv.Close()
			}
		}()
		return nil
	}
	err := j.open()
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text != "" && text != j.logged && !errors.Is(err, secretstore.ErrLocked) {
		log.Printf("host agents: the Macs cannot connect: %v", err)
	}
	j.logged = text
	return err
}

// Refresh checks whether the TLS listener for Macs should open now (for example
// right after the secret store unlocks).
func (j *MacJoin) Refresh() {
	if j == nil {
		return
	}
	_ = j.update()
}

// ResetCert forgets the cached TLS certificate in memory (used after emptying
// the secret store).
func (j *MacJoin) ResetCert() {
	if j == nil {
		return
	}
	j.mu.Lock()
	j.cert = nil
	j.mu.Unlock()
	_ = j.update()
}

// open opens the listener. j.mu is held.
func (j *MacJoin) open() error {
	c, err := j.certificate()
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", j.Listen)
	if err != nil {
		return err
	}
	lim := cmp.Or(j.limits, macPortLimits)
	srv := &http.Server{Handler: j.Macs.Link.Handler(), ReadHeaderTimeout: lim.header, ReadTimeout: lim.read, WriteTimeout: lim.write,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*c}},
		// The host link takes a connection over only after it checked the token.
		// This also ends the time limits of the connection.
		ConnState: func(c net.Conn, state http.ConnState) {
			if t, ok := c.(*tls.Conn); ok && state == http.StateHijacked {
				t.NetConn().(*strangerConn).known()
			}
		}}
	// One request for each connection. HTTP/2 has many, and its own time limits.
	srv.Protocols = new(http.Protocols)
	srv.Protocols.SetHTTP1(true)
	srv.SetKeepAlivesEnabled(false)
	j.ln, j.srv = ln, srv
	go func() {
		err := srv.ServeTLS(&strangerListener{Listener: ln, max: lim.strangers}, "", "")
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.srv == srv { // the broker did not close it
			log.Printf("host agents: %v", err)
			j.ln, j.srv = nil, nil
		}
	}()
	log.Printf("host agents on %s (TLS)", j.Listen)
	return nil
}

// certificate gives the certificate of the listener. It is read one time. j.mu
// is held.
func (j *MacJoin) certificate() (*tls.Certificate, error) {
	if j.Listen == "" {
		return nil, errBusy("The port for the Macs is off: --hosts-listen (GC_HOSTS_LISTEN) is not set.")
	}
	if j.cert == nil {
		c, err := loadHostsCert(j.CertFile, j.KeyFile, j.CertDir, j.Secrets)
		if err != nil {
			return nil, err
		}
		j.cert = &c
	}
	return j.cert, nil
}

// pins gives the values that a Mac checks of the certificate (CertPins).
func (j *MacJoin) pins() (cert, spki string, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	c, err := j.certificate()
	if err != nil {
		return "", "", err
	}
	cert, spki = CertPins(c.Certificate[0])
	return cert, spki, nil
}

// MacCommand is the join command of one Mac. The code in it is not kept, so the
// page gets it only one time.
type MacCommand struct {
	Name    string    `json:"name"`
	Address string    `json:"address"`
	Command string    `json:"command"`
	Until   time.Time `json:"until"` // the end of the code
}

// address gives the address for the join command: the given one, or the first
// address of the Docker host.
func (j *MacJoin) address(given string) (string, error) {
	given = strings.TrimSpace(given)
	if given == "" && j.Addresses != nil {
		if l := j.Addresses(); len(l) > 0 {
			given = l[0]
		}
	}
	if !macAddressRe.MatchString(given) {
		return "", errBadInput("Give the address of the Docker host as the Mac sees it: a name or an IPv4 address, with no port.")
	}
	return given, nil
}

func errNoAgent(system string) error {
	return errBadInput(says(system, "Select at least one agent that can send macOS jobs."))
}

// agentNames gives the names that a person selected.
func agentNames(agents []string) []string {
	var names []string
	for _, a := range agents {
		if a = strings.TrimSpace(a); a != "" {
			names = append(names, a)
		}
	}
	return names
}

// Add adds a Mac, or a Linux machine (system is osLinux), and makes its first
// join command.
func (j *MacJoin) Add(system, name string, agents []string, address string) (MacCommand, error) {
	names := agentNames(agents)
	if len(names) == 0 {
		return MacCommand{}, errNoAgent(system)
	}
	address, err := j.address(address)
	if err != nil {
		return MacCommand{}, err
	}
	// Before the entry is made: a fault here leaves no entry.
	if _, _, err := j.pins(); err != nil {
		return MacCommand{}, err
	}
	if err := j.Macs.Add(MacSettings{Name: name, OS: system, Agents: names, Address: address}); err != nil {
		return MacCommand{}, err
	}
	log.Printf("%s: added in the portal", name)
	return j.command(system, name, address)
}

// NewCode makes a new join command for a Mac of the list. An empty address keeps
// the one of the entry.
func (j *MacJoin) NewCode(name, address string) (MacCommand, error) {
	m, ok := j.Macs.Store.get(name)
	if !ok {
		if _, env := j.Macs.env(name); env {
			return MacCommand{}, errBadInput("The Mac " + name + " comes from GC_MACOS_HOSTS in .env. Add it in the portal first; its values of .env stay.")
		}
		return MacCommand{}, errNoMac(name)
	}
	if address == "" {
		address = m.Address
	}
	address, err := j.address(address)
	if err != nil {
		return MacCommand{}, err
	}
	if address != m.Address {
		if err := j.Macs.SetAddress(name, address); err != nil {
			return MacCommand{}, err
		}
	}
	return j.command(m.OS, name, address)
}

func (j *MacJoin) command(system, name, address string) (MacCommand, error) {
	_, pin, err := j.pins()
	if err != nil {
		return MacCommand{}, err
	}
	code, until := j.codes.New(name)
	if err := j.update(); err != nil {
		j.codes.End(name)
		return MacCommand{}, err
	}
	// -k stops the check of the name and of the authority: the certificate is
	// the broker's own. curl still checks the pin of the public key. -q and
	// --noproxy: a .curlrc and a proxy of the person are not for the LAN (join.sh
	// does the same).
	script := "join.sh"
	if system == osLinux {
		script = "join-linux.sh"
	}
	return MacCommand{Name: name, Address: address, Until: until.UTC(),
		Command: fmt.Sprintf("curl -q --noproxy '*' -fsSk --pinnedpubkey 'sha256//%s' https://%s:%d/%s | bash -s -- %s", pin, address, j.Port, script, code)}, nil
}

// Remove takes a Mac out of the list and ends its join code.
func (j *MacJoin) Remove(name string) error {
	if err := j.Macs.Remove(name); err != nil {
		return err
	}
	j.codes.End(name)
	j.asks.end(name)
	return j.update()
}

// errNoMac says that the list has no Mac with this name.
type errNoMac string

func (e errNoMac) Error() string {
	return "The list of the machines has no " + string(e) + ". Add it in the portal first."
}

// routes adds the routes of the page. No log line has a code.
func (j *MacJoin) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	type body struct {
		Name    string   `json:"name"`
		OS      string   `json:"os"`
		Agents  []string `json:"agents"`
		Address string   `json:"address"`
	}
	command := func(f func(r *http.Request, in body) (MacCommand, error)) http.HandlerFunc {
		return auth(func(w http.ResponseWriter, r *http.Request) {
			var in body
			// NewCode can have no body.
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil && err != io.EOF {
				adminFail(w, http.StatusBadRequest, "bad request body")
				return
			}
			c, err := f(r, in)
			if err != nil {
				macFail(w, r, err)
				return
			}
			adminReply(w, http.StatusOK, c)
		})
	}
	mux.HandleFunc("POST /api/macs", command(func(_ *http.Request, in body) (MacCommand, error) {
		return j.Add(in.OS, in.Name, in.Agents, in.Address)
	}))
	mux.HandleFunc("POST /api/macs/{name}/code", command(func(r *http.Request, in body) (MacCommand, error) {
		return j.NewCode(r.PathValue("name"), in.Address)
	}))
	mux.HandleFunc("POST /api/macs/{name}/allow/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		if err := j.Allow(r.PathValue("name"), r.PathValue("id")); err != nil {
			macFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/macs/{name}", auth(func(w http.ResponseWriter, r *http.Request) {
		if err := j.Remove(r.PathValue("name")); err != nil {
			macFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

func macFail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		bad  errBadInput
		busy errBusy
		none errNoMac
	)
	status := http.StatusInternalServerError
	switch {
	case errors.As(err, &bad):
		status = http.StatusBadRequest
	case errors.As(err, &busy):
		status = http.StatusConflict
	case errors.As(err, &none), errors.Is(err, errNone):
		status = http.StatusNotFound
	default:
		log.Printf("broker page: %s: %v", r.URL.Path, err)
	}
	adminFail(w, status, err.Error())
}

// The address that a Mac used, from the Host header of its request.
var joinHostRe = regexp.MustCompile(`^([A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?)(?::([0-9]{1,5}))?$`)

var (
	joinPinRe  = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)
	joinCertRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// joinWrongSystem: the code is for a computer with a different system.
const joinWrongSystem = "This join code is for a different type of computer. In the portal, add this computer to the correct list. Then run its join command."

const joinRefused = "This join code is wrong, was used, is too old, or ended after too many bad codes. Make a new one in the portal."

// macRoutes adds the routes that a Mac uses before it has a token. The files
// have no secret.
func (j *MacJoin) macRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /join.sh", j.serveScript("join.sh"))
	mux.HandleFunc("GET /join-linux.sh", j.serveScript("join-linux.sh"))
	file := func(name, kind string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", kind)
			http.ServeFile(w, r, filepath.Join(j.Files, name))
		}
	}
	mux.HandleFunc("GET /v1/join/gc-host", file("gc-host", "application/octet-stream"))
	for _, arch := range []string{"amd64", "arm64"} {
		mux.HandleFunc("GET /v1/join/gc-host-linux-"+arch, file("gc-host-linux-"+arch, "application/octet-stream"))
	}
	mux.HandleFunc("GET /v1/join/install.sh", file("install-host-agent.sh", "text/plain; charset=utf-8"))
	mux.HandleFunc("POST /v1/join", j.serveJoin)
	mux.HandleFunc("POST "+hostlink.AskPath, j.serveAsk)
}

// serveScript gives a join script with the address that the Mac used for this
// request and the pins of the certificate.
func (j *MacJoin) serveScript(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { j.script(w, r, name) }
}

func (j *MacJoin) script(w http.ResponseWriter, r *http.Request, name string) {
	host := joinHostRe.FindStringSubmatch(r.Host)
	if host == nil {
		http.Error(w, "bad address", http.StatusBadRequest)
		return
	}
	address := net.JoinHostPort(host[1], cmp.Or(host[2], "443"))
	cert, pin, err := j.pins()
	b, rerr := os.ReadFile(filepath.Join(j.Files, name))
	if err = errors.Join(err, rerr); err == nil && (!joinPinRe.MatchString(pin) || !joinCertRe.MatchString(cert)) {
		err = errors.New("the certificate has no good fingerprint")
	}
	if err != nil {
		log.Printf("host agents: %s: %v", name, err)
		http.Error(w, "the broker has no join script", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = strings.NewReplacer("__ADDRESS__", address, "__PIN__", pin, "__CERT__", cert).WriteString(w, string(b))
}

// serveJoin changes a join code for the token of the Mac.
func (j *MacJoin) serveJoin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in struct {
		Code string `json:"code"`
		OS   string `json:"os"` // the join script of a Mac sends none
		// Ask is the SHA-256 in hex of the key for hostlink.AskPath (Linux).
		Ask string `json:"ask"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) // a bad body has no good code
	name, ok := j.codes.Use(in.Code, r.RemoteAddr)
	if !ok {
		adminFail(w, http.StatusForbidden, joinRefused)
		return
	}
	if m, _ := j.Macs.Store.get(name); m.OS != in.OS {
		adminFail(w, http.StatusConflict, joinWrongSystem)
		return
	}
	cert, _, err := j.pins()
	var token string
	if err == nil && in.Ask != "" {
		err = j.Macs.setAsk(name, in.Ask)
	}
	if err == nil {
		token, err = j.Macs.Join(name)
	}
	if err != nil {
		log.Printf("Mac %s: the join failed: %v", name, err)
		adminFail(w, http.StatusInternalServerError, "The broker could not save the Mac. Look at its log, then make a new code in the portal.")
		return
	}
	_ = j.update() // the code ended: from now on, the Mac keeps the port open
	log.Printf("Mac %s: joined (%s)", name, r.RemoteAddr)
	adminReply(w, http.StatusOK, map[string]string{"name": name, "token": token, "cert_sha256": cert})
}
