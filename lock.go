package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// lockFile waits until this process alone holds path, for a read-change-write
// of the files it guards. The system drops the lock if the process dies.
func lockFile(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockHandle(f); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// replaceFile writes data to path in one step, so readers see the old or the
// new content. Call it with the file's lock held.
func replaceFile(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return renameFile(tmp, path)
}

// readShared is os.ReadFile for a file that replaceFile writes. It tries again
// for a second on Windows, which refuses while the file is being replaced.
func readShared(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	for i := 0; err != nil && !errors.Is(err, os.ErrNotExist) && runtime.GOOS == "windows" && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
		b, err = os.ReadFile(path)
	}
	return b, err
}

// renameFile is os.Rename, trying again for a second on Windows, which refuses
// while another process (or a virus scanner) has the file open.
func renameFile(from, to string) error {
	err := os.Rename(from, to)
	for i := 0; err != nil && runtime.GOOS == "windows" && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
		err = os.Rename(from, to)
	}
	return err
}
