package multica

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

const (
	answerKept  = 10 * time.Minute
	answerLimit = 60 * time.Second // the broker and gc-task wait this long for one try
)

// answers makes a second try of gc-task safe. gc-task tries again with the same request
// ID when the answer of the first try did not get to it, for example because the broker
// started again. The second try then gets the answer of the first one, or waits for it.
// Multica can do this only for a comment.
type answers struct {
	mu    sync.Mutex
	m     map[string]*toolAnswer
	files map[string]sentFile // the request and the ID of the file
}

// sentFile is a file that Multica has. A later step of its request can fail, and the next
// try must not give the file again: a chat shows each file that has the ID of its run.
type sentFile struct {
	att mcAttachment
	at  time.Time
}

type toolAnswer struct {
	done chan struct{} // closed when res and err are there
	at   time.Time
	res  adapter.ToolResult
	err  error
}

// changes tells if the operation changes something at Multica.
func changes(op tasktool.Op, args map[string]any) bool {
	switch op {
	case tasktool.Comment, tasktool.Ask, tasktool.Outcome, tasktool.Status, tasktool.Attach, tasktool.Create:
		return true
	case tasktool.Wake:
		action := strArg(args, tasktool.ArgAction)
		return action != "list" && action != "get"
	case tasktool.Doc:
		action := strArg(args, tasktool.ArgAction)
		return action != "find" && action != "get"
	}
	return false
}

func (a *answers) file(id string) (mcAttachment, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f, ok := a.files[id]
	return f.att, ok
}

func (a *answers) keepFile(id string, att mcAttachment, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.files == nil {
		a.files = map[string]sentFile{}
	}
	maps.DeleteFunc(a.files, func(_ string, f sentFile) bool { return now.Sub(f.at) > answerKept })
	a.files[id] = sentFile{att, now}
}

// do runs work one time for id. The work goes on when ctx ends: ctx belongs to the
// connection to the broker, and half of an operation is worse than one that nobody reads.
func (a *answers) do(ctx context.Context, id string, now time.Time, work func(context.Context) (adapter.ToolResult, error)) (adapter.ToolResult, error) {
	a.mu.Lock()
	if a.m == nil {
		a.m = map[string]*toolAnswer{}
	}
	for k, t := range a.m {
		if now.Sub(t.at) > answerKept {
			delete(a.m, k)
		}
	}
	t, known := a.m[id]
	if !known {
		t = &toolAnswer{done: make(chan struct{}), at: now}
		a.m[id] = t
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerLimit)
			defer cancel()
			t.res, t.err = work(ctx)
			if t.err != nil { // the next try does the work again
				a.mu.Lock()
				delete(a.m, id)
				a.mu.Unlock()
			}
			close(t.done)
		}()
	}
	a.mu.Unlock()
	select {
	case <-t.done:
		return t.res, t.err
	case <-ctx.Done():
		return adapter.ToolResult{}, ctx.Err()
	}
}
