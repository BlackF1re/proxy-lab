package check

import (
	"context"
 "bytes"
 "strconv"
 "io"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"gopkg.in/yaml.v3"
	"github.com/BlackF1re/proxy-lab/config"
)

const (
	catalogNew    = 0
	catalogAlive  = 1
	catalogFailed = 2
	catalogLease  = 15 * time.Minute
)

type catalogJob struct {
 source int64
 transport string
 claimed time.Time
	id        int64
	token     string
	node      map[string]any
	class     int
	latency   time.Duration
	failures  int
	suspected bool
	preferred string
	timeout   time.Duration
	egress    egressObservation
 shareFailed bool
}

type catalogSample struct {
	Passed bool    `json:"passed"`
	Mbps   float64 `json:"mbps"`
}

func (c *labCatalog) jobScope() string {
 if c.runtimeScope!="" {return c.runtimeScope}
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
		"CREATE INDEX IF NOT EXISTS catalog_alive_latency ON catalog_jobs(scope,latency_ms,config_id) WHERE class=1 AND probe_checked>0",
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

func (c *labCatalog) sourceCutoff(now time.Time) int64 {
	return now.Add(-max(7*24*time.Hour, 3*time.Duration(c.control.SourceRefreshMinutes)*time.Minute)).Unix()
}

const catalogActive = `EXISTS(SELECT 1 FROM catalog_memberships m JOIN catalog_sources s ON s.id=m.source_id
	LEFT JOIN catalog_partial_seen seen ON seen.source_id=m.source_id AND seen.config_id=m.config_id
	WHERE m.config_id=j.config_id AND s.scope=? AND max(coalesce(s.last_success,0),coalesce(seen.seen,0))>=?
	AND NOT EXISTS(SELECT 1 FROM catalog_retired_sources r WHERE r.source_id=s.id))`

func (c *labCatalog) seedJobs(ctx context.Context, limit int) (int, error) {
	if err := guardStorageWAL(ctx, c.db, c.path); err != nil {
		return 0, err
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := c.checkLock(ctx, tx); err != nil {
		return 0, err
	}
	scope := c.jobScope()
	var cursor int64
	err = tx.QueryRowContext(ctx, "SELECT last_id FROM catalog_seed WHERE scope=?", scope).Scan(&cursor)
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	var end sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT max(id) FROM (SELECT id FROM catalog_configs WHERE id>? ORDER BY id LIMIT ?)", cursor, limit).Scan(&end)
	if err != nil {
		return 0, err
	}
	if !end.Valid {
		return 0, tx.Commit()
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO catalog_jobs(scope,config_id)
		SELECT ?,j.config_id FROM (SELECT id AS config_id FROM catalog_configs WHERE id>? AND id<=?) j WHERE `+catalogActive,
		scope, cursor, end.Int64, c.scope, c.sourceCutoff(time.Now()))
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO catalog_seed(scope,last_id) VALUES(?,?) ON CONFLICT(scope) DO UPDATE SET last_id=excluded.last_id", scope, end.Int64); err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// Names are deliberately excluded from the canonical hash. Restore a
// runtime name on every path that constructs a Mihomo client.
func decodeClientNode(raw []byte, id int64, name string, node *map[string]any) error {
	if err := decodeCatalogConfig(raw, node); err != nil { return err }
	if *node == nil { return fmt.Errorf("empty catalog node") }
	if name == "" { name = fmt.Sprintf("catalog-%d", id) }
	(*node)["name"] = name
	return nil
}

func decodeCatalogConfig(raw []byte, node *map[string]any) error {
	// catalogConfig writes JSON. Avoid building a YAML syntax tree under the writer lock.
 if len(raw)==0 || raw[0]!='{' {return yaml.Unmarshal(raw,node)}
 dec:=json.NewDecoder(bytes.NewReader(raw))
 dec.UseNumber()
 if err:=dec.Decode(node);err!=nil{return err}
 if _,err:=dec.Token();err!=io.EOF{return fmt.Errorf("trailing catalog data")}
 return catalogNumbers(*node)
}

func catalogNumbers(container any) error {
 convert:=func(v any)(any,error){
  if n,ok:=v.(json.Number);ok{
   if i,e:=strconv.Atoi(n.String());e==nil{return i,nil}
   if i,e:=n.Int64();e==nil{return i,nil}
   if u,e:=strconv.ParseUint(n.String(),10,64);e==nil{return u,nil}
   return n.Float64()
  }
  switch v.(type){case map[string]any,[]any:return v,catalogNumbers(v)}
  return v,nil
 }
 switch obj:=container.(type){
 case map[string]any:
  for k,v:=range obj{x,e:=convert(v);if e!=nil{return e};obj[k]=x}
 case []any:
  for k,v:=range obj{x,e:=convert(v);if e!=nil{return e};obj[k]=x}
 }
 return nil
}

func catalogToken() (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}
