package broker

import (
	"fmt"
	"slices"
	"time"
)

// The sandbox image is large. A new installation starts its services first, and gets
// the sandbox image while the person makes the first steps in the portal. The install
// tells the broker with the host checks how far it is.

// downloadQuiet is the time with no report after which the download counts as
// stopped. The install reports each 3 seconds.
const downloadQuiet = 90 * time.Second

// DownloadReport is what the install tells about the download of the sandbox image.
type DownloadReport struct {
	Done    int64     `json:"done"` // bytes
	Total   int64     `json:"total"`
	Stopped bool      `json:"stopped,omitempty"`
	At      time.Time `json:"at"` // the broker sets it
}

// DownloadView is the download of the sandbox image, for the portal.
type DownloadView struct {
	Percent int    `json:"percent"`
	State   string `json:"state"` // running, stopped
}

func (d *DownloadReport) view(now time.Time) *DownloadView {
	if d == nil {
		return nil
	}
	v := &DownloadView{State: "running"}
	if d.Total > 0 {
		v.Percent = int(100 * min(max(d.Done, 0), d.Total) / d.Total)
	}
	if d.Stopped || now.Sub(d.At) > downloadQuiet {
		v.State = "stopped"
	}
	return v
}

func (v DownloadView) text() string {
	if v.State == "stopped" {
		return fmt.Sprintf("The download of the sandbox stopped at %d%%.", v.Percent)
	}
	if v.Percent == 100 {
		return "The download is complete. The programs go into the sandbox."
	}
	return fmt.Sprintf("The sandbox downloads: %d%%.", v.Percent)
}

// nextDownload gives the download that the checks h leave. before is the one of the
// earlier checks: checks with no download ("groundcrew info") do not end it.
func (h *HostChecks) nextDownload(before *DownloadReport, now time.Time) *DownloadReport {
	done := slices.ContainsFunc(h.Steps, func(s StepView) bool { return s.ID == stepImages && s.State == stepDone })
	switch {
	case done:
		return nil
	case h.Download == nil:
		return before
	}
	d := *h.Download
	d.At = now
	return &d
}

// host gives the last host checks (empty: there are none). It is safe with s.mu held
// when the state was loaded before.
func (s *OnboardingService) host() *HostChecks {
	if h := s.lastHost.Load(); h != nil {
		return h
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s.lastHost.Load()
}

// Ready tells if a sandbox can start and has the program. The error is errBusy with
// the text for the person. program "": each sandbox.
func (s *OnboardingService) Ready(program string) error {
	h := s.host()
	d := h.Download.view(s.now())
	switch {
	case d != nil && d.State == "stopped":
		return errBusy("The download of the sandbox stopped. On the Docker host, run: " + s.A.Commands.Install())
	case d != nil:
		return errBusy(d.text() + " This can start when the sandbox is ready.")
	case slices.Contains(h.Missing, program):
		return errBusy(program + " is not in the sandbox. On the Docker host, run: " + s.A.Commands.Update())
	}
	return nil
}

// Missing gives the programs that the install could not get. The sandbox does not
// have them.
func (s *OnboardingService) Missing() []string { return s.host().Missing }
