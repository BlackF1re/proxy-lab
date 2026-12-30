package check

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"log/slog"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	"github.com/BlackF1re/proxy-lab/utils"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

// Catalog tables are additive and independent of legacy round state. Connection
// configurations are global; memberships and refresh schedules are scoped to
// the acquisition policy. No catalog credentials are exposed through an API.
type labCatalog struct {
 runtimeScope string // Frozen only for a running engine generation.
	db *sql.DB
 reader *sql.DB
	batch *storageBatch
	path string
	scope string
	control *LabControl
	lockToken string
	coldRetry atomic.Int64
	qualityInterval time.Duration
}

func catalogAcquisitionScope(control *LabControl) (string,error) {
	types := proxyutils.EffectiveProtocols(control.Protocols)
	slices.Sort(types)
	types = slices.Compact(types)
	policy, err := json.Marshal(struct {
		Network string
		UA string
		Types []string
		AllowHTTP bool
	}{control.NetworkID, config.GlobalConfig.SubUrlsGetUA, types, control.AllowHTTPSource})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(policy)),nil
}

func openLabCatalog(store *labStore, control *LabControl) (*labCatalog, error) {
	scope,err:=catalogAcquisitionScope(control)
	if err!=nil{return nil,err}
	c := &labCatalog{db: store.db,batch:store.batch,path:store.path, scope: scope, control: control}
	tx, err := c.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS catalog_configs(id INTEGER PRIMARY KEY, hash BLOB NOT NULL UNIQUE CHECK(length(hash)=32), config BLOB NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_sources(id INTEGER PRIMARY KEY, scope TEXT NOT NULL, url TEXT NOT NULL, status TEXT NOT NULL, last_attempt INTEGER NOT NULL DEFAULT 0, last_success INTEGER, failures INTEGER NOT NULL DEFAULT 0, next_refresh INTEGER NOT NULL DEFAULT 0, UNIQUE(scope,url))",
		"CREATE INDEX IF NOT EXISTS catalog_source_due ON catalog_sources(scope,next_refresh,id)",
		"CREATE TABLE IF NOT EXISTS catalog_source_versions(source_id INTEGER PRIMARY KEY, body_hash TEXT NOT NULL CHECK(length(body_hash)=64))",
		"CREATE TABLE IF NOT EXISTS catalog_source_activity(source_id INTEGER PRIMARY KEY,unchanged INTEGER NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_source_cursor(source_id INTEGER PRIMARY KEY,next_offset INTEGER NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_http_validators(source_id INTEGER PRIMARY KEY, etag TEXT NOT NULL, last_modified TEXT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_memberships(source_id INTEGER NOT NULL, config_id INTEGER NOT NULL, name TEXT NOT NULL, PRIMARY KEY(source_id,config_id)) WITHOUT ROWID",
		"CREATE INDEX IF NOT EXISTS catalog_memberships_config ON catalog_memberships(config_id,source_id)",
		"CREATE TABLE IF NOT EXISTS catalog_partial_seen(source_id INTEGER NOT NULL,config_id INTEGER NOT NULL,seen INTEGER NOT NULL,PRIMARY KEY(source_id,config_id)) WITHOUT ROWID",
		"CREATE TABLE IF NOT EXISTS catalog_schema(version INTEGER PRIMARY KEY CHECK(version=1))",
		"INSERT OR IGNORE INTO catalog_schema VALUES(1)",
	} {
		if _, err := tx.Exec(statement); err != nil {
			return nil, err
		}
	}
	if err := initCatalogJobs(tx); err != nil {
		return nil, err
	}
	if err:=initCatalogMaintenance(tx);err!=nil{return nil,err}
	if err:=initCatalogLock(tx);err!=nil{return nil,err}
	if _,err:=tx.Exec("INSERT INTO catalog_scope_use VALUES(?,?) ON CONFLICT(scope) DO UPDATE SET last_used=excluded.last_used",c.jobScope(),time.Now().Unix());err!=nil{return nil,err}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return c, nil
}

