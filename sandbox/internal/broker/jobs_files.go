package broker

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The results of a job are in the work folder of its task. A program in the sandbox can
// change all that is in this folder, at any time: it can put a link or a pipe at each
// name, also at a folder on the way. So the broker uses no path into a work folder. It
// opens the folder that the sandbox cannot replace, and all names after that are names
// below it (os.Root): a link does not lead out of it.

// jobLogFile is the log of a job in its results folder.
const jobLogFile = "log.txt"

// taskRoot opens the mount folder that has the folder of a task of k. The sandbox cannot
// change the path to the mount folder, only what is in it. rel is the way from there to
// folder.
func taskRoot(k key.Key, folder, workRoot string) (root *os.Root, rel string, err error) {
	// The same check as for the mounts of a run.
	mount, err := mountFor(k, folder, filepath.Clean(cmp.Or(workRoot, "/work")), filepath.EvalSymlinks)
	if err != nil {
		return nil, "", err
	}
	if rel, err = filepath.Rel(mount.MountPath, folder); err != nil {
		return nil, "", err
	}
	root, err = os.OpenRoot(mount.MountPath)
	return root, rel, err
}

// openTaskFolder opens a folder of a task of k that is there.
func openTaskFolder(k key.Key, folder, workRoot string) (*os.Root, error) {
	if k.Kind == key.KindMacCheck || !within(filepath.Clean(folder), filepath.Clean(cmp.Or(workRoot, "/work"))) {
		return os.OpenRoot(folder) // the broker's own folder: no sandbox has it
	}
	root, rel, err := taskRoot(k, folder, workRoot)
	if err != nil || rel == "." {
		return root, err
	}
	defer root.Close()
	return openFolderIn(root, rel)
}

// openFolderIn opens the folder rel in root. An open of a pipe waits for its other side.
// With "/." the folder is not the last part of the path, so the system opens it only as a
// folder.
func openFolderIn(root *os.Root, rel string) (*os.Root, error) { return root.OpenRoot(rel + "/.") }

// files opens the results folder of the job.
func (jr *jobRun) files() (*os.Root, error) {
	return openTaskFolder(jr.grant.Key, jr.dir, jr.workRoot)
}

// createFile makes a file in the results folder of the job.
func (jr *jobRun) createFile(name string) (*os.File, error) {
	files, err := jr.files()
	if err != nil {
		return nil, err
	}
	defer files.Close()
	return createRegular(files, name, jr.grant.UID, jr.grant.GID)
}

// openRegular opens a file to read it. It does not wait for a pipe, and only a regular
// file is good.
func openRegular(root *os.Root, name string) (*os.File, error) {
	return regular(root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0))
}

// createRegular opens an empty file to write it, with the same rules as openRegular.
func createRegular(root *os.Root, name string, uid, gid int) (*os.File, error) {
	f, err := regular(root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NONBLOCK, 0o644))
	if err == nil {
		_ = f.Chown(uid, gid)
	}
	return f, err
}

func regular(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a file", f.Name())
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// makeFolder makes the folder name in root for uid. It is good when a folder is there.
func makeFolder(root *os.Root, name string, uid, gid int) error {
	err := root.Mkdir(name, 0o755)
	if err == nil {
		_ = root.Lchown(name, uid, gid)
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	st, err := root.Stat(name)
	if err == nil && !st.IsDir() {
		err = fmt.Errorf("refusing to write under %s: not a folder", filepath.Join(root.Name(), name))
	}
	return err
}

// makeJobDir makes .macos-jobs/<id> in the work folder.
func makeJobDir(work *os.Root, id string, uid, gid int) error {
	if !jobIDRe.MatchString(id) {
		return errors.New("bad job id")
	}
	if err := makeFolder(work, jobsDirName, uid, gid); err != nil {
		return err
	}
	return makeFolder(work, filepath.Join(jobsDirName, id), uid, gid)
}
