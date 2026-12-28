package check

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
)

// Each completed primary or quality observation is committed before the worker
// advances. WAL recovery preserves committed results across process crashes.
// No API exposes the connection configuration blobs.
type labStore struct {
	db                 *sql.DB
	batch              *storageBatch
	path               string
	scope, run, policy string
	initial, limit     int
}

func openLabStore(base string, c *LabControl, run string) (*labStore, error) {
	if !catalogStoragePresent(){return nil,fmt.Errorf("selected storage mount unavailable")}
	if c == nil {
		return nil, fmt.Errorf("missing lab settings")
	}
	delay,err:=storageBatchDelay()
	if err!=nil{return nil,err}
	path := filepath.Join(base, "lab.sqlite")
	// Create with private permissions before the driver opens it.
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	f.Close()
	db, e := sql.Open(labSQLiteDriver, path)
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	fail := func(err error) (*labStore, error) { db.Close(); return nil, err }
	// Recover/truncate an old journal before admitting new work. In
	// particular this handles a previous version's multi-GiB WAL safely.
	for _,q:=range []string{"PRAGMA busy_timeout=5000","PRAGMA journal_mode=WAL"}{if _,e=db.Exec(q);e!=nil{return fail(e)}}
	if e=guardStorageWAL(context.Background(),db,path);e!=nil{return fail(e)}
	for _, s := range []string{
		"PRAGMA synchronous=FULL", "PRAGMA cache_size=-2048", "PRAGMA temp_store=FILE", "PRAGMA wal_autocheckpoint=256", "PRAGMA journal_size_limit=2097152",
		"CREATE TABLE IF NOT EXISTS nodes(scope TEXT NOT NULL,id TEXT NOT NULL,config BLOB NOT NULL,last_check INTEGER NOT NULL,alive INTEGER NOT NULL,reason TEXT NOT NULL,failures INTEGER NOT NULL,latency_ms INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(scope,id))",
		"CREATE TABLE IF NOT EXISTS observations(scope TEXT NOT NULL,run TEXT NOT NULL,id TEXT NOT NULL,checked INTEGER NOT NULL,alive INTEGER NOT NULL,reason TEXT NOT NULL,latency_ms INTEGER NOT NULL DEFAULT 0,quality BLOB,PRIMARY KEY(scope,run,id))",
		"CREATE TABLE IF NOT EXISTS round_results(scope TEXT NOT NULL,run TEXT NOT NULL,id TEXT NOT NULL,result BLOB NOT NULL,PRIMARY KEY(run,scope,id))",
		"CREATE TABLE IF NOT EXISTS sources(scope TEXT NOT NULL,id TEXT NOT NULL,url TEXT NOT NULL,status TEXT NOT NULL,parsed INTEGER NOT NULL,last_seen INTEGER NOT NULL,PRIMARY KEY(scope,id))",
		"CREATE TABLE IF NOT EXISTS source_cache(scope TEXT NOT NULL,id TEXT NOT NULL,body BLOB,updated INTEGER NOT NULL,failures INTEGER NOT NULL,status TEXT NOT NULL,PRIMARY KEY(scope,id))",
		"CREATE INDEX IF NOT EXISTS source_cache_age ON source_cache(updated)",
		"CREATE INDEX IF NOT EXISTS observations_time ON observations(scope,checked)",
		// A timestamp and implicit rowid keep the latest page cheap even on
		// large pre-catalog databases, without copying either text hash.
		"CREATE INDEX IF NOT EXISTS nodes_recent ON nodes(last_check DESC)",
		"CREATE INDEX IF NOT EXISTS observations_node ON observations(scope,id,checked DESC)",
		"CREATE TABLE IF NOT EXISTS legacy_imports(scope TEXT PRIMARY KEY, digest TEXT NOT NULL, finished INTEGER NOT NULL, total INTEGER NOT NULL, alive INTEGER NOT NULL)",
		"CREATE TABLE IF NOT EXISTS legacy_nodes(scope TEXT NOT NULL,id TEXT NOT NULL,protocol TEXT NOT NULL,server TEXT NOT NULL,port TEXT NOT NULL,alive INTEGER NOT NULL,reason TEXT NOT NULL,latency_ms INTEGER NOT NULL,PRIMARY KEY(scope,id))",
		"CREATE TABLE IF NOT EXISTS legacy_sources(scope TEXT NOT NULL,id TEXT NOT NULL,url TEXT NOT NULL,status TEXT NOT NULL,parsed INTEGER NOT NULL,PRIMARY KEY(scope,id))",
	} {
		if _, e = db.Exec(s); e != nil {
			return fail(e)
		}
	}
	if e := initSourceCacheUsage(db); e != nil {
		return fail(e)
	}
	if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"||CatalogEngineEnabled(){
		limit,err:=catalogStorageLimit();if err!=nil{return fail(err)}
		var pages,size int64
		if err=db.QueryRow("PRAGMA page_count").Scan(&pages);err!=nil{return fail(err)}
		if err=db.QueryRow("PRAGMA page_size").Scan(&size);err!=nil{return fail(err)}
		// Reserve part of the envelope for WAL, temporary indexes and output.
		// A SQLite page limit applies to the main file, not its sidecars.
		pageBudget:=limit*3/4
		if size<=0||pages>pageBudget/size{return fail(fmt.Errorf("existing database exceeds configured storage budget; select larger storage or explicitly migrate offline"))}
		if _,err=db.Exec(fmt.Sprintf("PRAGMA max_page_count=%d",pageBudget/size));err!=nil{return fail(err)}
		// FULL is retained for normal desktop deployments. Managed storage
		// trades only recent uncheckpointed observations for fewer fsyncs;
		// WAL still protects database consistency after a power loss.
		if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{if _,err=db.Exec("PRAGMA synchronous=NORMAL");err!=nil{return fail(err)}}
	}
	return &labStore{db: db,path:path,batch:newStorageBatch(db,delay,path), scope: labScope(c), run: run, policy: labQualityPolicy(c), initial: c.FailureRetryMinutes, limit: c.FailureMaxMinutes}, nil
}

