package duckstore

import "os"

// syncFile flushes a file to disk. FlushFileBuffers needs write access, which
// os.Open does not ask for. A directory can't be flushed this way on Windows,
// so for one it does nothing: a rename or removal then relies on NTFS's own
// journal.
func syncFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