// Keep exactly the identity fields used by proxy.ConfigID. Names and source
// metadata belong to memberships, not to a connection configuration.
func catalogConfig(node map[string]any) ([]byte, [32]byte, error) {
	if server, ok := node["server"].(string); !ok || server == "" {
		return nil, [32]byte{}, fmt.Errorf("invalid catalog configuration")
	}
	canonical := make(map[string]any, len(node))
	for k, v := range node {
		switch k {
		case "name", "sub_url", "sub_tag":
		default:
			canonical[k] = v
		}
	}
	raw, err := json.Marshal(canonical)
	return raw, sha256.Sum256(raw), err
}

func (c *labCatalog) due(ctx context.Context, url string, now time.Time) (bool, error) {
	if c.control.ForceFull {
		return true, nil
	}
	var next int64
	err := c.readDB().QueryRowContext(ctx, "SELECT next_refresh FROM catalog_sources WHERE scope=? AND url=?", c.scope, url).Scan(&next)
	if err == sql.ErrNoRows {
		return true, nil
	}
	return next <= now.Unix(), err
}

// matchesBody is scoped to the exact acquisition policy and last committed
// successful snapshot. A previous failure does not invalidate that snapshot.
func (c *labCatalog) matchesBody(ctx context.Context, url, digest string) (bool, error) {
	if c.control.ForceFull {
		return false, nil
	}
	var saved string
	err := c.readDB().QueryRowContext(ctx, "SELECT v.body_hash FROM catalog_source_versions v JOIN catalog_sources s ON s.id=v.source_id WHERE s.scope=? AND s.url=?", c.scope,url).Scan(&saved)
	if err == sql.ErrNoRows {
		return false,nil
	}
	return saved == digest,err
}

func(c *labCatalog) validators(ctx context.Context,url string)(proxyutils.LabSourceVersion,error){
	var v proxyutils.LabSourceVersion
	if c.control.ForceFull||config.GlobalConfig.SubUrlsGetUA=="random"{return v,nil}
	err:=c.readDB().QueryRowContext(ctx,`SELECT v.body_hash,coalesce(h.etag,''),coalesce(h.last_modified,'') FROM catalog_sources s JOIN catalog_source_versions v ON v.source_id=s.id LEFT JOIN catalog_http_validators h ON h.source_id=s.id WHERE s.scope=? AND s.url=?`,c.scope,url).Scan(&v.Hash,&v.ETag,&v.LastModified)
	if err==sql.ErrNoRows{return v,nil}
	return v,err
}

func saveCatalogValidators(ctx context.Context,tx *sql.Tx,sid int64,v proxyutils.LabSourceVersion)error{
	if v.Hash==""||(v.ETag==""&&v.LastModified==""){
		_,err:=tx.ExecContext(ctx,"DELETE FROM catalog_http_validators WHERE source_id=?",sid)
		return err
	}
	_,err:=tx.ExecContext(ctx,"INSERT INTO catalog_http_validators VALUES(?,?,?) ON CONFLICT(source_id) DO UPDATE SET etag=excluded.etag,last_modified=excluded.last_modified",sid,v.ETag,v.LastModified)
	return err
}

// record commits a complete source snapshot atomically. Failed acquisition
// advances retry metadata but cannot erase the last successful memberships.
// The staging table is disk-backed by the store's temp_store=FILE setting.
func (c *labCatalog) record(ctx context.Context, url, status string, nodes []map[string]any, now time.Time, bodyHashes ...string) error {
	var v proxyutils.LabSourceVersion
	if len(bodyHashes) != 0 {v.Hash=bodyHashes[0]}
	return c.recordVersion(ctx,url,status,nodes,now,v)
}

