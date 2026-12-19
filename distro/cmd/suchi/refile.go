// SPDX-License-Identifier: AGPL-3.0-or-later

// The CLI needs the archive lock. Use the admin API to refile while serving.

package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/johnnybravo-xyz/suchi/core/automations"
	"github.com/johnnybravo-xyz/suchi/core/config"
	"github.com/johnnybravo-xyz/suchi/core/db"
	migrations "github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/logx"
	"github.com/johnnybravo-xyz/suchi/core/refile"
)

func runRefile(args []string) int {
	fs := flag.NewFlagSet("suchi refile", flag.ContinueOnError)
	var (
		skipAutomations = fs.Bool("skip-automations", false, "don't re-run automations; enqueue render only")
		skipRender      = fs.Bool("skip-render", false, "don't enqueue render jobs; run automations only")
		ownerID         = fs.Int64("owner-id", 0, "restrict to docs owned by this user id; 0 = every owner")
		systemCode      = fs.String("system", "", "system code (default: original archive)")
	)
	if err := fs.Parse(args); err != nil {
		return flagParseExit(err)
	}
	if fs.NArg() != 0 || *ownerID < 0 {
		fmt.Fprintln(os.Stderr, "refile: expected flags only; --owner-id must be nonnegative")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	log := logx.Setup(os.Stdout, cfg.LogLevel)
	slog.SetDefault(log)

	ctx := context.Background()
	d, err := db.Open(ctx, cfg.DataDir+"/suchi.db")
	if err != nil {
		fmt.Fprintf(os.Stderr, "open db: %v\n", err)
		return 1
	}
	defer func() { _ = d.Close() }()

	// Boot-time migrations — if the operator is running refile against
	// a fresh DATA_DIR the schema needs to be current or the query
	// under refile blows up.
	if err := migrations.Prepare(ctx, d, log); err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		return 1
	}

	system, err := resolveCommandSystem(ctx, d, *systemCode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "system: %v\n", err)
		return 1
	}
	actions, err := automations.NewRegistry(automations.BuiltinActions())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	stats, err := refile.All(ctx, d, actions, log, refile.Options{
		SystemID:        system.ID,
		SkipAutomations: *skipAutomations,
		SkipRender:      *skipRender,
		OwnerID:         *ownerID,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "refile: %v\n", err)
		return 1
	}
	fmt.Printf("refile complete: docs=%d automations_applied=%d render_enqueued=%d errors=%d elapsed=%s\n",
		stats.DocsScanned, stats.AutomationsApplied, stats.RenderEnqueued,
		stats.Errors, stats.Elapsed)
	if stats.RenderEnqueued > 0 {
		fmt.Println("start suchi serve to process the queued render jobs.")
	}
	if stats.Errors > 0 {
		return 1
	}
	return 0
}
