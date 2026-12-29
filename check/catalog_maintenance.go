package check

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func initCatalogMaintenance(tx *sql.Tx)error{
	for _,q:=range []string{
		"CREATE TABLE IF NOT EXISTS catalog_inventory_seen(source_id INTEGER PRIMARY KEY,seen INTEGER NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_retired_at(source_id INTEGER PRIMARY KEY,retired INTEGER NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_orphans(config_id INTEGER PRIMARY KEY,since INTEGER NOT NULL)",
		"CREATE INDEX IF NOT EXISTS catalog_orphan_age ON catalog_orphans(since,config_id)",
		"CREATE TABLE IF NOT EXISTS catalog_tombstones(scope TEXT NOT NULL,hash BLOB NOT NULL,next_probe INTEGER NOT NULL,failures INTEGER NOT NULL,expires INTEGER NOT NULL,PRIMARY KEY(scope,hash)) WITHOUT ROWID",
		"CREATE INDEX IF NOT EXISTS catalog_tombstone_expiry ON catalog_tombstones(expires)",
		"CREATE TABLE IF NOT EXISTS catalog_scope_use(scope TEXT PRIMARY KEY,last_used INTEGER NOT NULL)",
		"CREATE TABLE IF NOT EXISTS catalog_source_job_seed(scope TEXT NOT NULL,source_id INTEGER NOT NULL,PRIMARY KEY(scope,source_id)) WITHOUT ROWID",
		"CREATE TABLE IF NOT EXISTS catalog_gc_cursor(singleton INTEGER PRIMARY KEY CHECK(singleton=1),last_id INTEGER NOT NULL)",
		"INSERT OR IGNORE INTO catalog_gc_cursor VALUES(1,0)",
        "CREATE TABLE IF NOT EXISTS catalog_expiry_scan(singleton INTEGER PRIMARY KEY,sid INTEGER,cid INTEGER)",
        "INSERT OR IGNORE INTO catalog_expiry_scan VALUES(1,0,0)",
	}{
		if _,err:=tx.Exec(q);err!=nil{return err}
	}
	return nil
}

