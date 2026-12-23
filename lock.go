package main

import (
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
	err := os.Rename(tmp, path)
	// Windows refuses while another process is reading the file.
	for i := 0; err != nil && runtime.GOOS == "windows" && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
		err = os.Rename(tmp, path)
	}
	return err
}
