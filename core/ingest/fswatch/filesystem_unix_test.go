//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later

package fswatch

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestScanSkipsOtherDevices(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "bill.txt"), []byte("bill"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Reading this sidecar would record a blocked observation.
	if err := os.WriteFile(filepath.Join(source, "bill.json"), []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	watcher, database := newScannerTestWatcher(t, source, true)
	root, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rootInfo, err := root.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := root.Stat("bill.txt")
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a mount without privileges. First the file is on another
	// device, then only its sidecar is. Neither should reach intake.
	fileInfo.Sys().(*syscall.Stat_t).Dev++
	watcher.processEntry(t.Context(), root, rootInfo, "bill.txt", fs.FileInfoToDirEntry(fileInfo))
	rootInfo.Sys().(*syscall.Stat_t).Dev++
	watcher.processEntry(t.Context(), root, rootInfo, "bill.txt", fs.FileInfoToDirEntry(fileInfo))
	var observations int
	if err := database.Read.QueryRow(`SELECT count(*) FROM fs_watch_observations`).Scan(&observations); err != nil {
		t.Fatal(err)
	}
	if observations != 0 {
		t.Fatal("watcher processed a file or sidecar on another device")
	}
}