func initSourceCacheUsage(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS source_cache_usage(singleton INTEGER PRIMARY KEY CHECK(singleton=1), bytes INTEGER NOT NULL CHECK(bytes>=0))",
		"INSERT INTO source_cache_usage(singleton,bytes) SELECT 1,(SELECT coalesce(sum(length(body)),0) FROM source_cache) WHERE NOT EXISTS (SELECT 1 FROM source_cache_usage WHERE singleton=1)",
		"CREATE TRIGGER IF NOT EXISTS source_cache_insert AFTER INSERT ON source_cache BEGIN UPDATE source_cache_usage SET bytes=bytes+coalesce(length(new.body),0) WHERE singleton=1; END",
		"CREATE TRIGGER IF NOT EXISTS source_cache_update AFTER UPDATE OF body ON source_cache BEGIN UPDATE source_cache_usage SET bytes=bytes+coalesce(length(new.body),0)-coalesce(length(old.body),0) WHERE singleton=1; END",
		"CREATE TRIGGER IF NOT EXISTS source_cache_delete AFTER DELETE ON source_cache BEGIN UPDATE source_cache_usage SET bytes=bytes-coalesce(length(old.body),0) WHERE singleton=1; END",
	} {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func labScope(c *LabControl) string {
	// Quality thresholds are deliberately excluded: only primary failures are deferred.
	v := fmt.Sprintf("%s|%s|strict=%t|timeout=%d", c.NetworkID, config.GlobalConfig.AliveTestUrl, c.Quality != nil, config.GlobalConfig.Timeout)
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}
func (s *labStore) close() { s.batch.close(); _=guardStorageWAL(context.Background(),s.db,s.path); s.db.Close() }
func (s *labStore) hasNodeHistory() (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM nodes WHERE scope=?)
		OR EXISTS(SELECT 1 FROM legacy_nodes WHERE scope=?)`, s.scope, s.scope).Scan(&exists)
	return exists, err
}
func retryDelay(initial, limit, failures int) time.Duration {
	n := initial
	for i := 1; i < failures && n < limit; i++ {
		n = min(n*2, limit)
	}
	return time.Duration(n) * time.Minute
}
func (s *labStore) due(id string, now time.Time) (bool, bool, error) {
	due, known, _, e := s.classify(id, now)
	return due, known, e
}

// Priority 2: last quality pass; 1: last primary pass; 0: new or failed.
func (s *labStore) classify(id string, now time.Time) (bool, bool, uint8, error) {
	var alive, failures int
	var last int64
	var stage string
	e := s.db.QueryRow(`SELECT n.alive,n.failures,n.last_check,
		CASE WHEN n.alive=1 THEN coalesce((SELECT json_extract(o.quality,'$.stage')
		FROM observations o WHERE o.scope=n.scope AND o.id=n.id
		ORDER BY o.checked DESC,o.rowid DESC LIMIT 1),'') ELSE '' END
		FROM nodes n WHERE n.scope=? AND n.id=?`, s.scope, id).Scan(&alive, &failures, &last, &stage)
	if e == sql.ErrNoRows {
		return s.legacyClassify(id, now)
	}
	if e != nil {
		return true, false, 0, e
	}
	if alive != 0 {
		if stage == "passed" {
			return true, true, 2, nil
		}
		return true, true, 1, nil
	}
	return !now.Before(time.Unix(last, 0).Add(retryDelay(s.initial, s.limit, failures))), true, 0, nil
}
func (s *labStore) probe(id string, p map[string]any, reason string, now time.Time, latency ...int64) error {
	if id == "" {
		return nil
	}
	// The original candidate lives in the resumable queue, not this index.
	// The round database needs only diagnostic fields, not duplicated
	// credentials/configuration payloads for hundreds of thousands of nodes.
	raw, e := json.Marshal(map[string]any{"type":p["type"],"server":p["server"],"port":p["port"]})
	if e != nil {
		return e
	}
	alive := 0
	if reason == "" {
		alive = 1
	}
	var ms int64
	if len(latency) != 0 {
		ms = latency[0]
	}
	_, e = storageWrite(s.batch,s.db,context.Background(),func(tx *sql.Tx)(bool,error){
	_, e := tx.Exec("INSERT INTO nodes(scope,id,config,last_check,alive,reason,failures,latency_ms) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(scope,id) DO UPDATE SET config=excluded.config,last_check=excluded.last_check,alive=excluded.alive,reason=excluded.reason,failures=CASE WHEN excluded.alive=1 THEN 0 ELSE nodes.failures+1 END,latency_ms=excluded.latency_ms", s.scope, id, raw, now.Unix(), alive, reason, 1-alive, ms)
	if e != nil {
		return false,e
	}
	_, e = tx.Exec("INSERT INTO observations(scope,run,id,checked,alive,reason,latency_ms) VALUES(?,?,?,?,?,?,?) ON CONFLICT(scope,run,id) DO UPDATE SET checked=excluded.checked,alive=excluded.alive,reason=excluded.reason,latency_ms=excluded.latency_ms", s.scope, s.run, id, now.Unix(), alive, reason, ms)
	if e != nil {
		return false,e
	}
	return true,nil
	})
	return e
}
func (s *labStore) quality(id string, o qualityOutcome) error {
	raw, e := json.Marshal(map[string]any{"policy": s.policy, "stage": o.stage, "content": o.content, "repeats": o.repeats, "small_mbps": o.small, "large_mbps": o.large, "header_ms": o.ttfbMS, "body_mbps": o.bodyMbps, "total_mbps":o.totalMbps, "secondary_total_mbps":o.secondaryTotal, "speed_metric":"body", "body_duration_ms":o.transferMS,"body_bytes":o.transferBytes,"confirmation_mbps":o.confirmMbps,"confirmation_total_mbps":o.confirmTotalMbps,"confirmation_body_ms":o.confirmMS,"confirmation_bytes":o.confirmBytes,"geo_provider":o.geoProvider, "targets": o.targets, "failure": o.failure, "primary_mbps": o.primary, "secondary_mbps": o.secondary, "country": o.country, "egress_ip": o.egressIP, "independent_egress": o.verifiedIP, "asn": o.asn, "egress_verification": o.egressState})
	if e != nil {
		return e
	}
	_, e = storageWrite(s.batch,s.db,context.Background(),func(tx *sql.Tx)(bool,error){
		_,err:=tx.Exec("UPDATE observations SET quality=? WHERE scope=? AND run=? AND id=?", raw, s.scope, s.run, id)
		return err==nil,err
	})
	return e
}
// Provenance is already streamed to memberships.csv and checkpointed in
// queue.gob. The old redundant SQLite table has no runtime consumer.
// Leave any existing table untouched: destructive cleanup/VACUUM is an
// explicit offline operation, never a surprise multi-GiB startup write.
func(s *labStore) saveSources(sources map[string]*auditSource)error{
 ids:=make([]string,0,len(sources))
 for id:=range sources{ids=append(ids,id)}
 sort.Strings(ids)
 now:=time.Now().Unix()
 for start:=0;start<len(ids);start+=128{
  if e:=guardStorageWAL(context.Background(),s.db,s.path);e!=nil{return e}
  _,e:=storageWrite(s.batch,s.db,context.Background(),func(tx *sql.Tx)(bool,error){
   for _,id:=range ids[start:min(start+128,len(ids))]{
    x:=sources[id]
    if _,e:=tx.Exec("INSERT INTO sources VALUES(?,?,?,?,?,?) ON CONFLICT(scope,id) DO UPDATE SET url=excluded.url,status=excluded.status,parsed=excluded.parsed,last_seen=excluded.last_seen",s.scope,id,x.url,x.status,x.parsed,now);e!=nil{return false,e}
   }
   return true,nil
  })
  if e!=nil{return e}
 }
 return nil
}

// Keep detailed history for a bounded time, never delete the active
// checkpoint or the most recent observation per node needed for scheduling.
func(s *labStore) pruneRoundHistory(ctx context.Context,now time.Time)error{
 for range 16{
  if e:=guardStorageWAL(ctx,s.db,s.path);e!=nil{return e}
  n,e:=storageWrite(s.batch,s.db,ctx,func(tx *sql.Tx)(int64,error){
   res,e:=tx.ExecContext(ctx,`DELETE FROM observations WHERE rowid IN (
    SELECT o.rowid FROM observations o WHERE o.scope=? AND o.run<>? AND o.checked<?
     AND EXISTS(SELECT 1 FROM observations n WHERE n.scope=o.scope AND n.id=o.id AND (n.checked>o.checked OR (n.checked=o.checked AND n.rowid>o.rowid)))
    ORDER BY o.checked LIMIT 1024)`,s.scope,s.run,now.Add(-7*24*time.Hour).Unix())
   if e!=nil{return 0,e};return res.RowsAffected()
  })
  if e!=nil{return e};if n<1024{break}
 }
 return nil
}

type LabDBStats struct {
	Known               int   `json:"known"`
	Alive               int   `json:"alive"`
	Observations        int   `json:"observations"`
	QualityObservations int   `json:"quality_observations"`
	Runs                int   `json:"runs"`
	Bytes               int64 `json:"bytes"`
	Historical          int   `json:"historical"`
	HistoricalAlive     int   `json:"historical_alive"`
	HistoricalFinished  int64 `json:"historical_finished"`
}

func ReadLabDBStats(base string, c *LabControl) (LabDBStats, error) {
	var out LabDBStats
	path := filepath.Join(base, "lab.sqlite")
	st, e := os.Stat(path)
	if os.IsNotExist(e) {
		return out, nil
	}
	if e != nil {
		return out, e
	}
	out.Bytes = st.Size()
	if st, e := os.Stat(path + "-wal"); e == nil {
		out.Bytes += st.Size()
	}
	db, e := sql.Open(labSQLiteDriver, path)
	if e != nil {
		return out, e
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
	if _,e=db.ExecContext(ctx,"PRAGMA query_only=ON");e!=nil{return out,e}
	if _, e = db.Exec("PRAGMA busy_timeout=1000"); e != nil {
		return out, e
	}
	scope := labScope(c)
	if e = db.QueryRowContext(ctx,"SELECT count(*),coalesce(sum(alive),0) FROM nodes WHERE scope=?", scope).Scan(&out.Known, &out.Alive); e != nil {
		return out, e
	}
	e = db.QueryRowContext(ctx,"SELECT count(*),count(quality),count(DISTINCT run) FROM observations WHERE scope=?", scope).Scan(&out.Observations, &out.QualityObservations, &out.Runs)
	if e != nil {
		return out, e
	}
	// r12 databases do not have the legacy table before the first r13 round.
	var exists int
	if e = db.QueryRowContext(ctx,"SELECT count(*) FROM sqlite_master WHERE type='table' AND name='legacy_imports'").Scan(&exists); e != nil {
		return out, e
	}
	if exists != 0 {
		e = db.QueryRowContext(ctx,"SELECT total,alive,finished FROM legacy_imports WHERE scope=?", scope).Scan(&out.Historical, &out.HistoricalAlive, &out.HistoricalFinished)
		if e == sql.ErrNoRows {
			e = nil
		}
	}
	return out, e
}

type LabNodeRow struct {
	ID        string          `json:"id"`
	Server    string          `json:"server"`
	Protocol  string          `json:"protocol"`
	Checked   int64           `json:"checked"`
	Alive     bool            `json:"alive"`
	Reason    string          `json:"reason"`
	LatencyMS int64           `json:"latency_ms"`
	Quality   json.RawMessage `json:"quality"`
	Eligible  bool            `json:"eligible"`
}

func ReadLabNodes(parent context.Context, base string, c *LabControl, filter, query string, offset int, order ...string) ([]LabNodeRow, error) {
	if CatalogEngineEnabled(){return readCatalogNodes(parent,base,c,filter,query,offset,order...)}
	out := make([]LabNodeRow, 0, 100)
	path := filepath.Join(base, "lab.sqlite")
	if _, e := os.Stat(path); os.IsNotExist(e) {
		return out, nil
	} else if e != nil {
		return nil, e
	}
	db, e := sql.Open(labSQLiteDriver, path)
	if e != nil {
		return nil, e
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx,cancel:=context.WithTimeout(parent,5*time.Second);defer cancel()
	if _,e=db.ExecContext(ctx,"PRAGMA query_only=ON");e!=nil{return nil,e}
	if _, e = db.ExecContext(ctx,"PRAGMA busy_timeout=2000"); e != nil {
		return nil, e
	}
	condition := ""
	switch filter {
	case "alive":
		condition = " AND n.alive=1"
	case "failed":
		condition = " AND n.alive=0"
	case "quality":
		condition = " AND n.alive=1 AND json_extract(o.quality,'$.stage')='passed'"
	case "", "all":
	default:
		return nil, fmt.Errorf("invalid node filter")
	}
	if offset < 0 || offset > 10000000 {
		return nil, fmt.Errorf("invalid offset")
	}
	orderBy:="n.last_check DESC"
	if len(order)>0 {allowed:=map[string]string{"server":"coalesce(json_extract(n.config,'$.server'),'')","protocol":"coalesce(json_extract(n.config,'$.type'),'')","checked":"n.last_check","state":"coalesce(json_extract(o.quality,'$.stage'),n.reason)","speed":"CAST(json_extract(o.quality,'$.large_mbps') AS REAL)","latency":"n.latency_ms","country":"coalesce(json_extract(o.quality,'$.country'),'')"};if col,ok:=allowed[order[0]];ok{dir:=" ASC";if len(order)>1&&order[1]=="desc"{dir=" DESC"};orderBy=col+dir}}
	scopePredicate := "n.scope=?"
	if orderBy == "n.last_check DESC" {
		// Disqualify the (scope,id) index for this page. It forces SQLite to
		// sort the entire scope. Older databases can still use a table scan.
		scopePredicate = "+n.scope=?"
	}
	args := []any{labScope(c)}
	if query != "" {
		condition += ` AND (instr(lower(json_extract(n.config,'$.server')),lower(?))>0
			OR instr(n.id,?)>0 OR instr(lower(json_extract(n.config,'$.type')),lower(?))>0)`
		args = append(args, query, query, query)
	}
	args = append(args, offset)
	rows, e := db.QueryContext(ctx, `SELECT n.id, coalesce(json_extract(n.config,'$.server'),''),
		coalesce(json_extract(n.config,'$.type'),''), n.last_check, n.alive, n.reason, n.latency_ms, o.quality
		FROM nodes n LEFT JOIN observations o ON o.rowid=(
			SELECT rowid FROM observations WHERE scope=n.scope AND id=n.id
			ORDER BY checked DESC,rowid DESC LIMIT 1)
		WHERE `+scopePredicate+condition+" ORDER BY "+orderBy+",n.rowid LIMIT 100 OFFSET ?", args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var v LabNodeRow
		var q []byte
		if e = rows.Scan(&v.ID, &v.Server, &v.Protocol, &v.Checked, &v.Alive, &v.Reason, &v.LatencyMS, &q); e != nil {
			return nil, e
		}
		if json.Valid(q) {
			v.Quality = json.RawMessage(q)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func labQualityPolicy(c *LabControl) string {
	if c.Quality == nil {
		return ""
	}
	q := *c.Quality
	q.NameTemplate = ""
	q.PreferredCountries = nil
	q.Profiles = nil
	q.QualityWindow=0
	q.QualityMinPasses=0
	q.DirectBaseline=false
	raw, _ := json.Marshal(q)
	h := sha256.Sum256(append([]byte("body-v2:"),raw...))
	return hex.EncodeToString(h[:])
}

type LabObservation struct {
	Run       string          `json:"run"`
	Checked   int64           `json:"checked"`
	Alive     bool            `json:"alive"`
	Reason    string          `json:"reason"`
	LatencyMS int64           `json:"latency_ms"`
	Quality   json.RawMessage `json:"quality"`
}
type LabNodeHistory struct {
	Rows           []LabObservation `json:"rows"`
	PrimarySamples int              `json:"primary_samples"`
	PrimaryPassed  int              `json:"primary_passed"`
	QualitySamples int              `json:"quality_samples"`
	QualityPassed  int              `json:"quality_passed"`
	MedianMbps     float64          `json:"median_mbps"`
}

func ReadLabNodeHistory(base string, c *LabControl, id string) (LabNodeHistory, error) {
	if CatalogEngineEnabled(){return ReadCatalogNodeHistory(base,c,id)}
	out := LabNodeHistory{Rows: make([]LabObservation, 0, 30)}
	if _, e := hex.DecodeString(id); len(id) != 64 || e != nil {
		return out, fmt.Errorf("invalid config ID")
	}
	path := filepath.Join(base, "lab.sqlite")
	if _, e := os.Stat(path); os.IsNotExist(e) {
		return out, nil
	} else if e != nil {
		return out, e
	}
	db, e := sql.Open(labSQLiteDriver, path)
	if e != nil {
		return out, e
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
	if _,e=db.ExecContext(ctx,"PRAGMA query_only=ON");e!=nil{return out,e}
	if _, e = db.Exec("PRAGMA busy_timeout=2000"); e != nil {
		return out, e
	}
	rows, e := db.QueryContext(ctx,"SELECT run,checked,alive,reason,latency_ms,quality FROM observations WHERE scope=? AND id=? ORDER BY checked DESC,rowid DESC LIMIT 30", labScope(c), id)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	policy := labQualityPolicy(c)
	speeds := make([]float64, 0, 30)
	for rows.Next() {
		var v LabObservation
		var raw []byte
		if e = rows.Scan(&v.Run, &v.Checked, &v.Alive, &v.Reason, &v.LatencyMS, &raw); e != nil {
			return out, e
		}
		out.PrimarySamples++
		if v.Alive {
			out.PrimaryPassed++
		}
		if json.Valid(raw) {
			v.Quality = json.RawMessage(raw)
			var q struct {
				Policy string  `json:"policy"`
				Stage  string  `json:"stage"`
				Speed  float64 `json:"large_mbps"`
			}
			if json.Unmarshal(raw, &q) == nil && q.Policy == policy && policy != "" && q.Stage != "" && q.Stage != "ready_speed" && q.Stage!="quality_deferred" {
				out.QualitySamples++
				if q.Stage == "passed" {
					out.QualityPassed++
				}
				if q.Speed > 0 {
					speeds = append(speeds, q.Speed)
				}
			}
		}
		out.Rows = append(out.Rows, v)
	}
	if e = rows.Err(); e != nil {
		return out, e
	}
	if len(speeds) > 0 {
		sort.Float64s(speeds)
		m := len(speeds) / 2
		out.MedianMbps = speeds[m]
		if len(speeds)%2 == 0 {
			out.MedianMbps = (speeds[m-1] + speeds[m]) / 2
		}
	}
	return out, nil
}

type rollingScore struct{Samples,Passes int; Median float64}
func (s *labStore) rolling(id string, window int)(rollingScore,error){
	var out rollingScore
	rows,e:=s.db.Query("SELECT alive,quality FROM observations WHERE scope=? AND id=? ORDER BY checked DESC,rowid DESC LIMIT 100",s.scope,id)
	if e!=nil{return out,e};defer rows.Close()
	var speeds []float64
	for rows.Next(){
		if out.Samples>=window{break}
		var alive bool;var raw []byte
		if e=rows.Scan(&alive,&raw);e!=nil{return out,e}
		if !alive{out.Samples++;continue}
		var q struct{Policy string `json:"policy"`; Stage string `json:"stage"`; Speed float64 `json:"large_mbps"`}
		if json.Unmarshal(raw,&q)!=nil||q.Policy!=s.policy||q.Stage==""||(q.Stage=="ready_speed"||q.Stage=="quality_deferred"){continue}
		out.Samples++;if q.Stage=="passed"{out.Passes++};if q.Speed>0{speeds=append(speeds,q.Speed)}
	}
	if e=rows.Err();e!=nil{return out,e}
	if len(speeds)>0{sort.Float64s(speeds);i:=len(speeds)/2;out.Median=speeds[i];if len(speeds)%2==0{out.Median=(speeds[i-1]+speeds[i])/2}}
	return out,nil
}

// A known failed quality test can be delayed without delaying a fresh primary
// probe. A deferred result is not a new failed observation or an export pass.
func (s *labStore) qualityDue(id string,now time.Time,initial,limit int)(bool,error){
	rows,e:=s.db.Query("SELECT checked,json_extract(quality,'$.stage') FROM observations WHERE scope=? AND id=? AND run<>? AND json_extract(quality,'$.policy')=? AND json_extract(quality,'$.stage') NOT IN ('ready_speed','quality_deferred') ORDER BY checked DESC,rowid DESC LIMIT 32",s.scope,id,s.run,s.policy)
	if e!=nil{return true,e};defer rows.Close()
	var last int64
	failures:=0
	for rows.Next(){
		var checked int64;var stage string
		if e=rows.Scan(&checked,&stage);e!=nil{return true,e}
		if stage=="passed"{break}
		if failures==0{last=checked}
		failures++
	}
	if e=rows.Err();e!=nil{return true,e}
	return failures==0 || !now.Before(time.Unix(last,0).Add(retryDelay(initial,limit,failures))),nil
}
