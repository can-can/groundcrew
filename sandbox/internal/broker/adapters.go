package broker

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

const (
	adapterTokenMin   = 32 // characters
	adapterPing       = 20 * time.Second
	adapterWriteTime  = 10 * time.Second
	adapterCallTime   = 10 * time.Second
	adapterReadTime   = 30 * time.Second // task.runs and task.steps
	adapterActTime    = 60 * time.Second // page.action: the adapter checks a sign-in, for example
	adapterToolTime   = 60 * time.Second // task.tool
	adapterLabelTime  = time.Minute      // the age of a name before the broker asks again
	adapterLabelsMax  = 100              // names in one call
	adapterAnswerMax  = 1 << 20
	adapterReadMax    = 32 << 20 // task.runs and task.steps
	adapterRequestMax = 1 << 20
)

// Adapters are the task platforms whose program runs in a different container.
// Such an adapter opens all connections: a stream with the events and the calls
// of the broker, and requests with its acks and answers.
type Adapters struct {
	ManifestDir string // <platform>/manifest.json
	TokenDir    string // <platform>/token: the adapter makes it, only in memory ("": none)
	SecretsDir  string // adapter_<platform>_token of an older version
	Dir         string // <platform>/off and <platform>/events
	// Key gives an adapter the key for the files with its tokens (LockService.AdapterKey).
	Key func(platform string) (hexKey string, seal bool, err error)
	// Stopping closes when the broker stops (nil: never).
	Stopping <-chan struct{}
	// Removed gets the name of a platform that the person took away (nil: nobody).
	Removed func(platform string)
	// Connected gets the name of a platform when its adapter connected (nil: nobody).
	Connected func(platform string)
	// TaskTool serves adapter file routes (/v1/adapters/{platform}/files/{id}).
	TaskTool *TaskToolService

	ping, callTime, labelTime time.Duration // 0: the values above; for tests

	mu     sync.Mutex
	byName map[string]*remotePlatform
}

// Load gives the platforms of the good manifests, also of an adapter that does
// not run: then its platform is away.
func (a *Adapters) Load() (out []Platform) {
	entries, err := os.ReadDir(a.ManifestDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("adapters: no manifest is used: %v", err)
	}
	for _, e := range entries {
		name := e.Name()
		b, err := os.ReadFile(filepath.Join(a.ManifestDir, name, "manifest.json"))
		if errors.Is(err, os.ErrNotExist) || !e.IsDir() {
			continue
		}
		var m adapter.Manifest
		if err == nil {
			m, err = adapter.ReadManifest(b)
		}
		switch {
		case err != nil:
		case m.Platform != name:
			err = fmt.Errorf("the platform is %q, but the name of the folder is %q", m.Platform, name)
		case m.Platform == key.PlatformLocal || m.Platform == key.PlatformCore || m.Platform == key.PlatformOwn:
			err = errors.New("the name is reserved")
		}
		if err != nil {
			log.Printf("adapters: the manifest of %q is not used: %v", name, err)
			continue
		}
		p := a.Of(name)
		p.title, p.kinds = m.Title, m.Kinds
		if m.Tools {
			p.toolsVolume = "groundcrew-tools-" + name
		}
		if r := m.Relay; r != nil {
			p.relay = [2]string{os.Getenv(r.From), r.To}
			if err := ValidateRelayURL(p.relay[0]); err != nil {
				if a.added(name) { // else it is not installed
					log.Printf("adapters: the sandboxes of %s have no address of the platform: %s: %v", name, r.From, err)
				}
				p.relay[0] = ""
			}
		}
		out = append(out, p)
	}
	return out
}

// Of gives the platform with a good name. With no manifest, it is away and
// stays away: its events wait on the disk.
func (a *Adapters) Of(name string) *remotePlatform {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.byName[name]; p != nil {
		return p
	}
	p := &remotePlatform{a: a, name: name, title: name, away: time.Now().UTC(), labels: map[key.Key]*adapterLabel{}}
	p.events.dir = filepath.Join(a.Dir, name, "events")
	p.events.load()
	p.off = p.readOff()
	if a.byName == nil {
		a.byName = map[string]*remotePlatform{}
	}
	a.byName[name] = p
	return p
}

// installed gives the platform when it has a manifest, or nil.
func (a *Adapters) installed(name string) *remotePlatform {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.byName[name]; p != nil && p.kinds != nil {
		return p
	}
	return nil
}

// tokenOK reads the files each time, so a new token and a deleted one count at once.
func (a *Adapters) tokenOK(platform, token string) bool {
	return slices.ContainsFunc(a.tokens(platform), func(want string) bool {
		return subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1
	})
}

// platformOf gives the installed platform that has the token, or nil.
func (a *Adapters) platformOf(token string) *remotePlatform {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	names := slices.Sorted(maps.Keys(a.byName))
	a.mu.Unlock()
	for _, n := range names {
		if p := a.installed(n); p != nil && a.tokenOK(n, token) {
			return p
		}
	}
	return nil
}

