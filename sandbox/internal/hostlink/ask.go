package hostlink

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// A Linux machine with no TPM has its token only in memory. After a restart it has
// none, so it asks the broker for a new one, and a person permits that in the portal.
// The machine shows a key that it made at its join: the key gives no access, it only
// lets this machine ask.

// AskPath is the path on the broker for these questions.
const AskPath = "/v1/join/ask"

// AskRequest is one question. A machine sends it again and again until it has a token.
type AskRequest struct {
	Name string `json:"name"`
	Key  string `json:"key"`
	// ID is new at each start of the machine, and only in its memory. The permission
	// of the person is for one ID.
	ID string `json:"id"`
}

// AskAnswer has the token after the person permitted it. Before that it is empty.
type AskAnswer struct {
	Token string `json:"token,omitempty"`
}

// AskCode is the short form of an ID, which the portal and the log of the machine show.
func AskCode(id string) string { return strings.ToUpper(id[:min(4, len(id))]) }

// ErrCannotAsk: the broker does not know this machine and key.
var ErrCannotAsk = errors.New("the broker does not know this machine")

// Ask waits until a person permits the connection in the portal, and gives the new
// token. The error is ErrCannotAsk or ErrWrongCert when a retry cannot help.
func (a *Agent) Ask(ctx context.Context, key string) (string, error) {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // it never gives an error
	id := hex.EncodeToString(b)
	last := ""
	for {
		token, err := a.askOnce(ctx, AskRequest{Name: a.Name, Key: key, ID: id})
		say := "it waits for your permission: open the page Machines of the portal and select Allow. Its code is " + AskCode(id)
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case errors.Is(err, ErrCannotAsk), errors.Is(err, ErrWrongCert):
			return "", err
		case err != nil:
			say = fmt.Sprintf("it cannot ask for permission (%v); it tries again", err)
		case token != "":
			a.logf("host agent: a person permitted the connection")
			return token, nil
		}
		if say != last {
			last = say
			a.logf("host agent: this machine has no token after its restart; %s", say)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(or(a.AskEvery, 5*time.Second)):
		}
	}
}

func (a *Agent) askOnce(ctx context.Context, q AskRequest) (string, error) {
	var wrongCert atomic.Bool
	tr := &http.Transport{DisableKeepAlives: true, DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return a.dialTLS(ctx, &wrongCert)
	}}
	body, _ := json.Marshal(q)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+a.BrokerAddr+AskPath, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Do(r)
	if wrongCert.Load() {
		return "", ErrWrongCert
	}
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusAccepted:
		return "", nil
	case http.StatusForbidden:
		return "", ErrCannotAsk
	default:
		return "", fmt.Errorf("the broker answered %s", resp.Status)
	}
	var v AskAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&v); err != nil || v.Token == "" {
		return "", errors.New("the answer of the broker has no token")
	}
	return v.Token, nil
}
