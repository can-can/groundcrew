package broker

// The sign-in of an agent program from the broker page. The official program
// does the sign-in: the broker starts the sign-in command of the program
// (`claude setup-token`, `codex login --device-auth`, `grok login
// --device-auth`) in a sign-in sandbox, shows the link and the code that the
// program prints, and keeps the result in the login store. The broker has no
// OAuth code for a model provider here. No token goes to a log or to the page.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/envpolicy"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// signInTime is how long a sign-in stays open. A device code of OpenAI is
// good for the same time.
const signInTime = 15 * time.Minute

// claudeTokenFile is the Claude token from a page sign-in, in the login store
// of a broker before the secret store.
const claudeTokenFile = "claude.token"

// signInProgram is the sign-in command of one program.
type signInProgram struct {
	Command string
	// TTY: the command needs a terminal. The owner then gets a code from
	// the service and the broker types it into the program.
	TTY bool
	// LinkHosts are the hosts that the sign-in link can have. The page shows
	// no other link.
	LinkHosts []string
	// Menu is a text of a first menu of the program. When the program shows
	// it, the broker sends the Enter key one time (the first choice).
	Menu string
	// File: after the code, the program writes its login file and stays
	// open. The broker waits for the file and puts it in the login store.
	File bool
}

var signInPrograms = map[string]signInProgram{
	// The terminal is wide, so the program prints the token on one line.
	wire.ProgramClaude: {Command: "stty cols 500 rows 50 2>/dev/null; exec claude setup-token", TTY: true, LinkHosts: []string{"claude.com", "claude.ai"}},
	wire.ProgramCodex:  {Command: "exec codex login --device-auth", LinkHosts: []string{"auth.openai.com"}},
	wire.ProgramGrok:   {Command: "exec grok login --device-auth", LinkHosts: []string{"accounts.x.ai", "auth.x.ai"}},
	// Antigravity has no sign-in command: the program itself asks for the
	// sign-in when it starts with no login. The terminal is wide, so the link
	// is on one line.
	wire.ProgramAgy: {Command: "stty cols 4000 rows 50 2>/dev/null; exec agy", TTY: true, LinkHosts: []string{"accounts.google.com"}, Menu: "Select login method", File: true},
}

