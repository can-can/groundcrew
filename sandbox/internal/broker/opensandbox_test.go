package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// The server starts again while a run starts: the run waits for it.
func TestCreateWaitsForTheServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	addr := l.Addr().String()
	l.Close()
	n := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { n++; fmt.Fprint(w, `{"id":"s1"}`) })}
	defer srv.Close()
	time.AfterFunc(700*time.Millisecond, func() {
		if l, err := net.Listen("tcp", addr); err == nil {
			srv.Serve(l)
		}
	})
	c := NewClient("http://"+addr+"/v1", "k")
	id, err := c.Create(context.Background(), exampleSpec())
	if err != nil || id != "s1" || n != 1 {
		t.Fatalf("%q %v, %d requests", id, err, n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	srv.Close()
	if err := c.Resume(ctx, "s1"); err == nil {
		t.Fatal("no error")
	}
}

type osRecorder struct {
	mu      sync.Mutex
	reqs    []string
	bodies  [][]byte
	headers []http.Header
}

func (r *osRecorder) add(req *http.Request) []byte {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req.Method+" "+req.URL.Path)
	r.bodies = append(r.bodies, b)
	r.headers = append(r.headers, req.Header.Clone())
	return b
}

func exampleSpec() CreateSpec {
	return CreateSpec{
		Image:    "img:1",
		Env:      map[string]string{"A": "b"},
		Metadata: map[string]string{"gc.key": "0123456789abcdef"},
		Volumes: []Volume{
			{Name: "home", ClaimName: "groundcrew-work", SubPath: "home/0123456789abcdef", MountPath: "/home/sandbox"},
			{Name: "w0", ClaimName: "groundcrew-work", SubPath: "ws/a/b", MountPath: "/work/ws/a/b"},
		},
		NetworkPolicy: DefaultNetworkPolicy("http://192.168.215.1:18080"),
		CPU:           "2",
		Memory:        "4Gi",
	}
}

func TestDefaultNetworkPolicy(t *testing.T) {
	p := DefaultNetworkPolicy("http://192.168.215.1:18080")
	want := &NetworkPolicy{DefaultAction: "deny", Egress: []NetworkRule{
		{Action: "allow", Target: "192.168.215.1", Ports: []int{18080}},
		{Action: "allow", Target: "api.anthropic.com"},
		{Action: "allow", Target: "github.com"},
		{Action: "allow", Target: "api.github.com"},
		{Action: "allow", Target: "codeload.github.com"},
		{Action: "allow", Target: "objects.githubusercontent.com"},
		{Action: "allow", Target: "release-assets.githubusercontent.com"},
		{Action: "allow", Target: "results-receiver.actions.githubusercontent.com"},
		{Action: "allow", Target: "pipelines.actions.githubusercontent.com"},
	}}
	for n := range githubLogAccounts {
		want.Egress = append(want.Egress, NetworkRule{Action: "allow", Target: fmt.Sprintf("productionresultssa%d.blob.core.windows.net", n)})
	}
	want.Egress = append(want.Egress, NetworkRule{Action: "allow", Target: "registry.npmjs.org"})
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("got %+v", p)
	}
}

// An agent can download CI logs: GitHub sends a log download (HTTP 302) to
// these hosts (seen on 2026-12-12 for run and job logs). No wildcard target.
func TestNetworkPolicyAllowsCILogs(t *testing.T) {
	for _, prog := range []string{"claude", "codex", "grok", "agy"} {
		p := NetworkPolicyFor("http://192.168.215.1:18080", prog)
		got := map[string]bool{}
		for _, r := range p.Egress {
			got[r.Target] = true
			if strings.Contains(r.Target, "*") {
				t.Errorf("%s: wildcard target %q", prog, r.Target)
			}
		}
		for _, h := range []string{"results-receiver.actions.githubusercontent.com", "productionresultssa0.blob.core.windows.net", "productionresultssa3.blob.core.windows.net", "productionresultssa31.blob.core.windows.net"} {
			if !got[h] {
				t.Errorf("%s: no rule for %s", prog, h)
			}
		}
	}
}

