package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

const (
	eventsMax    = 1000
	eventAge     = 14 * 24 * time.Hour
	eventTextMax = 64 << 10 // bytes
)

// eventQueue keeps the events of one platform on the disk until their ack: one
// file for each event. The number at the start of its name gives the order.
type eventQueue struct {
	dir string

	mu   sync.Mutex
	list []queuedEvent // the oldest first
	last uint64
	news func() // tells the stream about a new event
}

type queuedEvent struct {
	adapter.Event
	seq  uint64
	done func() // WakeEvent.Done
}

func (e queuedEvent) file() string { return fmt.Sprintf("%020d-%s.json", e.seq, e.ID) }

// load reads the events that the last broker left.
func (q *eventQueue) load() {
	files, err := os.ReadDir(q.dir) // sorted by name
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("adapters: read the events: %v", err)
	}
	for _, f := range files {
		num, _, ok := strings.Cut(f.Name(), "-")
		if strings.HasPrefix(f.Name(), ".") || !ok {
			continue // a temporary file
		}
		var e queuedEvent
		e.seq, err = strconv.ParseUint(num, 10, 64)
		if err == nil {
			var b []byte
			if b, err = os.ReadFile(filepath.Join(q.dir, f.Name())); err == nil {
				err = json.Unmarshal(b, &e.Event)
			}
		}
		if err == nil && e.file() != f.Name() {
			err = errors.New("its name and its ID are different")
		}
		if err != nil {
			log.Printf("adapters: the event %s is not used: %v", f.Name(), err)
			continue
		}
		q.list, q.last = append(q.list, e), e.seq
	}
}

// add keeps e. When it gives nil, e is on the disk. The core sends an event
// again after its start: then only done is new.
func (q *eventQueue) add(e adapter.Event, done func()) error {
	if !key.ValidID(e.ID) {
		return fmt.Errorf("bad event ID %q", e.ID)
	}
	q.mu.Lock()
	if i := slices.IndexFunc(q.list, func(o queuedEvent) bool { return o.ID == e.ID }); i >= 0 {
		q.list[i].done = done
		q.mu.Unlock()
		return nil
	}
	// The clock of the computer can go back, but the order must stay.
	n := queuedEvent{Event: e, seq: max(uint64(time.Now().UnixNano()), q.last+1), done: done}
	b, err := json.Marshal(e)
	if err == nil {
		err = filestore.Write(filepath.Join(q.dir, n.file()), b)
	}
	if err != nil {
		q.mu.Unlock()
		return fmt.Errorf("keep the event: %w", err)
	}
	q.list, q.last = append(q.list, n), n.seq
	old := q.removeLocked(func(i int, o queuedEvent) bool {
		return i < len(q.list)-eventsMax || time.Since(o.At) > eventAge
	})
	news := q.news
	q.mu.Unlock()
	for _, o := range old {
		log.Printf("adapters: %s: the event %s of key %s is too old and goes away with no ack", o.Key.Platform, o.Type, o.Key.Core().ID())
	}
	endEvents(old)
	if news != nil {
		news()
	}
	return nil
}

// ack takes events away. An ID that is not there is good: the adapter can send
// an ack two times.
func (q *eventQueue) ack(ids []string) {
	q.mu.Lock()
	gone := q.removeLocked(func(_ int, e queuedEvent) bool { return slices.Contains(ids, e.ID) })
	q.mu.Unlock()
	endEvents(gone)
}

// removeLocked takes the events with yes away, and gives them. q.mu is held.
func (q *eventQueue) removeLocked(yes func(i int, e queuedEvent) bool) (gone []queuedEvent) {
	var stay []queuedEvent
	for i, e := range q.list {
		if !yes(i, e) {
			stay = append(stay, e)
			continue
		}
		if err := os.Remove(filepath.Join(q.dir, e.file())); err != nil && !errors.Is(err, os.ErrNotExist) {
			// The next broker sends it again, and the platform knows its ID.
			log.Printf("adapters: %v", err)
		}
		gone = append(gone, e)
	}
	q.list = stay
	return gone
}

// endEvents runs the ends of events, with no lock held: they save the state of the core.
func endEvents(events []queuedEvent) {
	for _, e := range events {
		if e.done != nil {
			e.done()
		}
	}
}

// after gives the events with a number that is higher than seq.
func (q *eventQueue) after(seq uint64) []queuedEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.IndexFunc(q.list, func(e queuedEvent) bool { return e.seq > seq })
	if i < 0 {
		return nil
	}
	return slices.Clone(q.list[i:])
}
