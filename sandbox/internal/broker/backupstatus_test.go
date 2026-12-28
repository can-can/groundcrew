package broker

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeStatus(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "status.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var backupNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func statusJSON(backupAge, testAge time.Duration, backupOK, testOK string) string {
	return `{"backup":{"time":"` + backupNow.Add(-backupAge).Format(time.RFC3339) + `","ok":` + backupOK + `,"error":"","copy":"20261209T110000Z","bytes":4604},` +
		`"restore_test":{"time":"` + backupNow.Add(-testAge).Format(time.RFC3339) + `","ok":` + testOK + `,"error":"","copy":"20261209T100000Z"}}`
}

func TestReadBackupStatusGood(t *testing.T) {
	v := ReadBackupStatus(writeStatus(t, statusJSON(30*time.Minute, 3*time.Hour, "true", "true")), backupNow)
	if !v.On || v.Error != "" || v.Backup.Stale || v.RestoreTest.Stale {
		t.Fatalf("want a good view, got %+v", v)
	}
	if v.Backup.Copy != "20261209T110000Z" || v.Backup.Bytes != 4604 || !v.RestoreTest.OK {
		t.Fatalf("fields not read: %+v", v)
	}
}

func TestReadBackupStatusStale(t *testing.T) {
	v := ReadBackupStatus(writeStatus(t, statusJSON(2*time.Hour+time.Minute, 26*time.Hour+time.Minute, "true", "true")), backupNow)
	if !v.Backup.Stale || !v.RestoreTest.Stale {
		t.Fatalf("want the two stale, got %+v", v)
	}
	v = ReadBackupStatus(writeStatus(t, statusJSON(2*time.Hour-time.Minute, 26*time.Hour-time.Minute, "true", "true")), backupNow)
	if v.Backup.Stale || v.RestoreTest.Stale {
		t.Fatalf("want none stale just before the limits, got %+v", v)
	}
}

func TestReadBackupStatusFailedIsStale(t *testing.T) {
	v := ReadBackupStatus(writeStatus(t, statusJSON(time.Minute, time.Minute, "false", "false")), backupNow)
	if !v.Backup.Stale || !v.RestoreTest.Stale {
		t.Fatalf("a failed result must be stale, got %+v", v)
	}
}

func TestReadBackupStatusNoRestoreTestYet(t *testing.T) {
	p := writeStatus(t, `{"backup":{"time":"2026-12-09T11:30:00Z","ok":true,"error":"","copy":"c"},"restore_test":null}`)
	v := ReadBackupStatus(p, backupNow)
	if v.Error != "" || v.Backup.Stale || !v.RestoreTest.Stale {
		t.Fatalf("want a good backup and a stale test, got %+v", v)
	}
}

func TestReadBackupStatusMissing(t *testing.T) {
	v := ReadBackupStatus(filepath.Join(t.TempDir(), "none.json"), backupNow)
	if !v.On || v.Error != "No backup status" {
		t.Fatalf("got %+v", v)
	}
}

func TestReadBackupStatusNotJSON(t *testing.T) {
	v := ReadBackupStatus(writeStatus(t, "{half"), backupNow)
	if !v.On || v.Error != "No backup status" {
		t.Fatalf("got %+v", v)
	}
}

func TestReadBackupStatusOff(t *testing.T) {
	if v := ReadBackupStatus("", backupNow); v.On {
		t.Fatalf("want off, got %+v", v)
	}
}

func TestReadDoctorStatus(t *testing.T) {
	dir := t.TempDir()
	st := filepath.Join(dir, "status.json")
	put := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "doctor.json"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// No backup status file in the settings: no health check line.
	if v := ReadDoctorStatus("", backupNow); v.On {
		t.Fatalf("%+v", v)
	}
	// The script did not run yet.
	if v := ReadDoctorStatus(st, backupNow); !v.On || !v.Time.IsZero() || !v.Stale {
		t.Fatalf("no file: %+v", v)
	}
	put(`{"time":"` + backupNow.Add(-20*time.Minute).Format(time.RFC3339) + `","problems":[]}`)
	if v := ReadDoctorStatus(st, backupNow); !v.OK || v.Stale || len(v.Problems) != 0 {
		t.Fatalf("good: %+v", v)
	}
	put(`{"time":"` + backupNow.Add(-20*time.Minute).Format(time.RFC3339) + `","problems":["image missing: x","setup: different"]}`)
	if v := ReadDoctorStatus(st, backupNow); v.OK || v.Stale || len(v.Problems) != 2 {
		t.Fatalf("problems: %+v", v)
	}
	put(`{"time":"` + backupNow.Add(-3*time.Hour).Format(time.RFC3339) + `","problems":[]}`)
	if v := ReadDoctorStatus(st, backupNow); !v.Stale {
		t.Fatalf("old: %+v", v)
	}
	put(`not json`)
	if v := ReadDoctorStatus(st, backupNow); !v.Stale || v.OK {
		t.Fatalf("bad file: %+v", v)
	}
}
