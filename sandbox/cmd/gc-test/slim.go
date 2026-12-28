package main

import (
	"context"
	"slices"

	"github.com/mobai-app/simslim"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// slimmer turns off the background services of iOS that a plan does not need.
// A Simulator starts about 250 processes, and after each start they use all
// CPUs for minutes. With simslim it has about 100, and a third of the memory.
//
// simslim writes the list of the services while the Simulator is off, so also
// the first start is a small one. The list belongs to the Simulator: it stays
// after an erase, and each start of the runner sets it again, because the
// next plan at this place can need different services.
type slimmer struct {
	full    bool // all services on
	profile simslim.Profile
}

// Single services that stay on in each plan: they are for one function of an
// app (Live Activities, speech), and the rest of their group is large.
var keptLabels = []string{"com.apple.liveactivitiesd", "com.apple.corespeechd"}

// pushLabel is the push service. In a VM it gets no connection to Apple: it
// tries again about 9 times each second, with no pause, and never gets a
// token. So it only uses the CPU (it and the log service: more than one CPU),
// and it is off, although StoreKit in the same group is on. A plan that names
// the group has it on.
const pushLabel = "com.apple.apsd"

func newSlimmer(services []string) slimmer {
	s := slimmer{full: slices.Contains(services, testplan.AllServices),
		profile: simslim.Profile{ExceptCategories: map[string]bool{}, Keep: map[string]bool{}}}
	for _, g := range slices.Concat(testplan.KeptServices, services) {
		s.profile.ExceptCategories[g] = true
	}
	for _, l := range keptLabels {
		s.profile.Keep[l] = true
	}
	if c, ok := simslim.CategoryByID("store"); ok && !slices.Contains(services, "store") {
		delete(s.profile.ExceptCategories, "store")
		for _, l := range c.Labels {
			if l != pushLabel {
				s.profile.Keep[l] = true
			}
		}
	}
	return s
}

// off is the number of services that are off.
func (s slimmer) off() int {
	if s.full {
		return 0
	}
	return len(s.profile.Desired())
}

func (s slimmer) room() int {
	if s.full {
		return simRoom
	}
	return slimSimRoom
}

// boot starts the Simulator with the services of the plan, and reads back
// that they are as they must be.
func (s slimmer) boot(ctx context.Context, udid string) error {
	ctx, cancel := context.WithTimeout(ctx, bootLimit)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		var err error
		if s.full {
			_, err = simslim.DisableSlim(ctx, "", udid, nil)
		} else {
			_, err = simslim.EnableSlim(ctx, "", udid, s.profile, nil)
		}
		done <- err
	}()
	// After a cancel, a child of xcrun can keep the call open until the
	// Simulator is on. The runner does not wait for it: it turns the Simulator
	// off, and that ends the child.
	select {
	case err := <-done:
		if err != nil && ctx.Err() != nil {
			return ctx.Err() // the cause of the error
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *runner) servicesOff(d *device) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.res.Devices {
		if x.Name == d.name {
			return x.ServicesOff
		}
	}
	return 0
}

// slimmed puts the number of services that are off in the report.
func (r *runner) slimmed(d *device, off int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.res.Devices {
		if r.res.Devices[i].Name == d.name {
			r.res.Devices[i].ServicesOff = off
		}
	}
}
