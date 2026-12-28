package broker

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The page shows what the agent of each run does now.
func TestStateHasTheStep(t *testing.T) {
	f := newPageFix(t)
	r, err := f.svc.StartRun(context.Background(), req(staleDir))
	must(t, err)
	step := func() RunView { t.Helper(); return f.a.State().Sandboxes[0].Runs[0] }
	if v := step(); v.Step != "" || !v.StepAt.IsZero() {
		t.Errorf("before the output: %+v", v)
	}
	f.a.Step(r.ID, "Bash: go test ./...")
	if v := step(); v.Step != "Bash: go test ./..." || v.StepAt.IsZero() {
		t.Errorf("%+v", v)
	}
	if _, body := f.do("GET", "/api/state", pageKey, "", true); !strings.Contains(body, `"step":"Bash: go test ./..."`) {
		t.Errorf("the page does not get the step: %s", body)
	}
	f.svc.EndRun(r.ID)
	f.a.Step(r.ID, "late") // the output can come after the end
}

func TestWatchGivesTheSteps(t *testing.T) {
	var got []string
	s := &Server{OnStep: func(run, step string) { got = append(got, run+" "+step) }}
	feed := func(w *runWatch, texts ...string) {
		pos := max(w.seen[0], 0)
		for _, b := range texts {
			w.feed(wire.Stdout, pos, []byte(b))
			pos += int64(len(b))
		}
	}
	const call = `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/work/a.go"}}]}}` + "\n"
	w := s.newRunWatch(Run{ID: "r1", Program: "claude"}, 0)
	feed(w, call[:30], call[30:], call, `{"type":"system"}`+"\n", strings.Repeat("x", stepLineMax+1)+"\n", "Done.\n")
	w.feed(wire.Stderr, 0, []byte("a warning\n"))
	w.feed(wire.Stdout, 0, []byte(call)) // a new connection sends it again
	if want := []string{"r1 Read: /work/a.go", "r1 Done."}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	// After a start of the broker, the first bytes can be the end of a line.
	got = nil
	w = s.newRunWatch(Run{ID: "r2", Program: "claude"}, -1)
	w.start(100, 0)
	feed(w, call[60:], call)
	if want := []string{"r2 Read: /work/a.go"}; !slices.Equal(got, want) {
		t.Errorf("restored: got %q, want %q", got, want)
	}
}
