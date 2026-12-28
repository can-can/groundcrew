package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const (
	// localAgy and localGrok answer the daemon probes (no task env).
	localAgy      = "/usr/local/bin/agy"
	localGrok     = "/usr/local/bin/grok"
	configRootMsg = "agy-shim: MULTICA_TASK_CONFIG_ROOT must be under /work/ (the daemon sets it to the task config folder)"
	agyLogSubdir  = "gc-agy"
)

// workPrefix is the shared work mount (replaced in tests).
var workPrefix = "/work/"

func validTaskConfigRoot(d string) bool {
	if d == "" {
		return false
	}
	c := filepath.Clean(d)
	return strings.HasPrefix(c, workPrefix) && len(c) > len(workPrefix)
}

// localCLI returns the local binary that answers the probes of prog.
func localCLI(prog string) string {
	if prog == wire.ProgramAgy {
		return localAgy
	}
	return localGrok
}

// rewriteAgyLogFile moves the daemon's --log-file into the shared work
// mount: <configRoot>/gc-agy/<base name>. The daemon path is in the agent
// /tmp, which the sandbox does not have. It returns the new args, the new
// path and the daemon path. With no --log-file, both paths are empty.
func rewriteAgyLogFile(args []string, configRoot string) (newArgs []string, sandboxLog, daemonLog string, err error) {
	out := make([]string, len(args))
	copy(out, args)
	move := func(v string) (string, error) {
		b := filepath.Base(v)
		if v == "" || b == "." || b == "/" || b == ".." {
			return "", fmt.Errorf("--log-file %q has no file name", v)
		}
		daemonLog = v
		sandboxLog = filepath.Join(configRoot, agyLogSubdir, b)
		return sandboxLog, nil
	}
	for i := 0; i < len(out); i++ {
		a := out[i]
		switch {
		case a == "--log-file":
			if i+1 >= len(out) {
				return nil, "", "", errors.New("--log-file has no value")
			}
			v, err := move(out[i+1])
			if err != nil {
				return nil, "", "", err
			}
			out[i+1] = v
			i++
		case strings.HasPrefix(a, "--log-file="):
			v, err := move(strings.TrimPrefix(a, "--log-file="))
			if err != nil {
				return nil, "", "", err
			}
			out[i] = "--log-file=" + v
		}
	}
	return out, sandboxLog, daemonLog, nil
}

// agyLogMax is the most bytes copyBackAgyLog copies (replaced in tests).
var agyLogMax int64 = 8 << 20

// realDir reports a dir that is not a symlink.
func realDir(p string) (os.FileInfo, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a real dir", p)
	}
	return st, nil
}

// copyBackAgyLog copies the sandbox log to the daemon path (mode 0600) and
// deletes the sandbox copy. A missing sandbox log is not an error.
// The sandbox can write the log dir, so the log is not trusted: the shim
// follows no symlink, copies only a regular file, and copies at most
// agyLogMax bytes. A cut log is copied, and the error says it was cut.
func copyBackAgyLog(sandboxLog, daemonLog string) error {
	dir := filepath.Dir(sandboxLog)
	if _, err := realDir(filepath.Dir(dir)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	dst, err := realDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	// O_NONBLOCK: a FIFO does not block the open.
	src, err := os.OpenFile(sandboxLog, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", sandboxLog)
	}
	// The dir must still be the same real dir after the open.
	if again, err := realDir(dir); err != nil || !os.SameFile(dst, again) {
		return fmt.Errorf("%s changed during the copy", dir)
	}
	f, err := os.OpenFile(daemonLog, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// The daemon file can exist already with another mode.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	n, err := io.Copy(f, io.LimitReader(src, agyLogMax))
	if err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Remove(sandboxLog); err != nil {
		return err
	}
	if st.Size() > n {
		return fmt.Errorf("log cut to the first %d bytes (size %d)", n, st.Size())
	}
	return nil
}
