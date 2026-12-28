package broker

import (
	"context"
	"errors"
	"log"
	"net/url"
	"time"
)

// The wait for OpenSandbox at the start of the broker. Docker can start the
// broker before OpenSandbox listens. They are variables so that the tests can
// make them short.
var (
	// rebuildWait is how long the broker waits for an answer. The health check
	// in compose.yml (start_period) must be longer.
	rebuildWait = time.Minute
	// rebuildPause is the time between two tries.
	rebuildPause = time.Second
	// rebuildTry bounds one try: OpenSandbox can take the connection and give
	// no answer.
	rebuildTry = 30 * time.Second
)

// RebuildAtStart is Rebuild for the start of the broker: while OpenSandbox
// gives no answer, it tries again until rebuildWait is over. An answer that is
// an error (for example a wrong key) ends it at once.
func (m *Manager) RebuildAtStart(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, rebuildWait)
	defer cancel()
	start := time.Now()
	for waits := false; ; waits = true {
		tctx, end := context.WithTimeout(ctx, rebuildTry)
		err := m.Rebuild(tctx)
		end()
		switch {
		case err == nil:
			if waits {
				log.Printf("OpenSandbox answers after %s; the broker continues its start", time.Since(start).Round(time.Second))
			}
			return nil
		case !noAnswer(err):
			return err
		case !waits:
			log.Printf("OpenSandbox does not answer (%v); the broker tries again for %s", err, rebuildWait)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(rebuildPause):
		}
	}
}

// noAnswer reports if a request to OpenSandbox failed with no HTTP answer.
func noAnswer(err error) bool {
	var ue *url.Error
	return errors.As(err, &ue)
}
