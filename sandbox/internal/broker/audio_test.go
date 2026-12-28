package broker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

type elCall struct {
	path, key, format string
	body              map[string]any
}

// fakeEleven is an ElevenLabs server that records its calls.
type fakeEleven struct {
	mu     sync.Mutex
	calls  []elCall
	status int
	answer string
	hook   func()
	srv    *httptest.Server
}

func newFakeEleven(t *testing.T) *fakeEleven {
	f := &fakeEleven{status: 200, answer: "ID3-mp3"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		f.calls = append(f.calls, elCall{r.URL.Path, r.Header.Get("xi-api-key"), r.URL.Query().Get("output_format"), b})
		st, an, hook := f.status, f.answer, f.hook
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
		if st == 200 {
			w.Header().Set("Content-Type", "audio/mpeg")
		}
		w.WriteHeader(st)
		_, _ = io.WriteString(w, an)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeEleven) set(status int, answer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.answer = status, answer
}

type audioFix struct {
	t    *testing.T
	el   *fakeEleven
	jobs *JobService
	a    *AudioService
	url  string
}

func newAudioFix(t *testing.T) *audioFix {
	el := newFakeEleven(t)
	jobs := &JobService{}
	a := &AudioService{Jobs: jobs, APIKey: "el-secret", Agents: []string{"mia"}, StateFile: filepath.Join(t.TempDir(), "audio", "usage.json"), BaseURL: el.srv.URL}
	srv := httptest.NewServer(SandboxAPI(jobs, a, nil, nil))
	t.Cleanup(srv.Close)
	return &audioFix{t, el, jobs, a, srv.URL}
}

func (f *audioFix) token(agent, issue string) string {
	return f.jobs.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: agent, Kind: key.KindIssue, TaskID: issue}})
}

