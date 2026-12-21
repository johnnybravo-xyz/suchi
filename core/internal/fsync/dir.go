// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

// Package fsync persists directory entries on filesystems that support it.
package fsync

import "os"

// Dir flushes changes to the names in path, not the contents of its files.
func Dir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
