package multica

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// knownFacts is what the broker knows about the connection to Multica.
type knownFacts struct {
	now     time.Time
	began   time.Time     // the start of the broker
	changed time.Time     // the last change of the settings of the daemon (zero: none)
	down    time.Time     // the first check with no runtime online (zero: it was online)
	file    bool          // the settings are from files
	report  *DaemonReport // nil: the daemon did not report
	look    lookResult    // empty: no check with these settings yet
}

// verdict is what the facts mean.
type verdict struct {
	late    bool   // the time to bring the runtime online is over
	online  bool   // the runtime of this daemon is online
	refused bool   // the refusal of the daemon token counts
	fault   string // the error of the daemon that counts ("": none)
}

// judge has the rules for the time and for the errors. It has no texts for the
// person, except for an error that has no text.
func (f knownFacts) judge() (v verdict) {
	since := f.began
	times := []time.Time{f.changed, f.down}
	if f.report != nil {
		times = append(times, f.report.Since)
	}
	for _, t := range times {
		if t.After(since) {
			since = t
		}
	}
	v.late = f.now.Sub(since) >= startLimit

	// The error stays while the supervisor starts the daemon again. In the
	// first minutes of a broker, Multica can start also (after a start of the
	// computer), so an error tells nothing then.
	if f.report != nil {
		v.fault = f.report.LastError
		if f.report.State == "failed" && v.fault == "" {
			v.fault = "The Multica daemon failed."
		}
	}
	if v.fault != errDaemonToken && f.changed.IsZero() && f.now.Sub(f.began) < startLimit {
		v.fault = ""
	}

	// Before the daemon reports, a runtime that is online is the runtime of
	// this daemon only when the settings did not change.
	if f.look.spaces > 0 {
		if f.report == nil {
			v.online = f.changed.IsZero()
		} else {
			v.online = f.report.State == "running" && (f.report.DaemonID == "" || f.report.DaemonID == f.look.daemonID)
		}
	}

	// With file settings, the daemon can have a different token: a sign-in of
	// the person. Then a check of our token counts only when the daemon does
	// not work.
	v.refused = f.look.daemonCode != 0 && (!f.file || !v.online && (v.fault != "" || v.late))
	return v
}

// requestCause gives the cause of an error of a request to Multica as a fixed
// text. The error itself can have the address of Multica, and the steps go to
// agents also.
func requestCause(err error, limit time.Duration) string {
	var no *statusError
	var slow net.Error
	var name *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &no):
		return fmt.Sprintf("HTTP %d", no.Status)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &slow) && slow.Timeout():
		return "no answer in " + limitText(limit)
	case errors.As(err, &name):
		return "the name is not known"
	case errors.As(err, &cert):
		return "the TLS certificate is not good"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "the network has no way to it"
	}
	return "the request failed, or the answer is not from Multica"
}

// noAnswerText is the text for the person when Multica gives no good answer.
func noAnswerText(cause string) string { return "Multica does not answer: " + cause + "." }

// stepText gives a text of the daemon or of a request for a step: short, one
// line, and with no address.
func stepText(text string, cfg Config) string {
	// A text of the maximum length can end in a part of a name.
	if r := []rune(text); len(r) >= maxDaemonText {
		if cut := strings.LastIndexByte(text, ' '); cut > 0 {
			text = text[:cut] + " …"
		}
	}
	return safetext.Line(safetext.Addresses(safetext.Line(text, 4*textMax), cfg.BaseURL, cfg.AppURL), textMax)
}