func (f *audioFix) post(tok, body string) (int, string, http.Header) {
	f.t.Helper()
	rq, _ := http.NewRequest("POST", f.url+"/v1/audio", strings.NewReader(body))
	rq.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestAudioRequests(t *testing.T) {
	f := newAudioFix(t)
	tok := f.token("mia", "i1")
	for _, c := range []struct {
		req, path string
		want      map[string]any
	}{
		{`{"kind":"voice","text":"Jump!"}`, "/v1/text-to-speech/cgSgspJ2msm6clMCkdW9",
			map[string]any{"text": "Jump!", "model_id": "eleven_v4", "language_code": "en"}},
		{`{"kind":"voice","text":"跳！","language":"zh"}`, "/v1/text-to-speech/cgSgspJ2msm6clMCkdW9",
			map[string]any{"text": "跳！", "model_id": "eleven_v4", "language_code": "zh"}},
		{`{"kind":"sound","text":"paper pop","seconds":0.5}`, "/v1/sound-generation",
			map[string]any{"text": "paper pop", "model_id": "eleven_text_to_sound_v3", "duration_seconds": 0.5}},
		{`{"kind":"music","text":"light ukulele","seconds":62}`, "/v1/music",
			map[string]any{"prompt": "light ukulele", "model_id": "music_v2_5", "music_length_ms": 62000.0, "force_instrumental": true}},
	} {
		st, body, h := f.post(tok, c.req)
		if st != 200 || body != "ID3-mp3" || h.Get("Content-Type") != "audio/mpeg" {
			t.Fatalf("%s: %d %q %v", c.req, st, body, h)
		}
		got := f.el.calls[len(f.el.calls)-1]
		if got.path != c.path || got.key != "el-secret" || got.format != "mp3_44100_128" {
			t.Errorf("%s: call %+v", c.req, got)
		}
		g, _ := json.Marshal(got.body)
		w, _ := json.Marshal(c.want)
		if string(g) != string(w) {
			t.Errorf("%s: body %s, want %s", c.req, g, w)
		}
	}
	// "Jump!" is 5 characters and "跳！" is 2: characters, not bytes.
	_, _, h := f.post(tok, `{"kind":"voice","text":"Go"}`)
	var u AudioUsage
	must(t, json.Unmarshal([]byte(h.Get("X-Audio-Left")), &u))
	if u != (AudioUsage{VoiceChars: 10000 - 9, Sounds: 19, Music: 2}) {
		t.Fatalf("left %+v", u)
	}
}

func TestAudioRefusesBadRequests(t *testing.T) {
	f := newAudioFix(t)
	tok := f.token("mia", "i1")
	for _, b := range []string{
		`not json`, `{"kind":"video","text":"x"}`, `{"kind":"voice","text":"  "}`,
		`{"kind":"voice","text":"x","language":"fr"}`, `{"kind":"voice","text":"x","seconds":3}`,
		`{"kind":"voice","text":"` + strings.Repeat("a", 1001) + `"}`,
		`{"kind":"sound","text":"x"}`, `{"kind":"sound","text":"x","seconds":0.4}`, `{"kind":"sound","text":"x","seconds":31}`,
		`{"kind":"sound","text":"x","seconds":1,"language":"en"}`,
		`{"kind":"music","text":"x","seconds":2}`, `{"kind":"music","text":"x","seconds":121}`,
		`{"kind":"voice","text":"x","voice_id":"other"}`,
	} {
		if st, body, _ := f.post(tok, b); st != 400 {
			t.Errorf("%.80s: %d %s", b, st, body)
		}
	}
	if len(f.el.calls) != 0 {
		t.Fatalf("bad requests reached ElevenLabs: %+v", f.el.calls)
	}
}

func TestAudioOnlyForItsAgents(t *testing.T) {
	f := newAudioFix(t)
	if st, _, _ := f.post("nope", `{"kind":"voice","text":"x"}`); st != 401 {
		t.Errorf("bad token: %d", st)
	}
	if st, _, _ := f.post(f.token("other-mia", "i1"), `{"kind":"voice","text":"x"}`); st != 403 {
		t.Errorf("other agent: %d", st)
	}
	tok := f.token("mia", "i1")
	f.jobs.Revoke(tok)
	if st, _, _ := f.post(tok, `{"kind":"voice","text":"x"}`); st != 401 {
		t.Errorf("ended run: %d", st)
	}
	if len(f.el.calls) != 0 {
		t.Fatal("refused calls reached ElevenLabs")
	}
	f.a.Agents = []string{"all"}
	if st, _, _ := f.post(f.token("other-mia", "i1"), `{"kind":"voice","text":"x"}`); st != 200 {
		t.Errorf("all agents: %d", st)
	}
	if st, _, _ := f.post("nope", `{"kind":"voice","text":"x"}`); st != 401 {
		t.Errorf("all agents, bad token: %d", st)
	}
}

func TestAudioOffWithoutKeyOrAgents(t *testing.T) {
	jobs := &JobService{}
	for _, a := range []*AudioService{nil, {Jobs: jobs, Agents: []string{"mia"}}, {Jobs: jobs, APIKey: "k"}} {
		srv := httptest.NewServer(SandboxAPI(jobs, a, nil, nil))
		resp, err := http.Post(srv.URL+"/v1/audio", "application/json", strings.NewReader(`{}`))
		must(t, err)
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != 404 {
			t.Errorf("%+v: %d", a, resp.StatusCode)
		}
	}
}

func TestAudioLimitForEachIssueSurvivesRestart(t *testing.T) {
	f := newAudioFix(t)
	tok := f.token("mia", "i1")
	music := `{"kind":"music","text":"x","seconds":10}`
	for range 3 {
		if st, b, _ := f.post(tok, music); st != 200 {
			t.Fatalf("%d %s", st, b)
		}
	}
	if st, b, _ := f.post(tok, music); st != 429 || !strings.Contains(b, "3 music tracks") {
		t.Fatalf("4th track: %d %s", st, b)
	}
	// A new run of the same issue has the same count. Another issue has its own.
	if st, _, _ := f.post(f.token("mia", "i1"), music); st != 429 {
		t.Fatalf("new run: %d", st)
	}
	if st, _, _ := f.post(f.token("mia", "i2"), music); st != 200 {
		t.Fatalf("other issue: %d", st)
	}
	// The other kinds still work.
	if st, _, _ := f.post(tok, `{"kind":"voice","text":"x"}`); st != 200 {
		t.Fatalf("voice: %d", st)
	}
	b := &AudioService{Jobs: f.jobs, APIKey: "k", Agents: f.a.Agents, StateFile: f.a.StateFile, BaseURL: f.el.srv.URL}
	srv := httptest.NewServer(SandboxAPI(f.jobs, b, nil, nil))
	defer srv.Close()
	f.url = srv.URL
	if st, _, _ := f.post(tok, music); st != 429 {
		t.Fatalf("after restart: %d", st)
	}
}

func TestAudioVoiceLimitCountsTheNextLine(t *testing.T) {
	f := newAudioFix(t)
	tok := f.token("mia", "i1")
	line := `{"kind":"voice","text":"` + strings.Repeat("a", 999) + `"}`
	for range 10 {
		if st, b, _ := f.post(tok, line); st != 200 {
			t.Fatalf("%d %s", st, b)
		}
	}
	if st, _, _ := f.post(tok, `{"kind":"voice","text":"`+strings.Repeat("a", 11)+`"}`); st != 429 {
		t.Fatalf("11 of 10 left: %d", st)
	}
	if st, _, _ := f.post(tok, `{"kind":"voice","text":"`+strings.Repeat("a", 10)+`"}`); st != 200 {
		t.Fatalf("10 of 10 left: %d", st)
	}
}

func TestAudioErrorGivesTheCountBack(t *testing.T) {
	f := newAudioFix(t)
	tok := f.token("mia", "i1")
	f.el.set(401, `{"detail":{"status":"missing_permissions","message":"The API key el-secret is missing the permission sound_generation"}}`)
	st, b, _ := f.post(tok, `{"kind":"sound","text":"x","seconds":1}`)
	if st != 502 || !strings.Contains(b, "missing the permission") || strings.Contains(b, "el-secret") {
		t.Fatalf("%d %s", st, b)
	}
	f.el.set(200, "ok")
	_, _, h := f.post(tok, `{"kind":"sound","text":"x","seconds":1}`)
	if !strings.Contains(h.Get("X-Audio-Left"), `"sounds":19`) {
		t.Fatalf("left %s", h.Get("X-Audio-Left"))
	}
}

func TestAudioLostConnectionKeepsTheCount(t *testing.T) {
	f := newAudioFix(t)
	tok := f.token("mia", "i1")
	f.el.hook = func() { panic(http.ErrAbortHandler) }
	if st, _, _ := f.post(tok, `{"kind":"sound","text":"x","seconds":1}`); st != 502 {
		t.Fatalf("%d", st)
	}
	f.el.mu.Lock()
	f.el.hook = nil
	f.el.mu.Unlock()
	_, _, h := f.post(tok, `{"kind":"sound","text":"x","seconds":1}`)
	if !strings.Contains(h.Get("X-Audio-Left"), `"sounds":18`) {
		t.Fatalf("left %s", h.Get("X-Audio-Left"))
	}
}

func TestAudioAtMostFourCallsTwoMusic(t *testing.T) {
	f := newAudioFix(t)
	var now, top atomic.Int32
	f.el.hook = func() {
		n := now.Add(1)
		for {
			o := top.Load()
			if n <= o || top.CompareAndSwap(o, n) {
				break
			}
		}
		// Each call writes the count, with a sync, before it takes a place. The
		// hold is long, so that all places fill also on a slow disk.
		time.Sleep(200 * time.Millisecond)
		now.Add(-1)
	}
	run := func(n int, body string, issue func(int) string) {
		var wg sync.WaitGroup
		for i := range n {
			tok := f.token("mia", issue(i))
			wg.Go(func() { f.post(tok, body) })
		}
		wg.Wait()
	}
	run(10, `{"kind":"voice","text":"x"}`, func(int) string { return "i1" })
	if top.Load() != 4 {
		t.Errorf("voice: %d calls at the same time, want 4", top.Load())
	}
	top.Store(0)
	run(6, `{"kind":"music","text":"x","seconds":5}`, func(i int) string { return "m" + string(rune('a'+i)) })
	if top.Load() != 2 {
		t.Errorf("music: %d calls at the same time, want 2", top.Load())
	}
	// All parallel voice calls are in the count.
	if l, err := f.a.Left(key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "mia", Kind: key.KindIssue, TaskID: "i1"}); err != nil || l.VoiceChars != 9990 {
		t.Errorf("left %+v %v", l, err)
	}
}

