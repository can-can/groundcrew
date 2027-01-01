package broker

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ValidateRelayURL checks the address of the relay of a platform: http or https, a
// host, a port in 1-65535 (or the scheme default), no user info and no path. The
// network policy allow rule and the address in the sandbox come from it.
func ValidateRelayURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("relay URL %q: %w", s, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("relay URL %q: scheme must be http or https", s)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("relay URL %q: no host", s)
	}
	if u.User != nil {
		return fmt.Errorf("relay URL %q: user info is not allowed", s)
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("relay URL %q: path, query and fragment are not allowed", s)
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("relay URL %q: bad port %q", s, p)
		}
	} else if _, _, err := net.SplitHostPort(u.Host); err == nil {
		return fmt.Errorf("relay URL %q: empty port", s)
	}
	return nil
}

// CheckSecrets opens each secret file the broker reads and writes one line
// per file ("<name>: ok" or "<name>: FAIL <reason>"). It never writes a value.
// No file is necessary: the store has the secrets, and the tokens between the
// containers are only in memory. The files of a person and of an older version are
// checked when they are there.
func CheckSecrets(dir string, w io.Writer) error {
	var names []string
	for _, n := range []string{"broker_token", "claude_oauth_token", "gh_pat", "store_key"} {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			names = append(names, n)
		}
	}
	for _, form := range []string{"gh_pat_*", "adapter_*_token"} {
		files, _ := filepath.Glob(filepath.Join(dir, form)) // sorted
		for _, p := range files {
			names = append(names, filepath.Base(p))
		}
	}
	var errs []error
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		switch {
		case err != nil:
			reason := "cannot read"
			if errors.Is(err, os.ErrNotExist) {
				reason = "missing"
			} else if errors.Is(err, os.ErrPermission) {
				reason = "permission denied"
			}
			fmt.Fprintf(w, "%s: FAIL %s\n", n, reason)
			errs = append(errs, fmt.Errorf("%s: %s", n, reason))
		case strings.TrimSpace(string(b)) == "":
			fmt.Fprintf(w, "%s: FAIL empty\n", n)
			errs = append(errs, fmt.Errorf("%s: empty", n))
		case strings.HasPrefix(n, "adapter_") && len(strings.TrimSpace(string(b))) < adapterTokenMin:
			fmt.Fprintf(w, "%s: FAIL shorter than %d characters\n", n, adapterTokenMin)
			errs = append(errs, fmt.Errorf("%s: too short", n))
		default:
			fmt.Fprintf(w, "%s: ok\n", n)
		}
	}
	return errors.Join(errs...)
}