// SkillsChanged tells every connected adapter that the tool skills may have
// changed. Two changes before a stream sends the frame become one.
func (a *Adapters) SkillsChanged() {
	if a == nil {
		return
	}
	a.mu.Lock()
	ps := slices.Collect(maps.Values(a.byName))
	a.mu.Unlock()
	for _, p := range ps {
		p.mu.Lock()
		if p.conn != nil {
			select {
			case p.conn.skills <- struct{}{}:
			default: // the stream did not send the last one yet
			}
		}
		p.mu.Unlock()
	}
}

func (a *Adapters) routes(mux *http.ServeMux) {
	auth := func(h func(http.ResponseWriter, *http.Request, *remotePlatform)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			name := r.PathValue("platform")
			if !a.tokenOK(name, r.Header.Get("X-GC-Token")) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			p := a.installed(name)
			if p == nil {
				http.Error(w, "the broker has no good manifest for this platform", http.StatusNotFound)
				return
			}
			h(w, r, p)
		}
	}
	mux.HandleFunc("GET /v1/adapters/{platform}/stream", auth(a.stream))
	mux.HandleFunc("GET /v1/adapters/{platform}/key", auth(a.getKey))
	mux.HandleFunc("POST /v1/adapters/{platform}/ack", auth(a.postAck))
	mux.HandleFunc("POST /v1/adapters/{platform}/calls/{id}", auth(a.postAnswer))
	mux.HandleFunc("PUT /v1/adapters/{platform}/off", auth(a.putOff))
	mux.HandleFunc("GET /v1/adapters/{platform}/files/{id}", auth(a.getFile))
	mux.HandleFunc("PUT /v1/adapters/{platform}/files/{id}", auth(a.putFile))
}

func (a *Adapters) getFile(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	a.TaskTool.adapterGetFile(w, r, p)
}

func (a *Adapters) putFile(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	a.TaskTool.adapterPutFile(w, r, p)
}

// stream sends the events that have no ack, then each new event and call.
func (a *Adapters) stream(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	c := p.connect()
	log.Printf("adapters: %s is connected", p.name)
	defer func() {
		if p.disconnect(c) {
			log.Printf("adapters: %s is away", p.name)
		}
	}()
	rc := http.NewResponseController(w)
	send := func(name string, v any) bool {
		b, err := json.Marshal(v)
		if err == nil {
			_ = rc.SetWriteDeadline(time.Now().Add(adapterWriteTime))
			if _, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b); err == nil {
				err = rc.Flush()
			}
		}
		return err == nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(adapter.FeaturesHeader, adapter.FeatureTaskTool)
	ping := time.NewTicker(orTime(a.ping, adapterPing))
	defer ping.Stop()
	ok := send("ping", struct{}{}) // the adapter sees at once that it is connected
	ok = ok && send("skills", struct{}{})
	if ok && a.Connected != nil {
		go a.Connected(p.name) // it can call the adapter, so it needs the loop below
	}
	for sent := uint64(0); ok; {
		for _, e := range p.events.after(sent) {
			if ok = ok && send("event", e.Event); ok {
				sent = e.seq
			}
		}
		if !ok {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-a.Stopping:
			return
		case <-c.closed:
			return
		case <-c.news:
		case <-c.skills:
			ok = send("skills", struct{}{})
		case q := <-c.calls:
			ok = send("call", q)
		case <-ping.C:
			ok = send("ping", struct{}{})
		}
	}
}

func (a *Adapters) postAck(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !readAdapter(w, r, adapterRequestMax, &req) {
		return
	}
	p.events.ack(req.IDs)
	w.WriteHeader(http.StatusNoContent)
}

func (a *Adapters) postAnswer(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	wait := p.waiting(r.PathValue("id"))
	if wait == nil {
		http.Error(w, "the broker does not wait for this answer", http.StatusNotFound)
		return
	}
	var ans adapter.Answer
	if !readAdapter(w, r, wait.max, &ans) {
		return
	}
	select {
	case wait.answer <- ans:
	default: // it has an answer
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *Adapters) putOff(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	var req struct {
		Off *bool `json:"off"`
	}
	if !readAdapter(w, r, adapterRequestMax, &req) {
		return
	}
	if req.Off == nil {
		http.Error(w, "off is not there", http.StatusBadRequest)
		return
	}
	if err := p.setOff(*req.Off, time.Now()); err != nil {
		log.Printf("adapters: %s: %v", p.name, err)
		http.Error(w, "the broker cannot keep this", http.StatusInternalServerError)
		return
	}
	if *req.Off && a.Removed != nil {
		a.Removed(p.name)
	}
	w.WriteHeader(http.StatusNoContent)
}

// readAdapter reads the JSON body of a request. When it is false, the request
// has its answer.
func readAdapter(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		http.Error(w, "the body is too large", http.StatusRequestEntityTooLarge)
		return false
	}
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		http.Error(w, "bad request body: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func orTime(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}
