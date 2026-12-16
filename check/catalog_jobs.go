package check

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

const (
	catalogNew     = 0
	catalogAlive   = 1
	catalogFailed  = 2
	catalogLease   = 15 * time.Minute
)

type catalogJob struct {
	id        int64
	token     string
	node      map[string]any
	class     int
	latency   time.Duration
	failures  int
	suspected bool
	preferred string
	timeout   time.Duration
}

type catalogSample struct {
	Passed bool    `json:"passed"`
	Mbps   float64 `json:"mbps"`
}

func (c *labCatalog) jobScope() string {
	window, passes := 0, 0
	if c.control.Quality != nil {
		window, passes = c.control.Quality.QualityWindow, c.control.Quality.QualityMinPasses
	}
	dns, _ := json.Marshal(config.GlobalConfig.DNS)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d|%s", c.scope, labScope(c.control), labQualityPolicy(c.control), window, passes, dns))))
}

func initCatalogJobs(tx *sql.Tx) error {
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS catalog_jobs(scope TEXT NOT NULL,config_id INTEGER NOT NULL,class INTEGER NOT NULL DEFAULT 0,next_probe INTEGER NOT NULL DEFAULT 0,probe_lease TEXT NOT NULL DEFAULT '',probe_until INTEGER NOT NULL DEFAULT 0,probe_checked INTEGER NOT NULL DEFAULT 0,latency_ms INTEGER NOT NULL DEFAULT 0,failures INTEGER NOT NULL DEFAULT 0,next_quality INTEGER NOT NULL DEFAULT 0,quality_lease TEXT NOT NULL DEFAULT '',quality_until INTEGER NOT NULL DEFAULT 0,quality_checked INTEGER NOT NULL DEFAULT 0,quality_failures INTEGER NOT NULL DEFAULT 0,eligible INTEGER NOT NULL DEFAULT 0,result BLOB,samples BLOB,PRIMARY KEY(scope,config_id)) WITHOUT ROWID",
		"CREATE INDEX IF NOT EXISTS catalog_job_config ON catalog_jobs(config_id,scope)",
		"CREATE INDEX IF NOT EXISTS catalog_job_checked ON catalog_jobs(scope,probe_checked DESC,config_id)",
		"CREATE TABLE IF NOT EXISTS catalog_probe_hints(scope TEXT NOT NULL,config_id INTEGER NOT NULL,preferred TEXT NOT NULL,timeout_ms INTEGER NOT NULL,PRIMARY KEY(scope,config_id)) WITHOUT ROWID",
		"CREATE INDEX IF NOT EXISTS catalog_hint_config ON catalog_probe_hints(config_id)",
		"CREATE TABLE IF NOT EXISTS catalog_suspicions(scope TEXT NOT NULL,config_id INTEGER NOT NULL,checked INTEGER NOT NULL,PRIMARY KEY(scope,config_id)) WITHOUT ROWID",
		"CREATE INDEX IF NOT EXISTS catalog_suspicion_config ON catalog_suspicions(config_id)",
		"CREATE TABLE IF NOT EXISTS catalog_observations(id INTEGER PRIMARY KEY,scope TEXT NOT NULL,config_id INTEGER NOT NULL,checked INTEGER NOT NULL,kind INTEGER NOT NULL,passed INTEGER NOT NULL,reason TEXT NOT NULL,latency_ms INTEGER NOT NULL,quality BLOB)",
		"CREATE INDEX IF NOT EXISTS catalog_observation_node ON catalog_observations(scope,config_id,checked DESC,id DESC)",
		"CREATE INDEX IF NOT EXISTS catalog_observation_config ON catalog_observations(config_id)",
		"CREATE INDEX IF NOT EXISTS catalog_observation_age ON catalog_observations(checked,id)",
		"CREATE INDEX IF NOT EXISTS catalog_probe_due ON catalog_jobs(scope,class,next_probe,config_id)",
		"CREATE INDEX IF NOT EXISTS catalog_quality_due ON catalog_jobs(scope,class,next_quality,config_id)",
		"CREATE INDEX IF NOT EXISTS catalog_quality_priority ON catalog_jobs(scope,class,eligible,next_quality,config_id)",
		"CREATE INDEX IF NOT EXISTS catalog_probe_leases ON catalog_jobs(probe_until) WHERE probe_lease<>''",
		"CREATE INDEX IF NOT EXISTS catalog_quality_leases ON catalog_jobs(quality_until) WHERE quality_lease<>''",
		"CREATE INDEX IF NOT EXISTS catalog_pool ON catalog_jobs(scope,eligible,quality_checked,config_id)",
		"CREATE TABLE IF NOT EXISTS catalog_seed(scope TEXT PRIMARY KEY,last_id INTEGER NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_retired_sources(source_id INTEGER PRIMARY KEY)",
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}
