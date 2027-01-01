package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func readSecretLine(in io.Reader) (string, error) {
	r := bufio.NewReader(io.LimitReader(in, 4096))
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(line) == "" {
		return "", errors.New("empty input on stdin")
	}
	return line, nil
}

func decodeAPIError(status int, raw []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		return fmt.Errorf("HTTP %d: %s", status, e.Error)
	}
	return fmt.Errorf("HTTP %d", status)
}

// unlockCmd unlocks the broker secret store over the local Unix socket,
// reading the key, passphrase, or recovery code from stdin (never CLI flags).
func unlockCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("unlock", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	source := fs.String("source", "", "key custody source: mac_keychain, linux_tpm, or passphrase")
	initNew := fs.Bool("init", false, "initialize an empty secret store with this key")
	passphrase := fs.Bool("passphrase", false, "read a passphrase from stdin to unlock")
	passSetup := fs.Bool("passphrase-setup", false, "read a new passphrase from stdin to initialize or migrate")
	recovery := fs.Bool("recovery", false, "read a recovery code from stdin to unlock")
	returnKey := fs.Bool("return-key", false, "with --recovery: print the recovered 64-hex key on stdout")
	_ = fs.Parse(args)

	secret, err := readSecretLine(in)
	if err != nil {
		return fmt.Errorf("unlock: %w", err)
	}

	var path string
	var payload any
	switch {
	case *passSetup:
		path = "/api/unlock/passphrase/setup"
		payload = map[string]string{"passphrase": secret}
	case *passphrase:
		path = "/api/unlock/passphrase"
		payload = map[string]string{"passphrase": secret}
	case *recovery:
		path = "/api/unlock/recovery"
		payload = map[string]any{"code": strings.TrimSpace(secret), "return_key": *returnKey}
	default:
		path = "/api/unlock"
		payload = map[string]any{"key": strings.TrimSpace(secret), "source": *source, "init": *initNew}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodPost, path, bytes.NewReader(body), 30*time.Second)
	if err != nil {
		return fmt.Errorf("unlock: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("unlock: %w", err)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("unlock: %w", decodeAPIError(resp.StatusCode, raw))
	}
	if *recovery && *returnKey {
		var ans struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &ans); err != nil || ans.Key == "" {
			return errors.New("unlock: broker did not return the recovered key")
		}
		_, err = fmt.Fprintln(out, ans.Key)
		return err
	}
	return nil
}

