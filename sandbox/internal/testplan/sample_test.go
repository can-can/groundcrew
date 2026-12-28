package testplan

import "testing"

// The sample app of the check of a Mac is in macos/sample, at the root of the
// repository. Its plan must load there.
func TestSamplePlan(t *testing.T) {
	p, err := Load("../../..", "macos/sample/plan.yml")
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, e := range p.Tests {
		n[e.Kind()]++
		if e.Kind() == "maestro" && !e.Film {
			t.Errorf("%s: film is not true", e.Name)
		}
	}
	if len(p.Tests) != 2 || n["xctest"] != 1 || n["maestro"] != 1 {
		t.Errorf("tests = %v, want one xctest and one maestro", n)
	}
	if len(p.Devices) != 1 || p.Devices["iphone"].Family != IPhone {
		t.Errorf("devices = %v, want one iPhone", p.Devices)
	}
}