func TestCreateAlwaysSendsNetworkPolicy(t *testing.T) {
	rec := &osRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"sb-1","status":{"state":"Running"}}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/v1", "k3y")

	// No policy: refused, nothing sent.
	s := exampleSpec()
	s.NetworkPolicy = nil
	if _, err := c.Create(context.Background(), s); err == nil {
		t.Fatal("want error for nil policy")
	}
	// Allow-by-default policy: refused, nothing sent.
	s.NetworkPolicy = &NetworkPolicy{DefaultAction: "allow"}
	if _, err := c.Create(context.Background(), s); err == nil {
		t.Fatal("want error for allow policy")
	}
	if len(rec.reqs) != 0 {
		t.Fatalf("requests sent without policy: %v", rec.reqs)
	}

	id, err := c.Create(context.Background(), exampleSpec())
	if err != nil || id != "sb-1" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if rec.reqs[0] != "POST /v1/sandboxes" || rec.headers[0].Get("OPEN-SANDBOX-API-KEY") != "k3y" {
		t.Fatalf("req %v headers %v", rec.reqs, rec.headers[0])
	}
	var body struct {
		Image struct {
			URI string `json:"uri"`
		} `json:"image"`
		Entrypoint     []string          `json:"entrypoint"`
		Env            map[string]string `json:"env"`
		Metadata       map[string]string `json:"metadata"`
		ResourceLimits map[string]string `json:"resourceLimits"`
		NetworkPolicy  *NetworkPolicy    `json:"networkPolicy"`
		Volumes        []struct {
			Name string `json:"name"`
			PVC  struct {
				ClaimName         string `json:"claimName"`
				CreateIfNotExists *bool  `json:"createIfNotExists"`
			} `json:"pvc"`
			MountPath string `json:"mountPath"`
			SubPath   string `json:"subPath"`
		} `json:"volumes"`
	}
	if err := json.Unmarshal(rec.bodies[0], &body); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body.NetworkPolicy, exampleSpec().NetworkPolicy) {
		t.Fatalf("policy %+v", body.NetworkPolicy)
	}
	if body.Image.URI != "img:1" || len(body.Entrypoint) == 0 || body.ResourceLimits["cpu"] != "2" || body.ResourceLimits["memory"] != "4Gi" {
		t.Fatalf("body %s", rec.bodies[0])
	}
	if len(body.Volumes) != 2 || body.Volumes[0].PVC.ClaimName != "groundcrew-work" || body.Volumes[0].PVC.CreateIfNotExists == nil ||
		*body.Volumes[0].PVC.CreateIfNotExists || body.Volumes[1].SubPath != "ws/a/b" || body.Volumes[1].MountPath != "/work/ws/a/b" {
		t.Fatalf("volumes %s", rec.bodies[0])
	}
	if strings.Contains(string(rec.bodies[0]), "readOnly") {
		t.Fatalf("volumes without readOnly must omit the field: %s", rec.bodies[0])
	}
	// A read-only tools volume sets readOnly: true and omits subPath.
	ro := exampleSpec()
	ro.Volumes = append(ro.Volumes, Volume{Name: "tools", ClaimName: "groundcrew-tools-acme", MountPath: "/opt/gc-tools", ReadOnly: true})
	if _, err := c.Create(context.Background(), ro); err != nil {
		t.Fatal(err)
	}
	rawRO := string(rec.bodies[len(rec.bodies)-1])
	if !strings.Contains(rawRO, `"name":"tools"`) || !strings.Contains(rawRO, `"claimName":"groundcrew-tools-acme"`) ||
		!strings.Contains(rawRO, `"mountPath":"/opt/gc-tools"`) || !strings.Contains(rawRO, `"readOnly":true`) {
		t.Fatalf("read-only tools volume JSON: %s", rawRO)
	}
	// execd token: hashed verifier in env, raw token in metadata.
	tok := body.Metadata[MetaExecdToken]
	if len(tok) < 32 || body.Metadata["gc.key"] != "0123456789abcdef" || body.Env["A"] != "b" {
		t.Fatalf("metadata %v env %v", body.Metadata, body.Env)
	}
	sum := sha256.Sum256([]byte(tok))
	if body.Env["EXECD_ACCESS_TOKEN"] != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("env token %q", body.Env["EXECD_ACCESS_TOKEN"])
	}
	// Each create has a new token.
	_, _ = c.Create(context.Background(), exampleSpec())
	var body2 struct {
		Metadata map[string]string `json:"metadata"`
	}
	_ = json.Unmarshal(rec.bodies[1], &body2)
	if body2.Metadata[MetaExecdToken] == tok {
		t.Fatal("token reused")
	}
}

