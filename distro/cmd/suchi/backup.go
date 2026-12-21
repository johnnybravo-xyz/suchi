// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/archivelock"
	"github.com/johnnybravo-xyz/suchi/core/backup"
	"github.com/johnnybravo-xyz/suchi/core/config"
)

func runBackup(args []string) int {
	if len(args) == 0 || commandHelpRequested(args[:1]) {
		fmt.Fprintln(os.Stderr, "Usage: suchi backup <create|verify|prune|test-restore> [flags]")
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	switch args[0] {
	case "create", "verify", "prune", "test-restore":
		return runRecovery(args[0], args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown backup command: %s\n", args[0])
		return 2
	}
}

func runRecovery(action string, args []string) int {
	name := "suchi backup " + action
	if action == "restore" {
		name = "suchi restore"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	var from, to, age, dir string
	var clone, resume, apply bool
	switch action {
	case "create":
		fs.StringVar(&to, "out", "", "new full backup directory (stop writers first)")
	case "prune":
		fs.StringVar(&age, "older-than", "", "minimum age, e.g. 7d or 36h")
		fs.StringVar(&dir, "dir", "", "directory dedicated to full backups of one archive instead of built-in database snapshots")
		fs.BoolVar(&apply, "apply", false, "delete listed backups; default is dry run")
	default:
		fs.StringVar(&from, "from", "", "full backup directory")
		if action == "restore" {
			fs.StringVar(&to, "to", "", "new archive directory (must not exist)")
			fs.BoolVar(&clone, "clone", false, "strip copied access and disable database integrations")
			fs.BoolVar(&resume, "resume", false, "reuse verified blobs after an interrupted restore")
		}
		if action == "test-restore" {
			fs.StringVar(&dir, "scratch", "", "parent for temporary recovery drill (default: system temp)")
		}
	}
	if err := fs.Parse(args); err != nil {
		return flagParseExit(err)
	}
	if fs.NArg() != 0 || (action == "create" || action == "restore") && to == "" ||
		(action != "create" && action != "prune" && from == "") || action == "prune" && age == "" {
		fs.Usage()
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Restore default handling after the first interrupt, even during blocked I/O.
	context.AfterFunc(ctx, stop)
	var m backup.FullManifest
	var err error
	switch action {
	case "create":
		cfg, e := config.Load()
		if e != nil {
			err = e
			break
		}
		info, _ := debug.ReadBuildInfo()
		m, err = backup.CreateFull(ctx, cfg.DataDir, cfg.DecryptKeyPath, to, buildVersion(info))
	case "verify":
		m, err = backup.VerifyFull(ctx, from)
	case "restore":
		m, err = backup.RestoreFull(ctx, from, to, clone, resume)
	case "test-restore":
		m, err = backup.TestRestore(ctx, from, dir)
	case "prune":
		err = pruneBackups(ctx, age, dir, apply)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		return 1
	}
	if action != "prune" {
		printInventory(m)
	}
	if clone {
		fmt.Println("Clone: use isolated networking and clean configuration. Local accounts, TOTP and document secrets are retained.")
	}
	return 0
}

func printInventory(m backup.FullManifest) {
	fmt.Printf("%s %s (schema %d): %d active, %d trashed, %d blobs\n", m.Version, m.Created.Format(time.RFC3339), m.Schema, m.Active, m.Trashed, len(m.Blobs))
}

func pruneBackups(ctx context.Context, age, dir string, apply bool) error {
	if days, ok := strings.CutSuffix(age, "d"); ok {
		n, err := strconv.ParseUint(days, 10, 32)
		if err != nil {
			return err
		}
		age = fmt.Sprintf("%dh", n*24)
	}
	duration, err := time.ParseDuration(age)
	if err != nil || duration <= 0 {
		return errors.New("--older-than must be a positive duration, e.g. 7d")
	}
	cutoff := time.Now().Add(-duration)
	var names []string
	if dir != "" {
		fmt.Fprintln(os.Stderr, "Use a dedicated --dir for each archive. Pruning protects the newest backup in this directory, not one per archive.")
		names, err = backup.PruneFull(ctx, dir, cutoff, apply)
	} else {
		cfg, e := config.Load()
		if e != nil {
			return e
		}
		lock, e := archivelock.Acquire(cfg.DataDir)
		if e != nil {
			return e
		}
		defer lock.Close()
		names, err = backup.PruneBefore(ctx, cfg.DataDir, cutoff, apply)
	}
	for _, name := range names {
		fmt.Printf("%q\n", name)
	}
	fmt.Printf("%d backups (apply=%t)\n", len(names), apply)
	return err
}
