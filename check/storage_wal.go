package check

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"
)

// journal_size_limit only trims reusable WAL space after checkpointing. It
// cannot cap an active transaction or a WAL pinned by a concurrent reader.
func storageWALHighWater() int64 {
	if os.Getenv("PROXY_LAB_STORAGE_MANAGED") == "1" {
		return 4 << 20
	}
	// Desktop catalogs with large source imports routinely exceed 16 MiB of
	// WAL during bulk membership writes. A higher soft ceiling avoids
	// needlessly refusing probe completions while readers hold the WAL.
	return 64 << 20
}

func guardStorageWAL(ctx context.Context, db *sql.DB, path string) error {
	if path == "" {
		return nil
	}
	if !catalogStoragePresent() {
		return fmt.Errorf("selected storage mount unavailable")
	}
	st, e := os.Stat(path + "-wal")
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	high := storageWALHighWater()
	if st.Size() < high {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Prefer non-blocking checkpoints first. Concurrent UI readers open a
	// second connection and can pin the WAL; TRUNCATE then reports busy and
	// used to fail every write, starving the probe workers.
	for _, mode := range []string{"PASSIVE", "RESTART", "TRUNCATE"} {
		var busy, frames, done int
		if e = db.QueryRowContext(ctx, "PRAGMA wal_checkpoint("+mode+")").Scan(&busy, &frames, &done); e != nil {
			return fmt.Errorf("SQLite WAL checkpoint: %w", e)
		}
		st, e = os.Stat(path + "-wal")
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if st.Size() < high {
			return nil
		}
		if busy != 0 {
			continue
		}
	}
	st, e = os.Stat(path + "-wal")
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	// Managed/router storage keeps a hard ceiling. Desktop may continue with
	// a soft overshoot so availability checks are not frozen by a pinned WAL.
	if os.Getenv("PROXY_LAB_STORAGE_MANAGED") == "1" {
		return fmt.Errorf("SQLite WAL did not shrink after checkpoint (%d bytes)", st.Size())
	}
	if st.Size() >= high*4 {
		return fmt.Errorf("SQLite WAL critically large (%d bytes); refusing additional writes", st.Size())
	}
	return nil
}