func TestAudioBrokenStateFileStopsTheCall(t *testing.T) {
	f := newAudioFix(t)
	must(t, filestore.Write(f.a.StateFile, []byte("{broken")))
	if st, _, _ := f.post(f.token("mia", "i1"), `{"kind":"voice","text":"x"}`); st != 500 {
		t.Fatalf("%d", st)
	}
	if len(f.el.calls) != 0 {
		t.Fatal("called ElevenLabs without a count")
	}
}

// The owner sets the voice. The ID is a part of the request path.
func TestAudioVoiceOfTheOwner(t *testing.T) {
	f := newAudioFix(t)
	f.a.VoiceID = "OwnerVoice123"
	st, _, _ := f.post(f.token("mia", "i1"), `{"kind":"voice","text":"Hi"}`)
	if st != 200 {
		t.Fatalf("status %d", st)
	}
	if p := f.el.calls[len(f.el.calls)-1].path; p != "/v1/text-to-speech/OwnerVoice123" {
		t.Fatalf("path %q", p)
	}
	for id, want := range map[string]bool{"cgSgspJ2msm6clMCkdW9": true, "OwnerVoice123": true, "short": false, "a/../../v1/music": false, "abcdefgh?x=1": false, "": false} {
		if ValidVoiceID(id) != want {
			t.Fatalf("ValidVoiceID(%q) is not %t", id, want)
		}
	}
}
