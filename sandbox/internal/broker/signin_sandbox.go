package broker

// The sign-in sandbox: a sandbox with the normal image where the broker runs
// the sign-in command of one program, with its home folder in the memory. It has no
// volume (no key home, no work of a task), no GitHub token, no job or connector token, and its network
// policy allows only the sign-in hosts of the program. It lives for one
// sign-in. It is not in the key table: Rebuild does not adopt it and GC does
// not see it. The SignInService deletes it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// MetaSignIn is the program name on a sign-in sandbox.
const MetaSignIn = "gc.signin"

// fileDownloader is the file download of execd. The OpenSandbox client has it.
type fileDownloader interface {
	DownloadFile(ctx context.Context, id, path string) ([]byte, error)
}

// download reads a file out of a sandbox.
func (m *Manager) download(ctx context.Context, id, path string) ([]byte, error) {
	d, ok := m.sb.(fileDownloader)
	if !ok {
		return nil, errors.New("this sandbox service has no file download")
	}
	return d.DownloadFile(ctx, id, path)
}

// createSignInSandbox makes the sign-in sandbox of prog and gives its ID.
func (m *Manager) createSignInSandbox(ctx context.Context, prog string) (string, error) {
	return m.createLoginSandbox(ctx, prog, MetaSignIn, "", SignInNetworkPolicy(prog))
}

// createLoginSandbox makes the sandbox of a sign-in or of a renewal. mark is
// MetaSignIn or MetaRenew; of is the login digest for a renewal sandbox.
func (m *Manager) createLoginSandbox(ctx context.Context, prog, mark, of string, policy *NetworkPolicy) (string, error) {
	k := key.SignInKey(prog)
	kj, _ := json.Marshal(k)
	meta := map[string]string{MetaKey: k.ID(), MetaInstance: m.cfg.Instance, mark: prog}
	if of != "" {
		meta[MetaRenewOf] = of
	}
	PutMeta(meta, MetaKeyJSON, kj)
	return m.sb.Create(ctx, CreateSpec{
		Image:         m.cfg.Image,
		Env:           map[string]string{},
		Metadata:      meta,
		NetworkPolicy: policy,
		CPU:           m.cfg.CPU,
		Memory:        m.cfg.Memory,
	})
}

// startSession runs command in the sandbox id. execd in a new sandbox can
// still be starting, so it tries for a short time. pause is the time between
// two tries; 0: one second.
func (m *Manager) startSession(ctx context.Context, hc *http.Client, id, command string, tty bool, pause time.Duration) (*ws.Conn, error) {
	if pause <= 0 {
		pause = time.Second
	}
	var err error
	for i := range 30 {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(pause):
			}
		}
		var ep Endpoint
		if ep, err = m.sb.ExecdEndpoint(ctx, id); err != nil {
			continue
		}
		var c *ws.Conn
		if c, err = dialExecdSession(ctx, hc, ep, command, tty); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// deleteSignInSandbox deletes the sandbox of a sign-in or a renewal at its end.
// It tries three times; after that the sweep of the SignInService and the
// start of the broker delete it.
func (m *Manager) deleteSignInSandbox(id string) {
	var err error
	for i := range 3 {
		if i > 0 {
			time.Sleep(time.Second)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err = m.deleteSandbox(ctx, id)
		cancel()
		if err == nil {
			return
		}
	}
	log.Printf("sign-in: delete the sandbox %s: %v (the broker tries again later)", id, err)
}

// DeleteSignInSandboxes deletes each sign-in sandbox of this broker instance
// for which keep gives false (nil: all). The broker calls it at its start,
// before a sign-in can be open: a sign-in sandbox of a broker that stopped
// has no use. The sandbox of a renewal can have the only copy of a login, so
// it goes only when it is old and the stored login no longer needs it (see
// leftRenewal).
func (m *Manager) DeleteSignInSandboxes(ctx context.Context, keep func(id string) bool) error {
	list, err := m.sb.List(ctx)
	if err != nil {
		return fmt.Errorf("list sandboxes: %w", err)
	}
	var errs []error
	for _, si := range list {
		prog := si.Metadata[MetaRenew]
		oldRenewal := prog != "" && m.now().Sub(si.CreatedAt) > renewOld && !m.keepRenewalSandbox(prog, si.Metadata[MetaRenewOf])
		if (si.Metadata[MetaSignIn] == "" && !oldRenewal) || si.Metadata[MetaInstance] != m.cfg.Instance || (keep != nil && keep(si.ID)) {
			continue
		}
		if si.State == "Terminating" || si.State == "Terminated" {
			continue
		}
		if err := m.deleteSandbox(ctx, si.ID); err != nil {
			errs = append(errs, fmt.Errorf("sandbox %s: %w", si.ID, err))
			continue
		}
		m.clearRenewTrack(si.ID)
		log.Printf("sign-in: deleted the old sandbox %s", si.ID)
	}
	return errors.Join(errs...)
}
