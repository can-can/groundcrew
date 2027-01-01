package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// ElevenLabs values. The owner sets the voice (AudioService.VoiceID); a
// request cannot change it. AudioDefaultVoiceID is "Jessica", a voice that
// each ElevenLabs account has.
const (
	AudioDefaultVoiceID = "cgSgspJ2msm6clMCkdW9"
)

const (
	audioVoiceModel = "eleven_v4"
	audioSoundModel = "eleven_text_to_sound_v3"
	audioMusicModel = "music_v2_5"
	audioFormat     = "mp3_44100_128"
	maxAudioBytes   = 32 << 20
	maxAudioCalls   = 4 // the plan allows 5 at the same time
	maxMusicCalls   = 2
)

// AudioLimit is the limit for each issue.
var AudioLimit = AudioUsage{VoiceChars: 10000, Sounds: 20, Music: 3}

// AudioUsage is an amount of audio: used, or left.
type AudioUsage struct {
	VoiceChars int `json:"voice_chars"`
	Sounds     int `json:"sounds"`
	Music      int `json:"music"`
}

func (u AudioUsage) add(o AudioUsage, sign int) AudioUsage {
	return AudioUsage{u.VoiceChars + sign*o.VoiceChars, u.Sounds + sign*o.Sounds, u.Music + sign*o.Music}
}

// AudioRequest is the body of POST /v1/audio.
type AudioRequest struct {
	Kind     string  `json:"kind"` // voice, sound, music
	Text     string  `json:"text"` // the words, or the description
	Language string  `json:"language,omitempty"`
	Seconds  float64 `json:"seconds,omitempty"`
}

// AudioService makes audio with ElevenLabs for the runs of some agents. The
// API key stays in the broker.
type AudioService struct {
	Jobs      *JobService // knows the run of a token
	APIKey    string
	Store     *Secrets // fallback when APIKey is empty (reads after unlock)
	Agents    []string // agent IDs (names are not unique across workspaces), or "all"
	StateFile string   // use of each issue
	BaseURL   string   // default https://api.elevenlabs.io
	// VoiceID is the ElevenLabs voice of each spoken line ("": AudioDefaultVoiceID).
	VoiceID string

	mu    sync.Mutex // StateFile
	once  sync.Once
	calls chan struct{}
	music chan struct{}
}

// ValidVoiceID tells if id has the form of an ElevenLabs voice ID. The ID is a
// part of the request path, so other characters are not permitted.
func ValidVoiceID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func (a *AudioService) voiceID() string {
	if a.VoiceID != "" {
		return a.VoiceID
	}
	return AudioDefaultVoiceID
}

func (a *AudioService) apiKey() string {
	if a == nil {
		return ""
	}
	if a.APIKey != "" {
		return a.APIKey
	}
	return a.Store.AudioKey()
}

// On tells if the service has a key and at least one agent.
func (a *AudioService) On() bool { return a != nil && a.apiKey() != "" && len(a.Agents) > 0 }

// OnFor tells if this agent can make audio.
func (a *AudioService) OnFor(k key.Key) bool { return a.On() && listed(a.Agents, k) }

// plan checks rq and returns its ElevenLabs path, body and cost.
func (rq *AudioRequest) plan(voice string) (string, map[string]any, AudioUsage, error) {
	none := AudioUsage{}
	n := utf8.RuneCountInString(rq.Text)
	if strings.TrimSpace(rq.Text) == "" {
		return "", nil, none, errors.New("text is empty")
	}
	if rq.Kind != "voice" && rq.Language != "" {
		return "", nil, none, errors.New("language is only for a voice line")
	}
	maxText, minS, maxS := 1000, 0.0, 0.0
	switch rq.Kind {
	case "voice":
	case "sound":
		minS, maxS = 0.5, 30
	case "music":
		maxText, minS, maxS = 2000, 3, 120
	default:
		return "", nil, none, fmt.Errorf("kind %q must be voice, sound or music", rq.Kind)
	}
	if n > maxText {
		return "", nil, none, fmt.Errorf("text has %d characters; the limit for %s is %d", n, rq.Kind, maxText)
	}
	if rq.Seconds < minS || rq.Seconds > maxS {
		if maxS == 0 {
			return "", nil, none, errors.New("a voice line has no seconds value")
		}
		return "", nil, none, fmt.Errorf("seconds for %s must be %g to %g", rq.Kind, minS, maxS)
	}
	switch rq.Kind {
	case "voice":
		lang := rq.Language
		if lang == "" {
			lang = "en"
		}
		if !slices.Contains([]string{"en", "zh", "es"}, lang) {
			return "", nil, none, fmt.Errorf("language %q must be en, zh or es", lang)
		}
		return "/v1/text-to-speech/" + voice,
			map[string]any{"text": rq.Text, "model_id": audioVoiceModel, "language_code": lang}, AudioUsage{VoiceChars: n}, nil
	case "sound":
		return "/v1/sound-generation",
			map[string]any{"text": rq.Text, "model_id": audioSoundModel, "duration_seconds": rq.Seconds}, AudioUsage{Sounds: 1}, nil
	}
	return "/v1/music", map[string]any{"prompt": rq.Text, "model_id": audioMusicModel,
		"music_length_ms": int(rq.Seconds * 1000), "force_instrumental": true}, AudioUsage{Music: 1}, nil
}