// Maintenance is deliberately incremental. It never VACUUMs or removes
// legacy round data. SQLite reuses freed pages on future inserts.
func(c *labCatalog) maintain(ctx context.Context,now time.Time,compact ...bool)error{
	if err:=guardStorageWAL(ctx,c.db,c.path);err!=nil{return err}
	tx,err:=c.db.BeginTx(ctx,nil)
	if err!=nil{return err}
	defer tx.Rollback()
	if err:=c.checkLock(ctx,tx);err!=nil{return err}
	stamp:=now.Unix()
	if _,err=tx.ExecContext(ctx,"INSERT INTO catalog_scope_use VALUES(?,?) ON CONFLICT(scope) DO UPDATE SET last_used=excluded.last_used",c.jobScope(),stamp);err!=nil{return err}
	// Backfill orphan timestamps from catalogs created before retention.
	var cursor int64
	if err=tx.QueryRowContext(ctx,"SELECT last_id FROM catalog_gc_cursor WHERE singleton=1").Scan(&cursor);err!=nil{return err}
	var end sql.NullInt64
	if err=tx.QueryRowContext(ctx,"SELECT max(id) FROM (SELECT id FROM catalog_configs WHERE id>? ORDER BY id LIMIT 4096)",cursor).Scan(&end);err!=nil{return err}
	if end.Valid{
		if _,err=tx.ExecContext(ctx,"INSERT OR IGNORE INTO catalog_orphans SELECT k.id,? FROM catalog_configs k WHERE k.id>? AND k.id<=? AND NOT EXISTS(SELECT 1 FROM catalog_memberships m WHERE m.config_id=k.id)",stamp,cursor,end.Int64);err!=nil{return err}
		cursor=end.Int64
	}else{cursor=0}
	if _,err=tx.ExecContext(ctx,"UPDATE catalog_gc_cursor SET last_id=? WHERE singleton=1",cursor);err!=nil{return err}
	if _,err=tx.ExecContext(ctx,"CREATE TEMP TABLE IF NOT EXISTS catalog_gc_ids(id INTEGER PRIMARY KEY)");err!=nil{return err}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_gc_ids");err!=nil{return err}
	// Expired/retired source snapshots are removed in small batches.
	// Partial feeds can have no last_success and hundreds of thousands of
    // fresh memberships. Bound checks as well as deletes per transaction.
    for _,q:=range []string{
        "CREATE TEMP TABLE IF NOT EXISTS catalog_expiry_window(source_id INTEGER,config_id INTEGER,PRIMARY KEY(source_id,config_id)) WITHOUT ROWID",
        "DELETE FROM catalog_expiry_window",
        `INSERT INTO catalog_expiry_window SELECT source_id,config_id FROM catalog_memberships
         WHERE (source_id,config_id)>(SELECT sid,cid FROM catalog_expiry_scan WHERE singleton=1)
         ORDER BY source_id,config_id LIMIT 512`,
    }{if _,err=tx.ExecContext(ctx,q);err!=nil{return err}}
    var sid int64
    err=tx.QueryRowContext(ctx,`SELECT m.source_id FROM catalog_expiry_window m CROSS JOIN catalog_sources s ON s.id=m.source_id
        LEFT JOIN catalog_partial_seen seen ON seen.source_id=m.source_id AND seen.config_id=m.config_id
        WHERE max(coalesce(s.last_success,0),coalesce(seen.seen,0))<? OR EXISTS(SELECT 1 FROM catalog_retired_at r WHERE r.source_id=s.id AND r.retired<?)
        ORDER BY m.source_id,m.config_id LIMIT 1`,stamp-30*86400,stamp-7*86400).Scan(&sid)
    if err!=nil&&err!=sql.ErrNoRows{return err}
    if err==sql.ErrNoRows{
        if _,e:=tx.ExecContext(ctx,`UPDATE catalog_expiry_scan SET (sid,cid)=(
          SELECT source_id,config_id FROM (SELECT source_id,config_id FROM catalog_expiry_window WHERE (SELECT count(*) FROM catalog_expiry_window)=512
          UNION ALL SELECT 0,0) ORDER BY source_id DESC,config_id DESC LIMIT 1) WHERE singleton=1`);e!=nil{return e}
    }
    if err==nil{
		if _,err=tx.ExecContext(ctx,`INSERT INTO catalog_gc_ids SELECT m.config_id FROM catalog_expiry_window m CROSS JOIN catalog_sources s ON s.id=m.source_id LEFT JOIN catalog_partial_seen seen ON seen.source_id=m.source_id AND seen.config_id=m.config_id WHERE m.source_id=? AND (max(coalesce(s.last_success,0),coalesce(seen.seen,0))<? OR EXISTS(SELECT 1 FROM catalog_retired_at r WHERE r.source_id=s.id AND r.retired<?)) ORDER BY m.config_id LIMIT 2048`,sid,stamp-30*86400,stamp-7*86400);err!=nil{return err}
		if _,err=tx.ExecContext(ctx,"INSERT OR IGNORE INTO catalog_orphans SELECT g.id,? FROM catalog_gc_ids g WHERE NOT EXISTS(SELECT 1 FROM catalog_memberships m WHERE m.config_id=g.id AND m.source_id<>?)",stamp,sid);err!=nil{return err}
		for _,q:=range []string{
			"DELETE FROM catalog_partial_seen WHERE source_id=? AND config_id IN (SELECT id FROM catalog_gc_ids)",
			"DELETE FROM catalog_memberships WHERE source_id=? AND config_id IN (SELECT id FROM catalog_gc_ids)",
			"DELETE FROM catalog_source_versions WHERE source_id=?",
			"DELETE FROM catalog_http_validators WHERE source_id=?",
			"DELETE FROM catalog_source_job_seed WHERE source_id=?",
		}{if _,err=tx.ExecContext(ctx,q,sid);err!=nil{return err}}
		if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_gc_ids");err!=nil{return err}
	}
	// Orphans spend seven days in quarantine. Keep only a compact, scoped
	// failure tombstone for a further 30 days.
	if _,err=tx.ExecContext(ctx,`INSERT INTO catalog_gc_ids SELECT o.config_id FROM catalog_orphans o WHERE o.since<? AND NOT EXISTS(SELECT 1 FROM catalog_memberships m WHERE m.config_id=o.config_id) ORDER BY o.since,o.config_id LIMIT 1024`,stamp-7*86400);err!=nil{return err}
	if _,err=tx.ExecContext(ctx,`INSERT INTO catalog_tombstones(scope,hash,next_probe,failures,expires)
		SELECT j.scope,k.hash,max(j.next_probe,?),j.failures,? FROM catalog_gc_ids g JOIN catalog_configs k ON k.id=g.id JOIN catalog_jobs j ON j.config_id=k.id WHERE j.class=2
		ON CONFLICT(scope,hash) DO UPDATE SET next_probe=excluded.next_probe,failures=excluded.failures,expires=excluded.expires`,stamp+86400,stamp+30*86400);err!=nil{return err}
	for _,q:=range []string{
		"DELETE FROM catalog_probe_hints WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
		"DELETE FROM catalog_suspicions WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
		"DELETE FROM catalog_observations WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
		"DELETE FROM catalog_jobs WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
		"DELETE FROM catalog_configs WHERE id IN (SELECT id FROM catalog_gc_ids)",
		"DELETE FROM catalog_orphans WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
		"DELETE FROM catalog_gc_ids",
	}{if _,err=tx.ExecContext(ctx,q);err!=nil{return err}}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_tombstones WHERE (scope,hash) IN (SELECT scope,hash FROM catalog_tombstones WHERE expires<=? ORDER BY expires LIMIT 4096)",stamp);err!=nil{return err}
	// Keep detailed observations for 30 days. Incremental deletion
	// avoids a large blocking transaction on the hot writer.
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_observations WHERE id IN (SELECT id FROM catalog_observations WHERE checked<? ORDER BY checked,id LIMIT 8192)",stamp-30*86400);err!=nil{return err}
	// On a bounded catalog reclaim history earlier, not active configuration
	// identities or current eligibility. Rolling samples live in jobs.
	if len(compact)>0&&compact[0]{
		if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_observations WHERE id IN (SELECT id FROM catalog_observations WHERE checked<? ORDER BY checked,id LIMIT 4096)",stamp-3600);err!=nil{return err}
	}
	// Under storage pressure, release retired acquisition policies and
	// very old confirmed failures in small increments. Never evict a fresh,
	// eligible or leased configuration. Managed devices retain a bounded
	// rolling working set instead of filling permanently with dead nodes.
	if len(compact)>0&&compact[0]{
		if err:=c.reclaimManagedCatalog(ctx,tx,stamp);err!=nil{return err}
	}
	// Retain previous policy state for rollback for 30 days, then drop it
	// incrementally. A newly selected old scope can be re-seeded.
	var stale string
	err=tx.QueryRowContext(ctx,"SELECT scope FROM catalog_scope_use WHERE scope<>? AND last_used<? ORDER BY last_used LIMIT 1",c.jobScope(),stamp-30*86400).Scan(&stale)
	if err!=nil&&err!=sql.ErrNoRows{return err}
	if err==nil{
		if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_jobs WHERE scope=? AND config_id IN (SELECT config_id FROM catalog_jobs WHERE scope=? LIMIT 2048)",stale,stale);err!=nil{return err}
		var any int
		if err=tx.QueryRowContext(ctx,"SELECT EXISTS(SELECT 1 FROM catalog_jobs WHERE scope=?)",stale).Scan(&any);err!=nil{return err}
		if any==0{
			for _,q:=range []string{"DELETE FROM catalog_probe_hints WHERE scope=?","DELETE FROM catalog_suspicions WHERE scope=?","DELETE FROM catalog_seed WHERE scope=?","DELETE FROM catalog_source_job_seed WHERE scope=?","DELETE FROM catalog_scope_use WHERE scope=?"}{if _,err=tx.ExecContext(ctx,q,stale);err!=nil{return err}}
		}
	}
	return tx.Commit()
}

