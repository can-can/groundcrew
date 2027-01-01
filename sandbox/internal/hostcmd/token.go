package hostcmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

// The token of this machine is not in a file on the disk:
//
//	keychain  a Mac: an item of the keychain. A service of the user uses the login
//	          keychain, which macOS opens when the user signs in. A system service
//	          uses the system keychain, because it starts before that.
//	tpm       a Linux machine with a TPM: a system service reads it from the TPM at
//	          the start of the machine and writes it to token_file in /run (memory).
//	memory    a Linux machine with no TPM: token_file is in memory only. After a
//	          restart, this program asks the broker, and a person permits it.
//
// With no token_store, token_file is a file on the disk, as in an older version.
const (
	storeKeychain = "keychain"
	storeTPM      = "tpm"
	storeMemory   = "memory"

	// keychainService is the name of the item. macos/install-host-agent.sh has it too.
	keychainService = "dev.groundcrew.host-token"
)

// The programs and pauses are variables so that a test can change them.
var (
	securityBin  = "/usr/bin/security"
	osascriptBin = "/usr/bin/osascript"
	tokenPause   = 5 * time.Second
	tpmWait      = time.Minute // for the system service that reads the TPM
)

var tokenRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// keychainState is the script that tells if the keychain is open. The program security
// would show a question on the screen for a keychain that is locked.
const keychainState = `ObjC.import("Security"); ObjC.import("Foundation");
var p = ObjC.unwrap($.NSProcessInfo.processInfo.environment.objectForKey("GC_KEYCHAIN"));
var kc = Ref(), st = Ref();
var rc = $.SecKeychainOpen(p, kc);
if (rc === 0) rc = $.SecKeychainGetStatus(kc[0], st);
rc !== 0 ? "unknown" : ((st[0] & 1) === 1 ? "unlocked" : "locked");`

// checkStore checks the parts of the configuration about the token.
func (c config) checkStore(path string) error {
	switch c.TokenStore {
	case "":
		return nil
	case storeKeychain:
		if goos != "darwin" || !filepath.IsAbs(c.Keychain) {
			return fmt.Errorf("%s: token_store %q needs a Mac and the path of the keychain", path, c.TokenStore)
		}
		return nil
	case storeTPM, storeMemory:
		if goos != "linux" || !filepath.IsAbs(c.TokenFile) || !filepath.IsAbs(c.AskFile) {
			return fmt.Errorf("%s: token_store %q needs Linux, token_file and ask_file", path, c.TokenStore)
		}
		return nil
	}
	return fmt.Errorf("%s: token_store %q is not known", path, c.TokenStore)
}

// getToken gives the token of a machine that has none on the disk. It can wait for a
// long time: for a sign-in on the Mac, or for the permission of a person.
func (c config) getToken(ctx context.Context, a *hostlink.Agent) (string, error) {
	if c.TokenStore == storeKeychain {
		return c.keychainToken(ctx)
	}
	end := time.Now()
	if c.TokenStore == storeTPM {
		end = end.Add(tpmWait)
	}
	for {
		b, err := os.ReadFile(c.TokenFile)
		if t := strings.TrimSpace(string(b)); err == nil && tokenRe.MatchString(t) {
			return t, nil
		}
		late := !time.Now().Before(end)
		// The folder is of root until the service of the TPM gives it to this user.
		if err != nil && !errors.Is(err, os.ErrNotExist) && (late || !errors.Is(err, os.ErrPermission)) {
			return "", fmt.Errorf("token file: %w", err)
		}
		if late {
			break
		}
		if !pause(ctx, tokenPause) {
			return "", ctx.Err()
		}
	}
	if c.TokenStore == storeTPM {
		log.Printf("gc-host: the TPM gave no token. Look at the log of gc-host-token-%d.service", os.Getuid())
	}
	return c.askToken(ctx, a)
}

// askToken gets a new token after the permission of a person, and keeps it in memory
// for the next start of this program.
func (c config) askToken(ctx context.Context, a *hostlink.Agent) (string, error) {
	key, err := os.ReadFile(c.AskFile)
	if err != nil {
		return "", fmt.Errorf("the key that lets this machine ask for a token: %w", err)
	}
	token, err := a.Ask(ctx, strings.TrimSpace(string(key)))
	if err != nil {
		return "", err
	}
	err = os.MkdirAll(filepath.Dir(c.TokenFile), 0o700)
	if err == nil {
		err = os.WriteFile(c.TokenFile+".new", []byte(token+"\n"), 0o600)
	}
	if err == nil {
		err = os.Rename(c.TokenFile+".new", c.TokenFile)
	}
	if err != nil {
		log.Printf("gc-host: the token is only in this process: %v", err)
	}
	return token, nil
}

// keychainToken reads the token from the keychain, and waits while it is locked.
func (c config) keychainToken(ctx context.Context) (string, error) {
	said := false
	for {
		cmd := exec.CommandContext(ctx, osascriptBin, "-l", "JavaScript", "-e", keychainState)
		cmd.Env = append(os.Environ(), "GC_KEYCHAIN="+c.Keychain)
		state, _ := cmd.Output()
		if strings.TrimSpace(string(state)) != "locked" {
			out, err := exec.CommandContext(ctx, securityBin, "find-generic-password", "-s", keychainService, "-a", c.Name, "-w", c.Keychain).Output()
			if t := strings.TrimSpace(string(out)); err == nil && tokenRe.MatchString(t) {
				return t, nil
			}
			var ex *exec.ExitError
			switch {
			case ctx.Err() != nil:
				return "", ctx.Err()
			case errors.As(err, &ex) && ex.ExitCode() == 44: // errSecItemNotFound
				return "", fmt.Errorf("the keychain %s has no token of this Mac", c.Keychain)
			case err == nil:
				return "", fmt.Errorf("the token in the keychain %s is not good", c.Keychain)
			case !errors.As(err, &ex) || ex.ExitCode() != 36: // 36: it is locked
				return "", fmt.Errorf("the keychain %s refused the token: %w", c.Keychain, err)
			}
		}
		if !said {
			said = true
			log.Printf("gc-host: the keychain is locked. The token is in it, so the host agent waits until you sign in on this Mac")
		}
		if !pause(ctx, tokenPause) {
			return "", ctx.Err()
		}
	}
}

// pause waits for d. It is false when ctx ended.
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// runAgent runs the agent until ctx ends or a retry cannot help. A Linux machine whose
// token is not good any more asks for a new one.
func (c config) runAgent(ctx context.Context, a *hostlink.Agent) error {
	if c.TokenStore == "" {
		return a.Run(ctx)
	}
	for {
		token, err := c.getToken(ctx, a)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		a.Token = token
		err = a.Run(ctx)
		if !errors.Is(err, hostlink.ErrRefused) || c.TokenStore == storeKeychain {
			return err
		}
		if err := os.Remove(c.TokenFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove the old token: %w", err)
		}
	}
}
