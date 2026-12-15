package check

import (
	"context"
	"database/sql"
	"time"
)

// The cache is private, network-scoped, and bounded. Expired or failed
// subscriptions are never silently reused as if they had been downloaded.
type sourceCache struct {
	store *labStore
	control *LabControl
}

func (c *sourceCache) Lookup(raw string) ([]byte,bool,error) {
	return c.lookup(raw,time.Now())
}
func (c *sourceCache) lookup(raw string, now time.Time) ([]byte,bool,error) {
	if c.control.ForceFull {return nil,false,nil}
	var updated int64
	var failures int
	var status string
	var size int
	err:=c.store.db.QueryRow("SELECT updated,failures,status,coalesce(length(body),0) FROM source_cache WHERE scope=? AND id=?",c.store.scope,sourceID(raw)).Scan(&updated,&failures,&status,&size)
	if err==sql.ErrNoRows {return nil,false,nil}
	if err!=nil {return nil,false,err}
	age:=now.Sub(time.Unix(updated,0))
	if age<0 {return nil,false,nil}
	if failures>0 {
		return nil,age<retryDelay(c.control.SourceRetryMinutes,c.control.SourceRetryMaxMinutes,failures),nil
	}
	if status!="ok" || size==0 || age>=time.Duration(c.control.SourceRefreshMinutes)*time.Minute {return nil,false,nil}
	var body []byte
	err=c.store.db.QueryRow("SELECT body FROM source_cache WHERE scope=? AND id=?",c.store.scope,sourceID(raw)).Scan(&body)
	if err==sql.ErrNoRows {return nil,false,nil}
	return body,false,err
}

func (c *sourceCache) Record(raw string, body []byte,status string) error {
	return c.record(raw,body,status,time.Now())
}
func (c *sourceCache) record(raw string,body []byte,status string,now time.Time) error {
	// Skip caching oversized subscriptions; they are still checked fresh.
	if status!="ok" || len(body)>4<<20 {body=nil}
	failures:=1
	if status=="ok" {failures=0}
	if err:=guardStorageWAL(context.Background(),c.store.db,c.store.path);err!=nil{return err}
	tx,err:=c.store.db.Begin();if err!=nil{return err};defer tx.Rollback()
	_,err=tx.Exec("INSERT INTO source_cache(scope,id,body,updated,failures,status) VALUES(?,?,?,?,?,?) ON CONFLICT(scope,id) DO UPDATE SET body=excluded.body,updated=excluded.updated,failures=CASE WHEN excluded.failures=0 THEN 0 ELSE source_cache.failures+1 END,status=excluded.status",c.store.scope,sourceID(raw),body,now.Unix(),failures,status)
	if err!=nil{return err}
	// Keep at most 128 MiB of body bytes (32 MiB on constrained devices).
	// Remove the oldest cached bodies, not their retry metadata.
	limit:=int64(128<<20);if lowMemoryProfile(){limit=32<<20}
	var used int64
	if err=tx.QueryRow("SELECT bytes FROM source_cache_usage WHERE singleton=1").Scan(&used);err!=nil{return err}
	if used>limit {
		_,err=tx.Exec("UPDATE source_cache SET body=NULL WHERE rowid IN (SELECT rowid FROM (SELECT rowid, sum(length(body)) OVER (ORDER BY updated,rowid) AS running, length(body) AS n FROM source_cache WHERE body IS NOT NULL) WHERE running-n < ?)",used-limit)
		if err!=nil{return err}
	}
	return tx.Commit()
}