// Used pages, not file length: SQLite can reuse freelist pages. Keep
// substantial headroom below max_page_count for updates and indexes.
func catalogAtCapacity(ctx context.Context,tx *sql.Tx)(bool,error){
 var pages,free,size int64
 for _,q:=range []struct{d *int64;s string}{{&pages,"PRAGMA page_count"},{&free,"PRAGMA freelist_count"},{&size,"PRAGMA page_size"}}{
  if e:=tx.QueryRowContext(ctx,q.s).Scan(q.d);e!=nil{return false,e}
 }
 limit,e:=catalogStorageLimit();if e!=nil{return false,e}
 return (pages-free)*size>=limit*55/100,nil
}

func catalogStorageLimit()(int64,error){
	value:=os.Getenv("PROXY_LAB_CATALOG_MAX_MIB")
	if value==""{return 8<<30,nil}
	n,err:=strconv.ParseInt(value,10,64)
	if err!=nil||n<8||n>1048576{return 0,fmt.Errorf("invalid PROXY_LAB_CATALOG_MAX_MIB (8..1048576)")}
	return n<<20,nil
}

func(r *catalogRuntime) measureStorage(ctx context.Context){
	var pages,free,size int64
	for _,q:=range []struct{dst *int64;query string}{{&pages,"PRAGMA page_count"},{&free,"PRAGMA freelist_count"},{&size,"PRAGMA page_size"}}{
		if err:=r.catalog.db.QueryRowContext(ctx,q.query).Scan(q.dst);err!=nil{return}
	}

	used:=(pages-free)*size
	// Stop acquisition early, but keep revalidating the existing catalog
	// while actual filesystem reserve remains intact.
	threshold:=r.storageLimit*55/100
	r.catalogFull.Store(used>=threshold)
	if st,err:=os.Stat(filepath.Join(r.base,"lab.sqlite-wal"));err==nil{used+=st.Size()}
	r.storageBytes.Store(used)
	r.measureStorageHeadroom()
}