func (c *labCatalog) recordVersion(ctx context.Context,url,status string,nodes []map[string]any,now time.Time,v proxyutils.LabSourceVersion)error{
	bodyHash:=v.Hash
	success := status == "ok" || status == "empty" || status == "cached" || status == "unchanged" || status=="partial"
	// Preserve valid entries in partially decoded snapshots without treating
	// missing entries as removals. Individual sightings have their own age.
	if (success||status=="invalid_catalog_snapshot")&&len(nodes)>0{
		valid:=nodes[:0]
		for _,node:=range nodes{
			if server,ok:=node["server"].(string);ok&&server!=""{valid=append(valid,node)}
		}
		if len(valid)!=len(nodes)||status=="invalid_catalog_snapshot"{
			if len(valid)>0{status="partial";success=true}else{status="invalid_catalog_snapshot";success=false}
			nodes=valid
		}
	}
	partial:=status=="partial"||v.Offset>0
	if partial&&success{status="partial"}
	if err:=guardStorageWAL(ctx,c.db,c.path);err!=nil{return err}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err:=c.checkLock(ctx,tx);err!=nil{return err}
	if _, err = tx.ExecContext(ctx, "INSERT INTO catalog_sources(scope,url,status) VALUES(?,?,?) ON CONFLICT(scope,url) DO NOTHING", c.scope, url, status); err != nil {
		return err
	}
	var sid int64
	var failures int
	if err = tx.QueryRowContext(ctx, "SELECT id,failures FROM catalog_sources WHERE scope=? AND url=?", c.scope, url).Scan(&sid,&failures); err != nil {
		return err
	}
	if !success {
		failures++
		next := now.Add(retryDelay(c.control.SourceRetryMinutes,c.control.SourceRetryMaxMinutes,failures)).Unix()
		if _, err = tx.ExecContext(ctx, "UPDATE catalog_sources SET status=?,last_attempt=?,failures=?,next_refresh=? WHERE id=?",status,now.Unix(),failures,next,sid); err != nil {
			return err
		}
		return tx.Commit()
	}
	if status == "unchanged" {
		if err:=c.seedSourceJobs(ctx,tx,sid,now);err!=nil{return err}
		var saved string
		if err := tx.QueryRowContext(ctx,"SELECT body_hash FROM catalog_source_versions WHERE source_id=?",sid).Scan(&saved); err != nil {
			return err
		}
		if bodyHash == "" || saved != bodyHash {
			return fmt.Errorf("catalog snapshot version changed during acquisition")
		}
		if err:=saveCatalogValidators(ctx,tx,sid,v);err!=nil{return err}
		if _,err:=tx.ExecContext(ctx,"INSERT INTO catalog_source_activity VALUES(?,1) ON CONFLICT(source_id) DO UPDATE SET unchanged=min(unchanged+1,12)",sid);err!=nil{return err}
		var streak int
		if err:=tx.QueryRowContext(ctx,"SELECT unchanged FROM catalog_source_activity WHERE source_id=?",sid).Scan(&streak);err!=nil{return err}
		base:=time.Duration(c.control.SourceRefreshMinutes)*time.Minute
		delay:=max(base,min(24*time.Hour,base*time.Duration(1<<min(3,streak/3))))
		next := now.Add(delay).Unix()
		if _, err := tx.ExecContext(ctx,"UPDATE catalog_sources SET status=?,last_attempt=?,last_success=?,failures=0,next_refresh=? WHERE id=?",status,now.Unix(),now.Unix(),next,sid); err != nil {
			return err
		}
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, "CREATE TEMP TABLE IF NOT EXISTS catalog_stage(hash BLOB PRIMARY KEY, config BLOB NOT NULL, name TEXT NOT NULL) WITHOUT ROWID"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM catalog_stage"); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO catalog_stage(hash,config,name) VALUES(?,?,?) ON CONFLICT(hash) DO NOTHING")
	if err != nil {
		return err
	}
	defer stmt.Close()
	policyCtx:=proxyutils.WithProtocolPolicy(ctx,c.control.Protocols)
	// A source is an atomic snapshot; cap the size of that transaction on
	// managed devices. The bounded partial snapshot never erases missing
	// members or commits HTTP validators for the unprocessed suffix.
	maxRows,maxBytes:=catalogSnapshotBudget()
	saturated,err:=catalogAtCapacity(ctx,tx)
	if err!=nil{return err}
	rowsStaged,bytesStaged:=0,0
	ordinal,nextOffset:=0,v.NextOffset
	windowedSpool:=v.Windowed&&v.Spool!=""
	stageNode:=func(node map[string]any)error{
		if !proxyutils.ProtocolAllowed(policyCtx,node){return nil}
		proxyutils.NormalizeProtocol(node)
		pos:=ordinal;ordinal++
		if !windowedSpool&&(pos<v.Offset||nextOffset>0){return nil}
		raw,hash,err:=catalogConfig(node)
		if err!=nil{return err}
		name,_:=node["name"].(string)
		if saturated{
			var existing bool
			if err=tx.QueryRowContext(ctx,"SELECT EXISTS(SELECT 1 FROM catalog_configs k JOIN catalog_memberships m ON m.config_id=k.id WHERE k.hash=? AND m.source_id=?)",hash[:],sid).Scan(&existing);err!=nil{return err}
			if !existing{partial=true;status="partial";return nil}
		}
		if maxRows>0&&(rowsStaged>=maxRows||bytesStaged+len(raw)+len(name)>maxBytes){
			partial=true;status="partial"
			if !windowedSpool{
				nextOffset=pos
				if rowsStaged==0{nextOffset=pos+1}
			}
			return nil
		}
		res,err:=stmt.ExecContext(ctx,hash[:],raw,name)
		if err!=nil{return err}
		n,err:=res.RowsAffected()
		if n>0{rowsStaged++;bytesStaged+=len(raw)+len(name)}
		return err
	}
	for _,node:=range nodes{if err:=stageNode(node);err!=nil{return err}}
	if v.Spool!=""{
		file,err:=os.Open(v.Spool)
		if err!=nil{return err}
		defer file.Close()
		decoder:=json.NewDecoder(file)
		decoder.UseNumber()
		count:=0
		for{
			var node map[string]any
			err:=decoder.Decode(&node)
			if err==io.EOF{break}
			if err!=nil{return err}
			if err=stageNode(node);err!=nil{return err}
			count++
		}
		if count!=v.Count{return fmt.Errorf("incomplete catalog spool")}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	if v.Windowed||maxRows>0{
		if nextOffset>0{
			partial=true;status="partial"
			if _,err=tx.ExecContext(ctx,"INSERT INTO catalog_source_cursor VALUES(?,?) ON CONFLICT(source_id) DO UPDATE SET next_offset=excluded.next_offset",sid,nextOffset);err!=nil{return err}
		}else if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_source_cursor WHERE source_id=?",sid);err!=nil{return err}
	}
	if partial&&rowsStaged==0&&maxRows>0{
		// Do not spin forever on the first oversized/overflowing source.
		// Preserve the last successful snapshot, without claiming freshness.
		if _,err=tx.ExecContext(ctx,"UPDATE catalog_sources SET status='storage_deferred',last_attempt=?,next_refresh=? WHERE id=?",now.Unix(),now.Add(15*time.Minute).Unix(),sid);err!=nil{return err}
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO catalog_configs(hash,config) SELECT hash,config FROM catalog_stage WHERE true ON CONFLICT(hash) DO NOTHING"); err != nil {
		return err
	}
	// Resolve each staged hash once while holding the SQLite writer.
	for _, query := range []string{
		"CREATE TEMP TABLE IF NOT EXISTS catalog_stage_ids(id INTEGER PRIMARY KEY,hash BLOB NOT NULL,name TEXT NOT NULL)",
		"DELETE FROM catalog_stage_ids",
		"INSERT INTO catalog_stage_ids SELECT k.id,s.hash,s.name FROM catalog_stage s CROSS JOIN catalog_configs k ON k.hash=s.hash",
	} {
		if _, err = tx.ExecContext(ctx, query); err != nil { return err }
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO catalog_memberships(source_id,config_id,name) SELECT ?,id,name FROM catalog_stage_ids WHERE true ON CONFLICT(source_id,config_id) DO UPDATE SET name=excluded.name WHERE name<>excluded.name",sid); err != nil {
		return err
	}
	if partial{
		if _,err=tx.ExecContext(ctx,`INSERT INTO catalog_partial_seen SELECT ?,id,? FROM catalog_stage_ids WHERE true
			ON CONFLICT(source_id,config_id) DO UPDATE SET seen=excluded.seen`,sid,now.Unix());err!=nil{return err}
	}else{
	if _,err=tx.ExecContext(ctx,`INSERT OR IGNORE INTO catalog_orphans(config_id,since)
		SELECT m.config_id,? FROM catalog_memberships m WHERE m.source_id=? AND m.config_id NOT IN (SELECT id FROM catalog_stage_ids)
		AND NOT EXISTS(SELECT 1 FROM catalog_memberships other WHERE other.config_id=m.config_id AND other.source_id<>?)`,now.Unix(),sid,sid);err!=nil{return err}
	if _, err = tx.ExecContext(ctx, "DELETE FROM catalog_memberships WHERE source_id=? AND config_id NOT IN (SELECT id FROM catalog_stage_ids)",sid); err != nil {
		return err
	}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_partial_seen WHERE source_id=?",sid);err!=nil{return err}
	}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_orphans WHERE config_id IN (SELECT k.id FROM catalog_stage s CROSS JOIN catalog_configs k ON k.hash=s.hash)");err!=nil{return err}
	// Changed membership sets invalidate the per-policy seed marker.
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_source_job_seed WHERE source_id=?",sid);err!=nil{return err}
 if partial{
  scope:=c.jobScope()
  if _,err=tx.ExecContext(ctx,`INSERT OR IGNORE INTO catalog_jobs(scope,config_id,class,next_probe,failures)
  SELECT ?,k.id,CASE WHEN t.hash IS NOT NULL THEN 2 WHEN n.alive=1 THEN 1 ELSE 0 END,coalesce(t.next_probe,0),coalesce(t.failures,0)
  FROM catalog_stage_ids k
  LEFT JOIN catalog_tombstones t ON t.scope=? AND t.hash=k.hash AND t.expires>?
  LEFT JOIN nodes n ON n.scope=? AND n.id=lower(hex(k.hash))`,scope,scope,now.Unix(),labScope(c.control));err!=nil{return err}
 }else if err:=c.seedSourceJobs(ctx,tx,sid,now);err!=nil{return err}
	if _, err = tx.ExecContext(ctx, "DELETE FROM catalog_stage_ids"); err != nil { return err }
	if _, err = tx.ExecContext(ctx, "DELETE FROM catalog_stage"); err != nil {
		return err
	}
	if partial{
		bodyHash=""
		v.Hash,v.ETag,v.LastModified="","",""
	}
	if bodyHash == "" {
		if _, err = tx.ExecContext(ctx,"DELETE FROM catalog_source_versions WHERE source_id=?",sid); err != nil {
			return err
		}
	} else {
		if _, err = tx.ExecContext(ctx,"INSERT INTO catalog_source_versions(source_id,body_hash) VALUES(?,?) ON CONFLICT(source_id) DO UPDATE SET body_hash=excluded.body_hash",sid,bodyHash); err != nil {
			return err
		}
	}
	if err:=saveCatalogValidators(ctx,tx,sid,v);err!=nil{return err}
	if _,err:=tx.ExecContext(ctx,"DELETE FROM catalog_source_activity WHERE source_id=?",sid);err!=nil{return err}
	next := now.Add(time.Duration(c.control.SourceRefreshMinutes)*time.Minute).Unix()
	if partial{
		if maxRows>0{
            gap:=15*time.Minute
            if nextOffset>v.Offset { gap=time.Minute }
            next=now.Add(min(gap,time.Duration(c.control.SourceRefreshMinutes)*time.Minute)).Unix()
        }
		if _,err=tx.ExecContext(ctx,"UPDATE catalog_sources SET status=?,last_attempt=?,failures=0,next_refresh=? WHERE id=?",status,now.Unix(),next,sid);err!=nil{return err}
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, "UPDATE catalog_sources SET status=?,last_attempt=?,last_success=?,failures=0,next_refresh=? WHERE id=?",status,now.Unix(),now.Unix(),next,sid); err != nil {
		return err
	}
	return tx.Commit()
}

// RefreshLabCatalog is the first opt-in continuous-engine building block.
// It performs one due-source pass; no candidate spool or probe history is used.
// Each source commits independently, so a later error cannot roll back earlier
// sources. Normal round checking and publication remain unchanged.
func RefreshLabCatalog(ctx context.Context) error {
	base := os.Getenv("SUB_CHECK_AUDIT_DIR")
	if base == "" {
		return fmt.Errorf("missing catalog storage directory")
	}
	control, err := ReadLabControl()
	if err != nil {
		return err
	}
	if control.InputMode == "local" {
		return fmt.Errorf("catalog import currently supports subscriptions only")
	}
	if err := os.MkdirAll(base,0700); err != nil {
		return err
	}
	store, err := openLabStore(base,control,"catalog-import")
	if err != nil {
		return err
	}
	defer store.close()
	catalog, err := openLabCatalog(store,control)
	if err != nil {
		return err
	}
	ctx,stop,err:=catalog.lock(ctx)
	if err!=nil{return err}
	defer stop()
	cleanCatalogSpools(base)
	return catalog.refresh(ctx)
}

func (catalog *labCatalog) refresh(ctx context.Context) error {
	if err:=catalog.syncExplicitSources(ctx);err!=nil{return err}
	return catalog.fetch(ctx,nil)
}

func(catalog *labCatalog) fetch(ctx context.Context,override *[]string)error{
	control:=catalog.control
	ctx = proxyutils.WithProtocolPolicy(ctx,control.Protocols)
	ctx = proxyutils.WithLabSourceTransport(ctx,control.AllowHTTPSource)
	ctx = proxyutils.WithLabFetchWorkers(ctx,control.FetchWorkers)
	if lowMemoryProfile()||os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{ctx=proxyutils.WithLabSourceSpool(ctx,catalogSpoolDirectory(os.Getenv("SUB_CHECK_AUDIT_DIR")))}
	{
		ctx=proxyutils.WithLabSourceWindow(ctx,func(url string)(proxyutils.LabSourceWindow,error){
			rows,bytes:=catalogSnapshotBudget()
			w:=proxyutils.LabSourceWindow{MaxRows:rows,MaxBytes:bytes}
			err:=catalog.db.QueryRowContext(ctx,`SELECT coalesce(c.next_offset,0) FROM catalog_sources s LEFT JOIN catalog_source_cursor c ON c.source_id=s.id WHERE s.scope=? AND s.url=?`,catalog.scope,url).Scan(&w.Offset)
			if err==sql.ErrNoRows{err=nil}
			return w,err
		})
	}
	if override!=nil{
		ctx=proxyutils.WithLabSources(ctx,*override,control.FetchWorkers)
	}else if control.Sources != nil {
		ctx = proxyutils.WithLabSources(ctx,*control.Sources,control.FetchWorkers)
	}
	ctx = proxyutils.WithLabSourceFilter(ctx,func(url string)(bool,error){
		return catalog.due(ctx,url,time.Now())
	})
	ctx = proxyutils.WithLabSourceFingerprint(ctx,func(url,digest string)(bool,error){
		return catalog.matchesBody(ctx,url,digest)
	})
	ctx=proxyutils.WithLabSourceValidators(ctx,func(url string)(proxyutils.LabSourceVersion,error){return catalog.validators(ctx,url)})
	processed,successful := 0,0
	statuses:=map[string]int{}
	ctx = proxyutils.WithLabSourceSnapshot(ctx,func(url,status string,nodes []map[string]any,v proxyutils.LabSourceVersion) error {
		if err := catalog.recordVersion(ctx,url,status,nodes,time.Now(),v); err != nil {
			return err
		}
		processed++
		statuses[status]++
		switch status{case "ok","empty","cached","unchanged","partial":successful++}
		return nil
	})
	err := proxyutils.GetProxies(ctx,func([]map[string]any)error{return nil})
	slog.Info("Catalog source pass finished","recorded_sources",processed,"successful_sources",successful,"statuses",statuses,"interrupted",ctx.Err()!=nil)
	return err
}


// Only an authoritative explicit list can retire sources. Inherited remote
// lists may have been fetched partially; their old snapshots expire by age.
func (c *labCatalog) syncExplicitSources(ctx context.Context)error{
	var urls []string
	if c.control.Sources!=nil{urls=*c.control.Sources}else{
		if len(config.GlobalConfig.SubUrlsRemote)>0{return nil}
		urls=config.GlobalConfig.SubUrls
	}
	return c.syncInventory(ctx,urls,true)
}

func(c *labCatalog) syncInventory(ctx context.Context,urls []string,authoritative bool)error{
	if err:=guardStorageWAL(ctx,c.db,c.path);err!=nil{return err}
	tx,err:=c.db.BeginTx(ctx,nil)
	if err!=nil{return err}
	defer tx.Rollback()
	if err:=c.checkLock(ctx,tx);err!=nil{return err}
	if _,err=tx.ExecContext(ctx,"CREATE TEMP TABLE IF NOT EXISTS catalog_inventory(url TEXT PRIMARY KEY) WITHOUT ROWID");err!=nil{return err}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_inventory");err!=nil{return err}
	stmt,err:=tx.PrepareContext(ctx,"INSERT OR IGNORE INTO catalog_inventory VALUES(?)")
	if err!=nil{return err}
	defer stmt.Close()
	for _,url:=range urls{
		if _,err:=stmt.ExecContext(ctx,utils.WarpUrl(url));err!=nil{return err}
	}
	if err:=stmt.Close();err!=nil{return err}
	now:=time.Now().Unix()
	if _,err=tx.ExecContext(ctx,"INSERT INTO catalog_sources(scope,url,status) SELECT ?,url,'pending' FROM catalog_inventory WHERE true ON CONFLICT(scope,url) DO NOTHING",c.scope);err!=nil{return err}
	if _,err=tx.ExecContext(ctx,`INSERT INTO catalog_inventory_seen(source_id,seen) SELECT id,? FROM catalog_sources WHERE scope=? AND url IN (SELECT url FROM catalog_inventory) ON CONFLICT(source_id) DO UPDATE SET seen=excluded.seen`,now,c.scope);err!=nil{return err}
	if authoritative{
		if _,err=tx.ExecContext(ctx,"INSERT OR IGNORE INTO catalog_retired_sources SELECT id FROM catalog_sources WHERE scope=? AND url NOT IN (SELECT url FROM catalog_inventory)",c.scope);err!=nil{return err}
	}else{
		// Preserve partially discovered lists, but retire entries that have
		// not appeared in any discovery for a week.
		if _,err=tx.ExecContext(ctx,"INSERT OR IGNORE INTO catalog_retired_sources SELECT s.id FROM catalog_sources s JOIN catalog_inventory_seen i ON i.source_id=s.id WHERE s.scope=? AND i.seen<?",c.scope,now-7*86400);err!=nil{return err}
	}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_retired_sources WHERE source_id IN (SELECT id FROM catalog_sources WHERE scope=? AND url IN (SELECT url FROM catalog_inventory))",c.scope);err!=nil{return err}
	if _,err=tx.ExecContext(ctx,"INSERT OR IGNORE INTO catalog_retired_at SELECT source_id,? FROM catalog_retired_sources",now);err!=nil{return err}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_retired_at WHERE source_id NOT IN (SELECT source_id FROM catalog_retired_sources)");err!=nil{return err}
	return tx.Commit()
}


func(c *labCatalog) discover(ctx context.Context)error{
	if c.control.Sources!=nil||len(config.GlobalConfig.SubUrlsRemote)==0{return c.syncExplicitSources(ctx)}
	ctx=proxyutils.WithLabSourceTransport(ctx,c.control.AllowHTTPSource)
	urls:=proxyutils.ResolveLabSourceURLs(ctx)
	if err:=ctx.Err();err!=nil{return err}
	return c.syncInventory(ctx,urls,false)
}

// Small independently scheduled batches avoid making a source refresh wait
// behind the entire discovery catalog. Workers still reuse HTTP connections
// within a batch.
func(c *labCatalog) refreshDue(ctx context.Context,limit int,onlyExisting ...bool)(int,error){
	extra:=""
	if len(onlyExisting)>0&&onlyExisting[0]{extra=" AND EXISTS(SELECT 1 FROM catalog_memberships m WHERE m.source_id=s.id)"}
	rows,err:=c.readDB().QueryContext(ctx,`SELECT url FROM catalog_sources s WHERE scope=? AND next_refresh<=?
		AND NOT EXISTS(SELECT 1 FROM catalog_retired_sources r WHERE r.source_id=s.id)
		`+extra+` ORDER BY next_refresh,id LIMIT ?`,c.scope,time.Now().Unix(),limit)
	if err!=nil{return 0,err}
	var urls []string
	for rows.Next(){var u string;if err:=rows.Scan(&u);err!=nil{rows.Close();return 0,err};urls=append(urls,u)}
	err=rows.Err()
	rows.Close()
	if err!=nil||len(urls)==0{return len(urls),err}
	return len(urls),c.fetch(ctx,&urls)
}

func(c *labCatalog) seedSourceJobs(ctx context.Context,tx *sql.Tx,sid int64,now time.Time)error{
	scope:=c.jobScope()
	var present int
	if err:=tx.QueryRowContext(ctx,"SELECT EXISTS(SELECT 1 FROM catalog_source_job_seed WHERE scope=? AND source_id=?)",scope,sid).Scan(&present);err!=nil{return err}
	if present!=0{return nil}
	if _,err:=tx.ExecContext(ctx,`INSERT OR IGNORE INTO catalog_jobs(scope,config_id,class,next_probe,failures)
		SELECT ?,m.config_id,CASE WHEN t.hash IS NOT NULL THEN 2 WHEN n.alive=1 THEN 1 ELSE 0 END,coalesce(t.next_probe,0),coalesce(t.failures,0)
		FROM catalog_memberships m JOIN catalog_configs k ON k.id=m.config_id
		LEFT JOIN catalog_tombstones t ON t.scope=? AND t.hash=k.hash AND t.expires>?
		LEFT JOIN nodes n ON n.scope=? AND n.id=lower(hex(k.hash))
		WHERE m.source_id=? AND NOT EXISTS(SELECT 1 FROM catalog_jobs j WHERE j.scope=? AND j.config_id=m.config_id)
		ORDER BY m.config_id LIMIT ?`,scope,scope,now.Unix(),labScope(c.control),sid,scope,catalogSeedBatchLimit());err!=nil{return err}
	var missing bool
	if err:=tx.QueryRowContext(ctx,"SELECT EXISTS(SELECT 1 FROM catalog_memberships m WHERE m.source_id=? AND NOT EXISTS(SELECT 1 FROM catalog_jobs j WHERE j.scope=? AND j.config_id=m.config_id))",sid,scope).Scan(&missing);err!=nil{return err}
	if missing{return nil}
	_,err:=tx.ExecContext(ctx,"INSERT OR IGNORE INTO catalog_source_job_seed VALUES(?,?)",scope,sid)
	return err
}


// Only the engine holding the directory lease may clean crash leftovers.
func catalogSpoolDirectory(base string)string{
 if path:=os.Getenv("PROXY_LAB_SPOOL_DIR");path!=""{return path}
 return base
}
func cleanCatalogSpools(base string){
 base=catalogSpoolDirectory(base)
 entries,err:=os.ReadDir(base)
 if err!=nil{return}
 for _,entry:=range entries{
  if entry.IsDir()&&strings.HasPrefix(entry.Name(),".catalog-source-"){_ = os.RemoveAll(filepath.Join(base,entry.Name()))}
 }
}

// Bound source transactions on both desktop and router. Oversized snapshots
// retain their members and advance a rotating ordinal cursor.
func catalogSnapshotBudget()(int,int){
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")!="1"{return 16384,8<<20}
 limit,e:=catalogStorageLimit();if e!=nil{return 128,64<<10}
 return int(min(int64(384),max(int64(128),limit/(64<<10)))),int(min(int64(1<<20),max(int64(64<<10),limit/32)))
}

func catalogSeedBatchLimit()int{
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{return 512}
 return 1<<30
}
