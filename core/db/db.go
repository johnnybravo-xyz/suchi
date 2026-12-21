// SPDX-License-Identifier: AGPL-3.0-or-later

// Package db is suchi's SQLite bootstrap.
//
// The rule of the house: **one writer, many readers.** SQLite serializes
// writes at the file level; if two connections try to write concurrently
// one of them gets SQLITE_BUSY and we spend the next six months chasing
// ghosts. We prevent that structurally with two connection pools:
//
//   - DB.Write:  MaxOpenConns=1, BEGIN IMMEDIATE, busy_timeout=5000ms.
//     All writes go through this handle. It queues; it does not race.
//   - DB.Read:   MaxOpenConns=4, WAL readers concurrent with the writer.
//
// Both pools point at the same file. Both apply the boot pragmas below.
// The write pool additionally applies "PRAGMA foreign_keys=ON" per
// connection because SQLite scopes that pragma per-connection, not
// per-database.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/archivelock"

	_ "modernc.org/sqlite"
)

// DB is the pair of pools plus the file path. Close closes both.
type DB struct {
	Write       *sql.DB
	Read        *sql.DB
	Path        string
	archiveLock *archivelock.Lock
}

func sqliteFileURI(abs string) string {
	path := filepath.ToSlash(abs)
	// Keep a Windows drive letter in the path, not the URI host.
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

// Open opens (or creates) the SQLite database at path and returns the
// two-pool handle. The caller is responsible for running migrations
// before serving traffic.
func Open(ctx context.Context, path string) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve db path: %w", err)
	}
	archiveLock, err := archivelock.Acquire(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}

	// Boot pragmas run in the DSN so the very first connection is
	// already correctly configured; nothing observes a pre-pragma window.
	//
	// _pragma=journal_mode(WAL) — many readers + one writer without blocking.
	// _pragma=synchronous(NORMAL) — durable across app crashes, faster than FULL,
	//   loses at most last-committed txn on OS crash. Standard WAL guidance.
	// _pragma=busy_timeout(5000) — 5s wait before SQLITE_BUSY. With the
	//   single-writer pool this is a belt to the suspenders.
	// _pragma=foreign_keys(ON) — the SQLite default is OFF; nothing about
	//   that default is a good idea.
	// _pragma=mmap_size(268435456) — 256MiB memory-mapped read window;
	//   improves read locality without touching the OS page cache accounting.
	//   Trade-off: on 32-bit builds this eats a big chunk of the 4GiB
	//   address space and can OOM the process. suchi targets 64-bit hosts
	//   (Go 1.25 + modernc/sqlite; the release matrix ships only amd64 +
	//   arm64). If someone cross-compiles for 32-bit, drop this to 64MiB
	//   or 0. mmap is a read-side optimization only — writes go through
	//   the normal page cache path, so lowering this does not affect the
	//   Write pool's single-writer discipline.
	// _pragma=temp_store(MEMORY) — temp tables/indexes stay in RAM.
	dsn := sqliteFileURI(abs) + "?" + url.Values{
		"_pragma": []string{
			"journal_mode(WAL)",
			"synchronous(NORMAL)",
			"busy_timeout(5000)",
			"foreign_keys(ON)",
			"mmap_size(268435456)",
			"temp_store(MEMORY)",
		},
	}.Encode()

	write, err := sql.Open("sqlite", dsn)
	if err != nil {
		_ = archiveLock.Close()
		return nil, fmt.Errorf("open write pool: %w", err)
	}
	write.SetMaxOpenConns(1)
	write.SetMaxIdleConns(1)
	write.SetConnMaxLifetime(0) // never recycle the sole writer
	if err := ping(ctx, write); err != nil {
		_ = write.Close()
		_ = archiveLock.Close()
		return nil, fmt.Errorf("write pool ping: %w", err)
	}

	read, err := sql.Open("sqlite", dsn)
	if err != nil {
		_ = write.Close()
		_ = archiveLock.Close()
		return nil, fmt.Errorf("open read pool: %w", err)
	}
	read.SetMaxOpenConns(4)
	read.SetMaxIdleConns(4)
	read.SetConnMaxIdleTime(5 * time.Minute)
	if err := ping(ctx, read); err != nil {
		_ = write.Close()
		_ = read.Close()
		_ = archiveLock.Close()
		return nil, fmt.Errorf("read pool ping: %w", err)
	}

	return &DB{Write: write, Read: read, Path: abs, archiveLock: archiveLock}, nil
}

// OpenReadOnly opens an existing database without taking the archive lock,
// for diagnostics that run beside the process that owns the archive. Write
// and Read share one read-only pool, so any write fails with SQLITE_READONLY.
func OpenReadOnly(ctx context.Context, path string) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve db path: %w", err)
	}
	dsn := sqliteFileURI(abs) + "?" + url.Values{
		"mode": []string{"ro"},
		"_pragma": []string{
			"busy_timeout(5000)",
			"foreign_keys(ON)",
			"temp_store(MEMORY)",
		},
	}.Encode()
	read, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open read-only pool: %w", err)
	}
	read.SetMaxOpenConns(4)
	read.SetMaxIdleConns(4)
	read.SetConnMaxIdleTime(5 * time.Minute)
	if err := ping(ctx, read); err != nil {
		_ = read.Close()
		return nil, fmt.Errorf("read-only pool ping: %w", err)
	}
	return &DB{Write: read, Read: read, Path: abs}, nil
}

// Close closes both pools. Errors from either are joined.
func (d *DB) Close() error {
	if d.Write == d.Read {
		return errors.Join(d.Read.Close(), d.archiveLock.Close())
	}
	return errors.Join(d.Write.Close(), d.Read.Close(), d.archiveLock.Close())
}

// WriteTx runs fn inside a BEGIN IMMEDIATE transaction on the write pool.
// BEGIN IMMEDIATE acquires the RESERVED lock up front so we fail fast
// against a concurrent writer instead of discovering the conflict at
// COMMIT time (which is the SQLite footgun the single-writer pool exists
// to avoid — but IMMEDIATE keeps the discipline explicit).
func (d *DB) WriteTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.Write.BeginTx(ctx, &sql.TxOptions{
		Isolation: sql.LevelSerializable,
	})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// modernc/sqlite honors LevelSerializable as BEGIN, not BEGIN IMMEDIATE.
	// Force it explicitly so our discipline is what we say it is.
	if _, err := tx.ExecContext(ctx, "ROLLBACK; BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ExecWrite executes one statement through the serialized writer.
func (d *DB) ExecWrite(ctx context.Context, query string, args ...any) (sql.Result, error) {
	var result sql.Result
	err := d.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = tx.ExecContext(ctx, query, args...)
		return err
	})
	return result, err
}

func ping(ctx context.Context, d *sql.DB) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return d.PingContext(ctx)
}
