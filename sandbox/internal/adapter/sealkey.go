package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/seal"
)

// The pauses between two questions for the key. They are variables so that tests can
// make them short.
var (
	SealAskPause  = 2 * time.Second  // while the adapter needs the key to go on
	SealLookPause = 10 * time.Second // while it only waits for the order to encrypt
)

var errNoSealKey = errors.New("this broker has no key for the files of an adapter")

// sealKey asks the broker for the key of the files of this adapter.
func (c *Client) sealKey(ctx context.Context) (SealKey, error) {
	ctx, cancel := context.WithTimeout(ctx, postTimeout)
	defer cancel()
	var k SealKey
	resp, err := c.do(ctx, http.MethodGet, "key", nil)
	var se *StatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return k, errNoSealKey
	}
	if err != nil {
		return k, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&k); err != nil {
		return k, fmt.Errorf("bad key answer: %w", err)
	}
	return k, nil
}

// OpenBox gives box its key. When the files are encrypted already, it waits for the
// broker until ctx ends: without the key, the adapter has no tokens. When they are
// plain, it asks one time: KeepBox does the rest.
func (c *Client) OpenBox(ctx context.Context, box *seal.Box) error {
	last := ""
	for {
		k, err := c.sealKey(ctx)
		if err == nil {
			err = box.Use(k.Key, k.Seal)
		}
		if err == nil || box.Ready() {
			return nil
		}
		if err.Error() != last {
			last = err.Error()
			log.Printf("adapter %s: waiting for the key of the saved tokens: %v", c.Platform, err)
		}
		if !sleep(ctx, SealAskPause) {
			return ctx.Err()
		}
	}
}

// KeepBox waits until the broker orders to encrypt the files, then it calls closeAll,
// which encrypts what is plain. It ends after that, or when ctx ends.
func (c *Client) KeepBox(ctx context.Context, box *seal.Box, closeAll func() error) {
	last := ""
	for {
		var err error
		if !box.On() {
			var k SealKey
			if k, err = c.sealKey(ctx); err == nil {
				err = box.Use(k.Key, k.Seal)
			}
		}
		if err == nil && box.On() && box.Ready() {
			if err = closeAll(); err == nil {
				log.Printf("adapter %s: the saved tokens are encrypted", c.Platform)
				return
			}
		}
		if err != nil && !errors.Is(err, errNoSealKey) && err.Error() != last && ctx.Err() == nil {
			last = err.Error()
			log.Printf("adapter %s: the saved tokens: %v", c.Platform, err)
		}
		if !sleep(ctx, SealLookPause) {
			return
		}
	}
}