func catalogStorageReserve()int64{
 reserve:=int64(128<<20)
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{
  reserve=8<<20
  if n,e:=strconv.ParseInt(os.Getenv("PROXY_LAB_STORAGE_RESERVE_MIB"),10,64);e==nil&&n>=4&&n<=1048576{reserve=n<<20}
 }
 return reserve
}

func(r *catalogRuntime) measureStorageHeadroom(){
 available:=catalogDiskFree(r.base)
 r.freeBytes.Store(available)
 pressure:=!catalogStoragePresent()||(available>=0&&available<catalogStorageReserve())
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"&&available<0{pressure=true}
 r.diskPressure.Store(pressure)
}

func(c *labCatalog) reclaimManagedCatalog(ctx context.Context,tx *sql.Tx,stamp int64)error{
 // Older acquisition scopes (e.g. changed protocol selection) can be
 // reacquired if reselected; reclaim their memberships first.
 if _,e:=tx.ExecContext(ctx,`DELETE FROM catalog_gc_ids`);e!=nil{return e}
 var sid int64
 e:=tx.QueryRowContext(ctx,`SELECT s.id FROM catalog_sources s WHERE s.scope<>? AND EXISTS(SELECT 1 FROM catalog_memberships m WHERE m.source_id=s.id) ORDER BY s.id LIMIT 1`,c.scope).Scan(&sid)
 if e!=nil&&e!=sql.ErrNoRows{return e}
 if e==nil{
  for _,q:=range []string{
   "INSERT INTO catalog_gc_ids SELECT config_id FROM catalog_memberships WHERE source_id=? LIMIT 256",
   "DELETE FROM catalog_partial_seen WHERE source_id=? AND config_id IN (SELECT id FROM catalog_gc_ids)",
   "DELETE FROM catalog_memberships WHERE source_id=? AND config_id IN (SELECT id FROM catalog_gc_ids)",
   "DELETE FROM catalog_source_versions WHERE source_id=?",
   "DELETE FROM catalog_http_validators WHERE source_id=?",
   "DELETE FROM catalog_source_job_seed WHERE source_id=?",
   "UPDATE catalog_sources SET next_refresh=0,last_success=NULL WHERE id=?",
  }{if _,e=tx.ExecContext(ctx,q,sid);e!=nil{return e}}
  // INSERT statement above has only one source placeholder.
  if _,e=tx.ExecContext(ctx,"DELETE FROM catalog_gc_ids WHERE EXISTS(SELECT 1 FROM catalog_memberships m WHERE m.config_id=catalog_gc_ids.id)");e!=nil{return e}
 }else{
  // Avoid configurations with any nonfailed, leased, or eligible job in
  // any policy. A small aged batch is sufficient to make forward progress.
  if _,e=tx.ExecContext(ctx,`INSERT INTO catalog_gc_ids SELECT j.config_id FROM catalog_jobs j WHERE j.scope=? AND j.class=2 AND j.failures>=2 AND j.probe_checked<? AND NOT EXISTS(SELECT 1 FROM catalog_jobs other WHERE other.config_id=j.config_id AND (other.class<>2 OR other.eligible<>0 OR other.probe_lease<>'' OR other.quality_lease<>'')) ORDER BY j.probe_checked,j.config_id LIMIT 128`,c.jobScope(),stamp-86400);e!=nil{return e}
 }
 // Compact tombstones preserve backoff even after dropping a full config.
 if _,e=tx.ExecContext(ctx,`INSERT INTO catalog_tombstones(scope,hash,next_probe,failures,expires)
  SELECT j.scope,k.hash,max(j.next_probe,?),j.failures,? FROM catalog_gc_ids g JOIN catalog_configs k ON k.id=g.id JOIN catalog_jobs j ON j.config_id=k.id WHERE j.class=2
  ON CONFLICT(scope,hash) DO UPDATE SET next_probe=excluded.next_probe,failures=excluded.failures,expires=excluded.expires`,stamp+86400,stamp+7*86400);e!=nil{return e}
 // Reset validators for every affected source before removing a relation;
 // otherwise a 304 could falsely certify an evicted snapshot.
 for _,q:=range []string{
  "DELETE FROM catalog_source_versions WHERE source_id IN (SELECT source_id FROM catalog_memberships WHERE config_id IN (SELECT id FROM catalog_gc_ids))",
  "DELETE FROM catalog_http_validators WHERE source_id IN (SELECT source_id FROM catalog_memberships WHERE config_id IN (SELECT id FROM catalog_gc_ids))",
  "DELETE FROM catalog_source_job_seed WHERE source_id IN (SELECT source_id FROM catalog_memberships WHERE config_id IN (SELECT id FROM catalog_gc_ids))",
  "DELETE FROM catalog_partial_seen WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_memberships WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_probe_hints WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_suspicions WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_observations WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_jobs WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_configs WHERE id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_orphans WHERE config_id IN (SELECT id FROM catalog_gc_ids)",
  "DELETE FROM catalog_gc_ids",
 }{if _,e=tx.ExecContext(ctx,q);e!=nil{return e}}
 return nil
}