func (a *AudioService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g, err := a.Jobs.GrantOf(bearer(r))
	if err != nil {
		jobReply(w, nil, err)
		return
	}
	if !a.OnFor(g.Key) {
		jobReply(w, nil, jobErr(403, "this agent cannot make audio (the owner must add its ID to the audio agents of the broker)"))
		return
	}
	var rq AudioRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rq); err != nil {
		jobReply(w, nil, jobErr(400, "read request: %v", err))
		return
	}
	mp3, left, err := a.make(r.Context(), g.Key, rq)
	if err != nil {
		jobReply(w, nil, err)
		return
	}
	lj, _ := json.Marshal(left)
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("X-Audio-Left", string(lj))
	_, _ = w.Write(mp3)
}

func (a *AudioService) make(ctx context.Context, k key.Key, rq AudioRequest) ([]byte, AudioUsage, error) {
	path, body, cost, err := rq.plan(a.voiceID())
	if err != nil {
		return nil, AudioUsage{}, jobErr(400, "%v", err)
	}
	left, err := a.count(k, cost, 1)
	if err != nil {
		return nil, AudioUsage{}, err
	}
	mp3, charged, err := a.call(ctx, rq.Kind, path, body)
	if err != nil {
		if !charged {
			if _, cerr := a.count(k, cost, -1); cerr != nil {
				log.Printf("audio: give the count back: %v", cerr)
			}
		}
		log.Printf("audio: %s for %s %s: %v", rq.Kind, k.Kind, k.TaskID, err)
		return nil, AudioUsage{}, jobErr(502, "%v", err)
	}
	log.Printf("audio: %s for %s %s: %d bytes, left %+v", rq.Kind, k.Kind, k.TaskID, len(mp3), left)
	return mp3, left, nil
}

// call sends one request to ElevenLabs when a place is free. charged is true
// when ElevenLabs can have charged a failed call.
func (a *AudioService) call(ctx context.Context, kind, path string, body any) (mp3 []byte, charged bool, err error) {
	a.once.Do(func() {
		a.calls, a.music = make(chan struct{}, maxAudioCalls), make(chan struct{}, maxMusicCalls)
	})
	places := []chan struct{}{a.calls}
	if kind == "music" {
		places = []chan struct{}{a.music, a.calls}
	}
	for _, p := range places {
		select {
		case p <- struct{}{}:
			defer func() { <-p }()
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	base := a.BaseURL
	if base == "" {
		base = "https://api.elevenlabs.io"
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, false, err
	}
	rq, err := http.NewRequestWithContext(ctx, "POST", base+path+"?output_format="+audioFormat, bytes.NewReader(b))
	if err != nil {
		return nil, false, err
	}
	apiKey := a.apiKey()
	rq.Header.Set("xi-api-key", apiKey)
	rq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		return nil, true, fmt.Errorf("ElevenLabs: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxAudioBytes+1))
	if resp.StatusCode != http.StatusOK {
		msg := bytes.ReplaceAll(out, []byte(apiKey), []byte("[REDACTED]"))
		return nil, false, fmt.Errorf("ElevenLabs: HTTP %d: %s", resp.StatusCode, safetext.Body(msg))
	}
	switch {
	case err != nil:
		return nil, true, fmt.Errorf("ElevenLabs: read audio: %w", err)
	case len(out) == 0 || len(out) > maxAudioBytes:
		return nil, true, fmt.Errorf("ElevenLabs: audio has a bad size (%d bytes)", len(out))
	}
	return out, false, nil
}

// count adds cost (sign 1) to the use of the issue, or gives it back (sign
// -1), and returns what is left. It refuses a cost above the limit.
func (a *AudioService) count(k key.Key, cost AudioUsage, sign int) (AudioUsage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// All agents on one issue share its limit, so the agent is not in the name.
	name := taskRef(k)
	all := map[string]AudioUsage{}
	b, err := os.ReadFile(a.StateFile)
	if err == nil {
		err = json.Unmarshal(b, &all)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return AudioUsage{}, jobErr(500, "read the audio use: %v", err)
	}
	used := all[name].add(cost, sign)
	left := AudioLimit.add(used, -1)
	if sign > 0 && (left.VoiceChars < 0 || left.Sounds < 0 || left.Music < 0) {
		return AudioUsage{}, jobErr(429, "the audio limit for this issue is %d voice characters, %d sounds and %d music tracks; used: %d, %d and %d. Ask the owner",
			AudioLimit.VoiceChars, AudioLimit.Sounds, AudioLimit.Music, all[name].VoiceChars, all[name].Sounds, all[name].Music)
	}
	if cost == (AudioUsage{}) {
		return left, nil
	}
	all[name] = used
	if b, err = json.MarshalIndent(all, "", "  "); err == nil {
		err = filestore.Write(a.StateFile, b)
	}
	if err != nil {
		return AudioUsage{}, jobErr(500, "write the audio use: %v", err)
	}
	return left, nil
}

// Left returns what the issue of k can still make.
func (a *AudioService) Left(k key.Key) (AudioUsage, error) { return a.count(k, AudioUsage{}, 1) }
