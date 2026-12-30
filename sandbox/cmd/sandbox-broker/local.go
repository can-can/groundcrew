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
	"net"
	"net/http"
	"strings"
	"time"
)

// defaultAdminSocket is the local Unix socket inside the broker container for
// owner commands (portal-link, status, mac-join, helper-wait, api, ...). It
// lives in /tmp (not in any Docker volume and not on any TCP port).
const defaultAdminSocket = "/tmp/groundcrew-admin/admin.sock"

type closeIdleBody struct {
	io.ReadCloser
	tr *http.Transport
}

func (c closeIdleBody) Close() error {
	err := c.ReadCloser.Close()
	c.tr.CloseIdleConnections()
	return err
}

// localDo sends an HTTP request to the broker's local admin socket, or to base
// when --url is given explicitly (for tests or --admin-open).
func localDo(ctx context.Context, sock, base, method, path string, body io.Reader, timeout time.Duration) (*http.Response, error) {
	tr := &http.Transport{}
	urlBase := strings.TrimRight(base, "/")
	if urlBase == "" {
		urlBase = "http://broker"
		tr.DialContext = func(dctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(dctx, "unix", sock)
		}
	}
	rq, err := http.NewRequestWithContext(ctx, method, urlBase+path, body)
	if err != nil {
		tr.CloseIdleConnections()
		return nil, err
	}
	rq.Header.Set("X-Broker-Page", "1")
	if body != nil {
		rq.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Transport: tr, Timeout: timeout}).Do(rq)
	if err != nil {
		tr.CloseIdleConnections()
		return nil, err
	}
	resp.Body = closeIdleBody{ReadCloser: resp.Body, tr: tr}
	return resp, nil
}

// apiCmd sends one request to the broker's portal API over the local socket.
// Replaces scripts that used Authorization: Bearer with the old owner key.
func apiCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("api", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	data := fs.String("data", "", "JSON request body (-: stdin)")
	_ = fs.Parse(args)
	if fs.NArg() != 2 {
		return errors.New("usage: sandbox-broker api [--socket path] [--url URL] [--data JSON|-] METHOD PATH")
	}
	method := strings.ToUpper(fs.Arg(0))
	path := fs.Arg(1)
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete:
	default:
		return fmt.Errorf("api: unsupported method %q", method)
	}
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("api: path %q must start with /", path)
	}
	var body io.Reader
	switch *data {
	case "":
	case "-":
		body = in
	default:
		body = strings.NewReader(*data)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, method, path, body, 30*time.Second)
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("api: %w", err)
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			return fmt.Errorf("api: HTTP %d: %s", resp.StatusCode, e.Error)
		}
		return fmt.Errorf("api: HTTP %d", resp.StatusCode)
	}
	_, err = out.Write(raw)
	return err
}

// approveCmd permits a waiting 6-character sign-in code from another computer.
// With no code argument, it reads codes interactively from in until one
// succeeds or an empty line / EOF ends the prompt.
func approveCmd(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("approve", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	_ = fs.Parse(args)
	if fs.NArg() > 1 {
		return errors.New("usage: sandbox-broker approve [--socket path] [--url URL] [CODE]")
	}
	permit := func(code string) (string, error) {
		payload, _ := json.Marshal(map[string]string{"code": code})
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		resp, err := localDo(pctx, *sock, *base, http.MethodPost, "/api/sign-in/requests/permit", bytes.NewReader(payload), 15*time.Second)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		var ans struct {
			Browser string `json:"browser"`
			Error   string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&ans)
		if resp.StatusCode != http.StatusOK {
			if ans.Error != "" {
				return "", errors.New(ans.Error)
			}
			return "", fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if ans.Browser == "" {
			ans.Browser = "The other browser"
		}
		return ans.Browser, nil
	}
	if fs.NArg() == 1 {
		who, err := permit(fs.Arg(0))
		if err != nil {
			return fmt.Errorf("approve: %w", err)
		}
		_, err = fmt.Fprintf(out, "%s is signed in.\n", who)
		return err
	}
	sc := bufio.NewScanner(in)
	for {
		_, _ = fmt.Fprint(out, "Other computer: type its code here (or press Enter to close): ")
		if !sc.Scan() {
			return nil
		}
		code := strings.TrimSpace(sc.Text())
		if code == "" {
			return nil
		}
		who, err := permit(code)
		if err != nil {
			_, _ = fmt.Fprintf(out, "%s\n", err)
			continue
		}
		_, err = fmt.Fprintf(out, "%s is signed in.\n", who)
		return err
	}
}
