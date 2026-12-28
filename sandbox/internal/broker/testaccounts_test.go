package broker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

const testTok = "cf-secret-token-123"

func TestParseTestAccounts(t *testing.T) {
	got, bad := ParseTestAccounts(" cloudflare=" + testTok + ", supabase=sbp_a=b==,,Bad Name=abcdefghij,short=abc,notoken")
	want := map[string]string{"cloudflare": testTok, "supabase": "sbp_a=b=="}
	if !reflect.DeepEqual(got, want) || bad != 3 {
		t.Fatalf("got %v, bad %d", got, bad)
	}
	if got, bad := ParseTestAccounts(""); len(got) != 0 || bad != 0 {
		t.Fatalf("empty: %v %d", got, bad)
	}
}

func TestSubmitTestAccount(t *testing.T) {
	s, _, wd, grant := jobFixture(t)
	g := grant("i1")
	s.TestAccounts = &TestAccounts{Tokens: map[string]string{"cloudflare": testTok}, Agents: []string{g.Key.Agent}}
	tok := s.Grant(g)
	sp := testSpec
	sp.TestAccount = "cloudflare"
	j, err := s.Submit(tok, sp, nil)
	must(t, err)
	s.mu.Lock()
	given := s.jobs[j.ID].testToken
	s.mu.Unlock()
	if given != testTok {
		t.Fatalf("job token %q", given)
	}
	b, err := os.ReadFile(filepath.Join(wd, jobsDirName, j.ID, "result.json"))
	must(t, err)
	if strings.Contains(string(b), testTok) {
		t.Fatal("the token is in result.json")
	}

	status := func(sp JobSpec, tok string) int {
		_, err := s.Submit(tok, sp, nil)
		var je *JobError
		if !errors.As(err, &je) {
			t.Fatalf("no JobError: %v", err)
		}
		if strings.Contains(je.Msg, testTok) {
			t.Fatal("the token is in the error")
		}
		return je.Status
	}
	sp.TestAccount = "supabase"
	if c := status(sp, tok); c != 404 {
		t.Errorf("unknown service: %d", c)
	}
	sp.TestAccount = "a b"
	if c := status(sp, tok); c != 400 {
		t.Errorf("bad name: %d", c)
	}
	sp.TestAccount = "cloudflare"
	other := grant("i2")
	other.Key.Agent = "other-agent"
	if c := status(sp, s.Grant(other)); c != 403 {
		t.Errorf("other agent: %d", c)
	}
	s.TestAccounts = nil
	if c := status(sp, tok); c != 403 {
		t.Errorf("off: %d", c)
	}
}

// A job without --test-account never gets a token.
func TestSubmitWithoutTestAccount(t *testing.T) {
	s, _, _, grant := jobFixture(t)
	g := grant("i1")
	s.TestAccounts = &TestAccounts{Tokens: map[string]string{"cloudflare": testTok}, Agents: []string{g.Key.Agent}}
	j, err := s.Submit(s.Grant(g), testSpec, nil)
	must(t, err)
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := s.jobs[j.ID].testToken; got != "" {
		t.Fatalf("token %q", got)
	}
}

func TestJobGetsTestTokenAndLogHidesIt(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	remotes, home, src, workdir := filepath.Join(dir, "remotes"), filepath.Join(dir, "home"), filepath.Join(dir, "src"), filepath.Join(dir, "workdir")
	for _, d := range []string{filepath.Join(remotes, "own"), home, src, workdir} {
		must(t, os.MkdirAll(d, 0o755))
	}
	old := jobRemoteBase
	jobRemoteBase = "file://" + remotes + "/"
	defer func() { jobRemoteBase = old }()
	git(t, src, "init", "-q", "-b", "main")
	git(t, src, "commit", "-q", "--allow-empty", "-m", "c1")
	git(t, src, "clone", "-q", "--bare", src, filepath.Join(remotes, "own", "rep.git"))

	run := func(id, account, token string) string {
		jr := &jobRun{
			spec: JobSpec{Repo: "own/rep", Base: git(t, src, "rev-parse", "HEAD"), TimeoutS: 60, TestAccount: account,
				Cmd: `echo "gh=$GH_TOKEN len=${#TEST_ACCOUNT_TOKEN} tok=$TEST_ACCOUNT_TOKEN."`},
			grant:     JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: "i1"}, GHToken: "ghtok", UID: os.Getuid(), GID: os.Getgid()},
			dir:       filepath.Join(workdir, jobsDirName, id),
			testToken: token,
		}
		jr.job.ID = id
		mkJobDir(t, workdir, id)
		var log strings.Builder
		code, err := runJobOnConn(context.Background(), localConn{home}, jr, &log)
		must(t, err)
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, log.String())
		}
		return log.String()
	}
	if log := run("0123456789abcdef", "cloudflare", testTok); !strings.Contains(log, "gh=ghtok len=19 tok=[REDACTED].") || strings.Contains(log, testTok) {
		t.Fatalf("log:\n%s", log)
	}
	if log := run("1123456789abcdef", "", ""); !strings.Contains(log, "gh=ghtok len=0 tok=.") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestSecretWriter(t *testing.T) {
	in := "a " + testTok + " b cf-secret-x " + testTok + testTok + " end cf-sec"
	want := "a [REDACTED] b cf-secret-x [REDACTED][REDACTED] end cf-sec"
	for size := 1; size <= len(in); size++ {
		var out strings.Builder
		w := &secretWriter{w: &out, secret: []byte(testTok)}
		for i := 0; i < len(in); i += size {
			p := []byte(in[i:min(i+size, len(in))])
			if n, err := w.Write(p); n != len(p) || err != nil {
				t.Fatalf("write: %d %v", n, err)
			}
		}
		w.Flush()
		if out.String() != want {
			t.Fatalf("size %d: %q", size, out.String())
		}
	}
	// A normal line is not held back: the agent reads the log while the job runs.
	var out strings.Builder
	w := &secretWriter{w: &out, secret: []byte(testTok)}
	_, _ = w.Write([]byte("line\n"))
	if out.String() != "line\n" {
		t.Fatalf("held back: %q", out.String())
	}
}