// unlockStatusCmd prints the JSON lock status from GET /api/unlock/status.
func unlockStatusCmd(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("unlock-status", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	_ = fs.Parse(args)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodGet, "/api/unlock/status", nil, 15*time.Second)
	if err != nil {
		return fmt.Errorf("unlock-status: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("unlock-status: %w", err)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("unlock-status: %w", decodeAPIError(resp.StatusCode, raw))
	}
	_, err = out.Write(raw)
	return err
}

// unlockHostStatusCmd reports host keychain/TPM status to the broker.
func unlockHostStatusCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("unlock-host-status", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	errCode := fs.String("error", "", "host error code: keychain_refused, keychain_missing, tpm_failed, or empty")
	detail := fs.String("detail", "", "short diagnostic detail (no secrets)")
	_ = fs.Parse(args)
	body, _ := json.Marshal(map[string]string{"error": *errCode, "detail": *detail})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodPost, "/api/unlock/host-status", bytes.NewReader(body), 15*time.Second)
	if err != nil {
		return fmt.Errorf("unlock-host-status: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("unlock-host-status: %w", decodeAPIError(resp.StatusCode, raw))
	}
	return nil
}

// unlockRotateCmd drives Step 4 master key rotation (--begin, --commit, --abort).
func unlockRotateCmd(ctx context.Context, args []string, in io.Reader) error {
	fs := flag.NewFlagSet("unlock-rotate", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	begin := fs.Bool("begin", false, "read new 64-hex key from stdin and re-encrypt store")
	commit := fs.Bool("commit", false, "commit pending rotation and record --source")
	abort := fs.Bool("abort", false, "abort pending rotation")
	source := fs.String("source", "", "the secure storage that has the new key, for --begin and --commit")
	_ = fs.Parse(args)

	var path string
	var body []byte
	switch {
	case *begin:
		if *source == "" {
			return errors.New("unlock-rotate: --begin requires --source")
		}
		k, err := readSecretLine(in)
		if err != nil {
			return fmt.Errorf("unlock-rotate: %w", err)
		}
		path = "/api/unlock/rotate/begin"
		body, _ = json.Marshal(map[string]string{"key": strings.TrimSpace(k), "source": *source})
	case *commit:
		if *source == "" {
			return errors.New("unlock-rotate: --commit requires --source")
		}
		path = "/api/unlock/rotate/commit"
		body, _ = json.Marshal(map[string]string{"source": *source})
	case *abort:
		path = "/api/unlock/rotate/abort"
		body = []byte("{}")
	default:
		return errors.New("usage: sandbox-broker unlock-rotate --begin --source SOURCE | --commit --source SOURCE | --abort")
	}

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodPost, path, bytes.NewReader(body), 60*time.Second)
	if err != nil {
		return fmt.Errorf("unlock-rotate: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("unlock-rotate: %w", decodeAPIError(resp.StatusCode, raw))
	}
	return nil
}

// printKey asks the local broker for a key and prints it for the script that called.
func printKey(ctx context.Context, sock, base, method, path, name string, out io.Writer) error {
	resp, err := localDo(ctx, sock, base, method, path, nil, 30*time.Second)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s: %w", name, decodeAPIError(resp.StatusCode, raw))
	}
	var ans struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &ans); err != nil || ans.Key == "" {
		return fmt.Errorf("%s: the broker gave no key", name)
	}
	_, err = fmt.Fprintln(out, ans.Key)
	return err
}

// unlockKeyCmd prints the key of the open store, so that the unlock service of this
// computer can save it in the secure storage.
func unlockKeyCmd(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("unlock-key", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	_ = fs.Parse(args)
	return printKey(ctx, *sock, *base, http.MethodGet, "/api/unlock/key", "unlock-key", out)
}

// connectorKeyCmd gets or sets OpenConnector's encryption key over the local socket.
func connectorKeyCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("connector-key", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	get := fs.Bool("get", false, "print the current 64-hex connector encryption key to stdout")
	next := fs.Bool("next", false, "print the new key for a rotation; the store keeps it until --set")
	set := fs.Bool("set", false, "read a new 64-hex connector encryption key from stdin and save it")
	_ = fs.Parse(args)

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch {
	case *get:
		return printKey(ctx, *sock, *base, http.MethodGet, "/api/unlock/connector-key", "connector-key", out)
	case *next:
		return printKey(ctx, *sock, *base, http.MethodPost, "/api/unlock/connector-key/next", "connector-key", out)
	case *set:
		k, err := readSecretLine(in)
		if err != nil {
			return fmt.Errorf("connector-key: %w", err)
		}
		body, _ := json.Marshal(map[string]string{"key": strings.TrimSpace(k)})
		resp, err := localDo(ctx, *sock, *base, http.MethodPost, "/api/unlock/connector-key", bytes.NewReader(body), 30*time.Second)
		if err != nil {
			return fmt.Errorf("connector-key: %w", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if resp.StatusCode >= 400 {
			return fmt.Errorf("connector-key: %w", decodeAPIError(resp.StatusCode, raw))
		}
		return nil
	default:
		return errors.New("usage: sandbox-broker connector-key --get | --next | --set")
	}
}

// unlockFinalizeCmd runs Step 5 verification, imports hand files, drops legacy
// plain files immediately, and prints the verified JSON summary.
func unlockFinalizeCmd(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("unlock-finalize", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	_ = fs.Parse(args)
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodPost, "/api/unlock/finalize", strings.NewReader("{}"), 60*time.Second)
	if err != nil {
		return fmt.Errorf("unlock-finalize: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("unlock-finalize: %w", err)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("unlock-finalize: %w", decodeAPIError(resp.StatusCode, raw))
	}
	_, err = out.Write(raw)
	return err
}
