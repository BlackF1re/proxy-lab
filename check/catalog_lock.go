package check

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

var errCatalogBusy = errors.New("catalog data directory is held by another engine")
const catalogLockTTL = 90 * time.Second

func initCatalogLock(tx *sql.Tx) error {
	_, err := tx.Exec("CREATE TABLE IF NOT EXISTS catalog_engine_lock(singleton INTEGER PRIMARY KEY CHECK(singleton=1),token TEXT NOT NULL,expires INTEGER NOT NULL)")
	return err
}

func (c *labCatalog) lock(parent context.Context) (context.Context, func(), error) {
	token, err := catalogToken()
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	result, err := c.db.ExecContext(parent, `INSERT INTO catalog_engine_lock VALUES(1,?,?) ON CONFLICT(singleton) DO UPDATE SET token=excluded.token,expires=excluded.expires WHERE expires<=?`, token, now.Add(catalogLockTTL).Unix(), now.Unix())
	if err != nil {
		return nil, nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, nil, err
	}
	if n != 1 {
		return nil, nil, errCatalogBusy
	}
	c.lockToken = token
	// Exclusive ownership fences old completions. Recover outstanding work
	// immediately rather than waiting for each individual lease to expire.
	tx, err := c.db.BeginTx(parent, nil)
	if err == nil {
		err = c.checkLock(parent, tx)
		if err == nil {
			_, err = tx.ExecContext(parent, "UPDATE catalog_jobs SET probe_lease='',probe_until=0 WHERE probe_lease<>''")
		}
		if err == nil {
			_, err = tx.ExecContext(parent, "UPDATE catalog_jobs SET quality_lease='',quality_until=0 WHERE quality_lease<>''")
		}
		if err == nil {
			err = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
	}
	if err != nil {
		if delErr := execDeleteLock(context.Background(), c.db, token); delErr != nil {
			slog.Warn("failed to release catalog lock after ownership setup error", "error", delErr)
		}
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		last := now
		consecutiveMisses := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				t := time.Now()
				res, err := c.db.ExecContext(ctx, "UPDATE catalog_engine_lock SET expires=? WHERE singleton=1 AND token=? AND expires>?", t.Add(catalogLockTTL).Unix(), token, t.Unix())
				if err == nil {
					n, err := res.RowsAffected()
					if err == nil && n == 1 {
						last = t
						consecutiveMisses = 0
						continue
					}
					// n==0: our row is gone or expired under us. SQLite busy or a
					// crashed peer can produce this transiently — do not abort
					// immediately; only give up if it persists past half the TTL.
					consecutiveMisses++
					if time.Since(last) >= catalogLockTTL/2 {
						slog.Warn("catalog lock TTL refresh failed repeatedly; releasing ownership", "misses", consecutiveMisses)
						cancel()
						return
					}
					continue
				}
				// ExecContext itself errored (e.g. context canceled by parent).
				if time.Since(last) >= catalogLockTTL/2 {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, func() {
		cancel()
		<-done
		cleanup, cancelCleanup := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelCleanup()
		if err := execDeleteLock(cleanup, c.db, token); err != nil {
			// Swallowing this left a stale 90s lock after crashes, blocking
			// the next engine instance with errCatalogBusy.
			slog.Warn("failed to delete catalog engine lock on cleanup", "error", err)
		}
	}, nil
}

func execDeleteLock(ctx context.Context, db *sql.DB, token string) error {
	_, err := db.ExecContext(ctx, "DELETE FROM catalog_engine_lock WHERE singleton=1 AND token=?", token)
	return err
}

func (c *labCatalog) checkLock(ctx context.Context, tx *sql.Tx) error {
	if !catalogStoragePresent() {
		return fmt.Errorf("selected storage mount unavailable")
	}
	if c.lockToken == "" {
		return nil // Isolated storage tests.
	}
	var valid int
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM catalog_engine_lock WHERE singleton=1 AND token=? AND expires>?)", c.lockToken, time.Now().Unix()).Scan(&valid)
	if err != nil {
		return err
	}
	if valid == 0 {
		return errCatalogBusy
	}
	return nil
}
