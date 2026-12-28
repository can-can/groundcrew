package broker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// The limits after which the page shows a backup result as a problem.
const (
	backupMaxAge      = 2 * time.Hour
	restoreTestMaxAge = 26 * time.Hour
)

// BackupResult is one result in the status file of the backup container
// (backup/lib.sh, write_status).
type BackupResult struct {
	Time  time.Time `json:"time"`
	OK    bool      `json:"ok"`
	Error string    `json:"error"`
	Copy  string    `json:"copy"`
	Bytes int64     `json:"bytes,omitempty"`
	// Stale is set by the broker: the result failed or is too old.
	Stale bool `json:"stale"`
}

// BackupView is the backup part of the page state.
type BackupView struct {
	On          bool         `json:"on"`    // false: no status file in the settings
	Error       string       `json:"error"` // the file is missing or is not JSON
	Backup      BackupResult `json:"backup"`
	RestoreTest BackupResult `json:"restore_test"`
}

// ReadBackupStatus reads the status file. It never fails: a file that is
// missing or bad gives a view with Error set.
func ReadBackupStatus(path string, now time.Time) BackupView {
	if path == "" {
		return BackupView{}
	}
	v := BackupView{On: true}
	b, err := os.ReadFile(path)
	if err != nil {
		v.Error = "No backup status"
		return v
	}
	var f struct {
		Backup      *BackupResult `json:"backup"`
		RestoreTest *BackupResult `json:"restore_test"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		v.Error = "No backup status"
		return v
	}
	if f.Backup != nil {
		v.Backup = *f.Backup
	}
	if f.RestoreTest != nil {
		v.RestoreTest = *f.RestoreTest
	}
	v.Backup.Stale = !v.Backup.OK || now.Sub(v.Backup.Time) > backupMaxAge
	v.RestoreTest.Stale = !v.RestoreTest.OK || now.Sub(v.RestoreTest.Time) > restoreTestMaxAge
	return v
}

// doctorMaxAge: scripts/doctor.sh runs each hour (scripts/doctor-timer.sh).
const doctorMaxAge = 2 * time.Hour

// DoctorView is the last result of scripts/doctor.sh (images, services,
// daemon, setup files, execd source). The script writes doctor.json next to
// the backup status file; the broker has no access to Docker.
type DoctorView struct {
	On       bool      `json:"on"`
	Time     time.Time `json:"time"` // zero: no result yet
	OK       bool      `json:"ok"`
	Problems []string  `json:"problems"`
	Stale    bool      `json:"stale"` // no result, or older than 2 hours
}

// ReadDoctorStatus reads doctor.json in the folder of the backup status file.
func ReadDoctorStatus(backupStatusFile string, now time.Time) DoctorView {
	if backupStatusFile == "" {
		return DoctorView{Problems: []string{}}
	}
	v := DoctorView{On: true, Stale: true, Problems: []string{}}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(backupStatusFile), "doctor.json"))
	if err != nil {
		return v
	}
	var f struct {
		Time     time.Time `json:"time"`
		Problems []string  `json:"problems"`
	}
	if json.Unmarshal(b, &f) != nil || f.Time.IsZero() {
		return v
	}
	v.Time, v.OK, v.Stale = f.Time, len(f.Problems) == 0, now.Sub(f.Time) > doctorMaxAge
	if f.Problems != nil {
		v.Problems = f.Problems
	}
	return v
}