// quietCommand gives the shell command with the telemetry-off values.
func quietCommand(command string) string {
	names := make([]string, 0, len(envpolicy.TelemetryOff))
	for k := range envpolicy.TelemetryOff {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, k := range names {
		b.WriteString("export " + k + "=" + shellQuote(envpolicy.TelemetryOff[k]) + "; ")
	}
	return b.String() + command
}

// signIn is one open sign-in. The SignInService lock guards the fields below
// prog.
type signIn struct {
	prog   string
	cancel context.CancelFunc
	done   chan struct{} // closed when the sign-in ended and its sandbox is deleted

	sandbox   string      // ID of the sign-in sandbox ("" before the create)
	conn      *lockedConn // the program (nil before it started)
	link      string      // where the owner signs in
	code      string      // device sign-in: the code that the owner types at the service
	codeSent  bool        // the broker typed a code into the program
	menuSent  bool        // the broker sent the Enter key for the first menu
	fileOK    bool        // the login file of the program is in the login store
	cancelled bool        // the owner cancelled it: no result to show
}

// SignInService keeps the open sign-ins and the last error of each program.
type SignInService struct {
	M       *Manager      // makes and deletes the sign-in sandboxes
	PageURL string        // the broker page on this computer, e.g. http://localhost:3200
	Logins  *LoginService // for Codex and Grok; nil: those programs cannot sign in
	// SignedIn is optional. It runs after each good sign-in.
	SignedIn func(prog string)

	Timeout time.Duration // 0: signInTime
	HTTP    *http.Client  // for execd; nil: a default client

	filePause  time.Duration // test hook; default 2 seconds
	startPause time.Duration // tests: the time between two tries to start the program
	typePause  time.Duration // tests: the time between the code and the Enter key

	// boxMu makes "create a sign-in sandbox and record its ID" one unit, so
	// the sweep never deletes the sandbox of a sign-in that starts.
	boxMu sync.Mutex

	mu   sync.Mutex
	open map[string]*signIn // by program
	errs map[string]string  // last sign-in error by program
}

// Can says if the page can sign in to prog.
func (s *SignInService) Can(prog string) bool {
	if s == nil || s.M == nil {
		return false
	}
	if _, ok := signInPrograms[prog]; !ok {
		return false
	}
	if prog == wire.ProgramCodex || prog == wire.ProgramGrok {
		return s.Logins != nil && s.Logins.Manages(prog)
	}
	return true
}

// UsesDevice says if the sign-in of prog needs no return to the broker page.
// That is so for each program, thus the sign-in works from each computer
// that shows the page.
func (s *SignInService) UsesDevice(prog string) bool { return s.Can(prog) }

// Status gives if a sign-in of prog is open and the last error.
func (s *SignInService) Status(prog string) (open bool, errText string) {
	if s == nil {
		return false, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[prog] != nil, s.errs[prog]
}

// DeviceCode gives the link where the owner signs in and, for a device
// sign-in (Codex, Grok), the code that the owner types there. Both are empty
// until the program printed them.
func (s *SignInService) DeviceCode(prog string) (code, link string) {
	if s == nil {
		return "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.open[prog]
	if in == nil {
		return "", ""
	}
	return in.code, in.link
}

// WantsCode says if the open sign-in of prog waits for a code that the owner
// gets from the service (Claude). SendCode gives it to the program.
func (s *SignInService) WantsCode(prog string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.open[prog]
	return in != nil && signInPrograms[prog].TTY && in.link != "" && in.conn != nil
}

// Begin opens a sign-in of prog: it starts the sign-in program in a new
// sign-in sandbox, in the background. The link (and the code) come with
// DeviceCode when the program printed them. A Begin while a sign-in of the
// same program is open does nothing: that sign-in continues.
func (s *SignInService) Begin(prog string) error {
	if !s.Can(prog) {
		return errNone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open, s.errs = map[string]*signIn{}, map[string]string{}
	}
	if s.open[prog] != nil {
		return nil
	}
	if err := s.M.ready(prog); err != nil {
		return err
	}
	life := s.Timeout
	if life <= 0 {
		life = signInTime
	}
	ctx, cancel := context.WithTimeout(context.Background(), life)
	in := &signIn{prog: prog, cancel: cancel, done: make(chan struct{})}
	s.open[prog] = in
	delete(s.errs, prog)
	go s.run(ctx, in)
	return nil
}

// Cancel ends the open sign-in of prog and waits until its sandbox is
// deleted (or ctx ends).
func (s *SignInService) Cancel(ctx context.Context, prog string) {
	s.mu.Lock()
	in := s.open[prog]
	if in != nil {
		in.cancelled = true
		in.cancel()
	}
	s.mu.Unlock()
	if in == nil {
		return
	}
	select {
	case <-in.done:
	case <-ctx.Done():
	}
}

// Stop ends all open sign-ins and waits until their sandboxes are deleted
// (or ctx ends). The broker calls it when it stops.
func (s *SignInService) Stop(ctx context.Context) {
	if s == nil {
		return
	}
	s.mu.Lock()
	progs := make([]string, 0, len(s.open))
	for p := range s.open {
		progs = append(progs, p)
	}
	s.mu.Unlock()
	for _, p := range progs {
		s.Cancel(ctx, p)
	}
}

var (
	errNoCodeWanted = errors.New("no sign-in waits for a code")
	errBadCode      = errors.New("the code must be one line of 1 to 2000 letters, digits and signs, with no space")
)

// SendCode types the code that the owner got from the service into the
// sign-in program of prog, then the Enter key. The code is never logged.
func (s *SignInService) SendCode(prog, code string) error {
	code = strings.TrimSpace(code)
	if len(code) == 0 || len(code) > 2000 {
		return errBadCode
	}
	for i := 0; i < len(code); i++ {
		// Printable ASCII only: no control code can go to the terminal.
		if code[i] <= ' ' || code[i] > '~' {
			return errBadCode
		}
	}
	if !s.WantsCode(prog) {
		return errNoCodeWanted
	}
	s.mu.Lock()
	in := s.open[prog]
	var conn *lockedConn
	if in != nil {
		conn = in.conn
	}
	s.mu.Unlock()
	if conn == nil {
		return errNoCodeWanted
	}
	if err := conn.write(ws.BinaryMessage, append([]byte{wire.Stdin}, code...)); err != nil {
		return errors.New("the sign-in program did not take the code")
	}
	// The program reads the code as a paste. The Enter key comes after it,
	// so it is not a part of the paste.
	pause := s.typePause
	if pause <= 0 {
		pause = 300 * time.Millisecond
	}
	time.Sleep(pause)
	// Set the mark before the Enter key: the program can end directly after
	// it, and the end must know that a code was sent.
	s.mu.Lock()
	in.codeSent = true
	s.mu.Unlock()
	if err := conn.write(ws.BinaryMessage, []byte{wire.Stdin, '\r'}); err != nil {
		return errors.New("the sign-in program did not take the code")
	}
	log.Printf("sign-in %s: the owner sent a code", prog)
	if signInPrograms[prog].File {
		go s.waitLoginFile(in, conn)
	}
	return nil
}

// run does one sign-in and records its result.
func (s *SignInService) run(ctx context.Context, in *signIn) {
	err := s.session(ctx, in)
	in.cancel()
	s.mu.Lock()
	if s.open[in.prog] == in {
		delete(s.open, in.prog)
	}
	cancelled := in.cancelled
	if err != nil && !cancelled {
		s.errs[in.prog] = err.Error()
	}
	s.mu.Unlock()
	switch {
	case cancelled:
		log.Printf("sign-in %s: cancelled", in.prog)
	case err != nil:
		log.Printf("sign-in %s: %v", in.prog, err)
	default:
		log.Printf("sign-in %s: the owner signed in", in.prog)
		if s.SignedIn != nil {
			s.SignedIn(in.prog)
		}
	}
	close(in.done)
}

// signInStartTime bounds the create of the sign-in sandbox. The create does
// not stop half-way when the owner cancels: a cut-off create can leave a
// sandbox that the broker does not know.
const signInStartTime = 2 * time.Minute

// session makes the sign-in sandbox, runs the program in it, keeps the
// result and deletes the sandbox. It returns nil only when the login is in
// the store.
func (s *SignInService) session(ctx context.Context, in *signIn) error {
	p := signInPrograms[in.prog]
	s.boxMu.Lock()
	cctx, ccancel := context.WithTimeout(context.Background(), signInStartTime)
	id, err := s.M.createSignInSandbox(cctx, in.prog)
	ccancel()
	if err == nil {
		s.mu.Lock()
		in.sandbox = id
		s.mu.Unlock()
	}
	s.boxMu.Unlock()
	if err != nil {
		return fmt.Errorf("the sign-in sandbox did not start: %w", err)
	}
	defer s.M.deleteSignInSandbox(id)
	log.Printf("sign-in %s: started in the sign-in sandbox %s", in.prog, id)

	ec, err := s.M.startSession(ctx, s.HTTP, id, quietCommand(loginBoxCommand(in.prog, p.Command)), p.TTY, s.startPause)
	if err != nil {
		if e := signInEnd(ctx); e != nil {
			return e
		}
		return fmt.Errorf("the sign-in program did not start: %w", err)
	}
	conn := &lockedConn{Conn: ec}
	defer conn.Close()
	s.mu.Lock()
	in.conn = conn
	s.mu.Unlock()
	// A cancel or the time limit closes the connection; the read below then
	// ends. The delete of the sandbox stops the program.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	out := &signInOutput{prog: in.prog, hosts: p.LinkHosts}
	for {
		mt, b, err := conn.ReadMessage()
		if err != nil {
			s.mu.Lock()
			fileOK := in.fileOK
			s.mu.Unlock()
			if fileOK {
				return nil
			}
			if e := signInEnd(ctx); e != nil {
				return e
			}
			return errors.New("the connection to the sign-in program closed")
		}
		switch mt {
		case ws.BinaryMessage:
			var chunk []byte
			switch {
			case len(b) > 1 && (b[0] == wire.Stdout || b[0] == wire.Stderr):
				chunk = b[1:]
			case len(b) > 9 && b[0] == wire.Replay:
				chunk = b[9:]
			}
			if len(chunk) == 0 {
				continue
			}
			out.add(chunk)
			s.mu.Lock()
			in.link, in.code = out.link, out.code
			menu := p.Menu != "" && !in.menuSent && strings.Contains(plainText(out.raw), p.Menu)
			if menu {
				in.menuSent = true
			}
			s.mu.Unlock()
			if menu {
				_ = conn.write(ws.BinaryMessage, []byte{wire.Stdin, '\r'})
			}
			if p.TTY && !p.File {
				if tok := out.token(); tok != "" {
					if err := s.M.Store.Write(signInSecret(wire.ProgramClaude), []byte(tok+"\n")); err != nil {
						return fmt.Errorf("the token was not saved: %w", err)
					}
					return nil
				}
				// The program waits for a new try. A new try needs a new
				// link, so the sign-in ends here.
				if why := out.refused(); why != "" {
					return fmt.Errorf("the service did not accept the code: %s", why)
				}
			}
		case ws.TextMessage:
			var f wire.TextFrame
			if json.Unmarshal(b, &f) != nil || f.Type != "exit" {
				continue
			}
			code := -1
			if f.ExitCode != nil {
				code = *f.ExitCode
			}
			return s.ended(in, id, out, code)
		}
	}
}

// waitLoginFile waits until the sign-in program wrote its login file, puts
// the file in the login store and closes the connection (the program stays
// open by itself). It stops when the sign-in ends.
func (s *SignInService) waitLoginFile(in *signIn, conn *lockedConn) {
	pause := s.filePause
	if pause <= 0 {
		pause = 2 * time.Second
	}
	spec := loginSpecs[in.prog]
	for {
		select {
		case <-in.done:
			return
		case <-time.After(pause):
		}
		s.mu.Lock()
		id := in.sandbox
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		login, err := s.M.downloadLogin(ctx, id, spec)
		cancel()
		if err != nil || len(bytes.TrimSpace(login)) == 0 || !json.Valid(login) {
			continue
		}
		if err := s.M.Store.Write(signInSecret(in.prog), login); err != nil {
			log.Printf("sign-in %s: the login was not saved: %v", in.prog, err)
			continue
		}
		s.mu.Lock()
		in.fileOK = true
		s.mu.Unlock()
		conn.Close()
		return
	}
}

// signInEnd gives the error text of a sign-in whose context ended, or nil.
func signInEnd(ctx context.Context) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return errors.New("the sign-in took more than 15 minutes")
	case ctx.Err() != nil:
		return errors.New("the sign-in was cancelled")
	}
	return nil
}

// ended handles the end of the sign-in program with the exit code.
func (s *SignInService) ended(in *signIn, sandboxID string, out *signInOutput, exit int) error {
	p := signInPrograms[in.prog]
	if p.TTY {
		// The token comes before the end; with no token there is no login.
		s.mu.Lock()
		sent := in.codeSent
		s.mu.Unlock()
		if sent {
			return errors.New("the program gave no token; the service did not accept the code")
		}
		return fmt.Errorf("the program ended with no token (exit code %d)", exit)
	}
	if exit != 0 {
		text := fmt.Sprintf("the program ended with exit code %d", exit)
		if tail := out.tail(); tail != "" {
			text += ": " + tail
		}
		return errors.New(text)
	}
	spec := loginSpecs[in.prog]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	login, err := s.M.downloadLogin(ctx, sandboxID, spec)
	if err != nil {
		return fmt.Errorf("the login file of the program was not read: %w", err)
	}
	if err := s.Logins.Install(in.prog, login); err != nil {
		return fmt.Errorf("the login was not saved: %w", err)
	}
	return nil
}

// Run deletes, each interval until ctx ends, the sign-in sandboxes that
// belong to no open sign-in (a delete that failed at the end of a sign-in).
func (s *SignInService) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep(ctx)
		}
	}
}

// Sweep deletes the sign-in sandboxes that belong to no open sign-in.
func (s *SignInService) Sweep(ctx context.Context) {
	s.boxMu.Lock()
	defer s.boxMu.Unlock()
	s.mu.Lock()
	keep := map[string]bool{}
	for _, in := range s.open {
		keep[in.sandbox] = true
	}
	s.mu.Unlock()
	if err := s.M.DeleteSignInSandboxes(ctx, func(id string) bool { return keep[id] }); err != nil {
		log.Printf("sign-in: delete old sign-in sandboxes: %v", err)
	}
}

// jwtClaims gives the claims of a JWT without a check of the signature.
func jwtClaims(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("not a JWT")
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, errors.New("JWT payload is not base64url")
	}
	var c map[string]any
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, errors.New("JWT payload is not JSON")
	}
	return c, nil
}
