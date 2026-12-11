package main

import "syscall"

// freeSpace returns the bytes left for the server on the disk holding dir:
// those an unprivileged process may still use.
func freeSpace(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}
