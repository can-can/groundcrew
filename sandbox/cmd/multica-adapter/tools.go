package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// syncTools copies every file in srcDir into dstDir with mode 0755 using a
// temporary file in dstDir and an atomic rename so running sandboxes continue
// using the old binary. Files with the same content and mode are not rewritten.
func syncTools(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("%s has no tool files", srcDir)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, name := range names {
		if err := copyTool(filepath.Join(srcDir, name), filepath.Join(dstDir, name)); err != nil {
			return err
		}
	}
	return nil
}

func copyTool(srcPath, dstPath string) error {
	same, err := sameTool(srcPath, dstPath)
	if err != nil {
		return err
	}
	if same {
		return nil
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dir, base := filepath.Dir(dstPath), filepath.Base(dstPath)
	tmp, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	ok = true
	return nil
}

// sameTool reports whether dstPath is a regular file with mode 0755 and the
// same bytes as srcPath, streaming in fixed chunks to keep memory small.
func sameTool(srcPath, dstPath string) (bool, error) {
	dstInfo, err := os.Stat(dstPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !dstInfo.Mode().IsRegular() || dstInfo.Mode().Perm() != 0o755 {
		return false, nil
	}
	srcInfo, err := os.Stat(srcPath)
	if err != nil {
		return false, err
	}
	if srcInfo.Size() != dstInfo.Size() {
		return false, nil
	}
	a, err := os.Open(srcPath)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, err := os.Open(dstPath)
	if err != nil {
		return false, err
	}
	defer b.Close()
	bufA, bufB := make([]byte, 32<<10), make([]byte, 32<<10)
	for {
		nA, errA := io.ReadFull(a, bufA)
		nB, errB := io.ReadFull(b, bufB)
		if nA != nB || !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		eofA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		eofB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		if eofA && eofB {
			return true, nil
		}
		if errA != nil && !eofA {
			return false, errA
		}
		if errB != nil && !eofB {
			return false, errB
		}
		if eofA != eofB {
			return false, nil
		}
	}
}