func TestExecdEndpointAndUploadSendToken(t *testing.T) {
	rec := &osRecorder{}
	var host string
	var upload struct {
		meta, file []byte
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/sandboxes":
			rec.add(r)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"sb-1"}`))
		case r.URL.Path == "/v1/sandboxes/sb-1/endpoints/44772":
			rec.add(r)
			_, _ = w.Write([]byte(`{"endpoint":"` + host + `/proxy/44772"}`))
		case r.URL.Path == "/proxy/44772/files/upload":
			rec.mu.Lock()
			rec.reqs = append(rec.reqs, "UPLOAD")
			rec.headers = append(rec.headers, r.Header.Clone())
			rec.mu.Unlock()
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			read := func(name string) []byte {
				fh := r.MultipartForm.File[name]
				if len(fh) != 1 {
					return nil
				}
				f, _ := fh[0].Open()
				defer f.Close()
				b, _ := io.ReadAll(f)
				return b
			}
			upload.meta, upload.file = read("metadata"), read("file")
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	host = strings.TrimPrefix(srv.URL, "http://")
	c := NewClient(srv.URL+"/v1", "k3y")
	if _, err := c.Create(context.Background(), exampleSpec()); err != nil {
		t.Fatal(err)
	}
	var cb struct {
		Metadata map[string]string `json:"metadata"`
	}
	_ = json.Unmarshal(rec.bodies[0], &cb)
	tok := cb.Metadata[MetaExecdToken]

	ep, err := c.ExecdEndpoint(context.Background(), "sb-1")
	if err != nil {
		t.Fatal(err)
	}
	if ep.Addr != host+"/proxy/44772" || ep.Header.Get("X-EXECD-ACCESS-TOKEN") != tok {
		t.Fatalf("endpoint %+v", ep)
	}
	if got := ep.HTTPURL("/pty"); got != "http://"+host+"/proxy/44772/pty" {
		t.Fatal(got)
	}
	if got := ep.WSURL("/pty/s1/ws?pty=0"); got != "ws://"+host+"/proxy/44772/pty/s1/ws?pty=0" {
		t.Fatal(got)
	}
	if err := c.UploadFile(context.Background(), "sb-1", "/home/sandbox/.gc/r1.env", 0o600, []byte("A='b'\n")); err != nil {
		t.Fatal(err)
	}
	last := rec.headers[len(rec.headers)-1]
	if last.Get("X-EXECD-ACCESS-TOKEN") != tok {
		t.Fatalf("upload token %q", last.Get("X-EXECD-ACCESS-TOKEN"))
	}
	var meta struct {
		Path string `json:"path"`
		Mode int    `json:"mode"`
	}
	if err := json.Unmarshal(upload.meta, &meta); err != nil {
		t.Fatalf("meta %q: %v", upload.meta, err)
	}
	if meta.Path != "/home/sandbox/.gc/r1.env" || meta.Mode != 600 || string(upload.file) != "A='b'\n" {
		t.Fatalf("meta %+v file %q", meta, upload.file)
	}
}

func TestListRestoresTokenAndRoutes(t *testing.T) {
	rec := &osRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/sandboxes":
			_, _ = w.Write([]byte(`{"items":[{"id":"sb-9","status":{"state":"Paused"},"metadata":{"gc.key":"k","gc.execd_token":"tok9"}}],"pagination":{"page":1,"pageSize":100,"totalItems":1}}`))
		case r.URL.Path == "/v1/sandboxes/sb-9/endpoints/44772":
			_, _ = w.Write([]byte(`{"endpoint":"h:1/proxy/44772"}`))
		case r.Method == "DELETE":
			w.WriteHeader(204)
		default:
			w.WriteHeader(202)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/v1", "k")
	l, err := c.List(context.Background())
	if err != nil || len(l) != 1 || l[0].ID != "sb-9" || l[0].State != "Paused" || l[0].Metadata["gc.key"] != "k" {
		t.Fatalf("list %+v err %v", l, err)
	}
	ep, err := c.ExecdEndpoint(context.Background(), "sb-9")
	if err != nil || ep.Header.Get("X-EXECD-ACCESS-TOKEN") != "tok9" {
		t.Fatalf("ep %+v err %v", ep, err)
	}
	for _, f := range []func(context.Context, string) error{c.Pause, c.Resume, c.Delete} {
		if err := f(context.Background(), "sb-9"); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"GET /v1/sandboxes", "GET /v1/sandboxes/sb-9/endpoints/44772", "POST /v1/sandboxes/sb-9/pause", "POST /v1/sandboxes/sb-9/resume", "DELETE /v1/sandboxes/sb-9"}
	if !reflect.DeepEqual(rec.reqs, want) {
		t.Fatalf("reqs %v", rec.reqs)
	}
}

var labelRe = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$`)

func TestMetaChunksAreValidLabels(t *testing.T) {
	long := []byte(`{"workspace_id":"a7c1e0f4-1111-2222-3333-444455556666","agent_id":"b7c1e0f4-1111-2222-3333-444455556666","kind":"issue","parent_id":"c7c1e0f4-1111-2222-3333-444455556666"}`)
	m := map[string]string{}
	PutMeta(m, MetaKeyJSON, long)
	if len(m) < 2 {
		t.Fatalf("expected chunks: %v", m)
	}
	for k, v := range m {
		if len(v) > 63 || !labelRe.MatchString(v) || len(k) > 63 || !labelRe.MatchString(k) {
			t.Fatalf("invalid label %q=%q", k, v)
		}
	}
	got, ok := GetMeta(m, MetaKeyJSON)
	if !ok || string(got) != string(long) {
		t.Fatalf("round trip %q", got)
	}
	if _, ok := GetMeta(m, MetaMounts); ok {
		t.Fatal("missing prefix must not decode")
	}
}
