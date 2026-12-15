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
	catalogNew = 0
	catalogAlive = 1
	catalogFailed = 2
	catalogLease = 15*time.Minute
)

type catalogJob struct {
	id int64
	token string
	node map[string]any
	class int
	latency time.Duration
	failures int
	suspected bool
	preferred string
	timeout time.Duration
}

type catalogSample struct {
	Passed bool `json:"passed"`
	Mbps float64 `json:"mbps"`
}

func (c *labCatalog) jobScope() string {
	window,passes:=0,0
	if c.control.Quality!=nil{window,passes=c.control.Quality.QualityWindow,c.control.Quality.QualityMinPasses}
	dns,_:=json.Marshal(config.GlobalConfig.DNS)
	return fmt.Sprintf("%x",sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d|%s",c.scope,labScope(c.control),labQualityPolicy(c.control),window,passes,dns))))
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
		if _,err:=tx.Exec(q);err!=nil{return err}
	}
	return nil
}

// Membership freshness is independent of probe freshness. A failed download
// retains its previous snapshot, but cannot keep it active forever.
func (c *labCatalog) sourceCutoff(now time.Time) int64 {
	return now.Add(-max(7*24*time.Hour,3*time.Duration(c.control.SourceRefreshMinutes)*time.Minute)).Unix()
}

const catalogActive = `EXISTS(SELECT 1 FROM catalog_memberships m JOIN catalog_sources s ON s.id=m.source_id
	LEFT JOIN catalog_partial_seen seen ON seen.source_id=m.source_id AND seen.config_id=m.config_id
	WHERE m.config_id=j.config_id AND s.scope=? AND max(coalesce(s.last_success,0),coalesce(seen.seen,0))>=?
	AND NOT EXISTS(SELECT 1 FROM catalog_retired_sources r WHERE r.source_id=s.id))`

// Backfill previous catalog rows a bounded range at a time. New source
// snapshots also insert tasks directly, including reappearing configurations.
func (c *labCatalog) seedJobs(ctx context.Context, limit int) (int,error) {
	if err:=guardStorageWAL(ctx,c.db,c.path);err!=nil{return 0,err}
	tx,err:=c.db.BeginTx(ctx,nil)
	if err!=nil{return 0,err}
	defer tx.Rollback()
	if err:=c.checkLock(ctx,tx);err!=nil{return 0,err}
	scope:=c.jobScope()
	var cursor int64
	err=tx.QueryRowContext(ctx,"SELECT last_id FROM catalog_seed WHERE scope=?",scope).Scan(&cursor)
	if err!=nil && err!=sql.ErrNoRows{return 0,err}
	var end sql.NullInt64
	err=tx.QueryRowContext(ctx,"SELECT max(id) FROM (SELECT id FROM catalog_configs WHERE id>? ORDER BY id LIMIT ?)",cursor,limit).Scan(&end)
	if err!=nil{return 0,err}
	if !end.Valid{return 0,tx.Commit()}
	res,err:=tx.ExecContext(ctx,`INSERT OR IGNORE INTO catalog_jobs(scope,config_id)
		SELECT ?,j.config_id FROM (SELECT id AS config_id FROM catalog_configs WHERE id>? AND id<=?) j WHERE `+catalogActive,
		scope,cursor,end.Int64,c.scope,c.sourceCutoff(time.Now()))
	if err!=nil{return 0,err}
	if _,err=tx.ExecContext(ctx,"INSERT INTO catalog_seed(scope,last_id) VALUES(?,?) ON CONFLICT(scope) DO UPDATE SET last_id=excluded.last_id",scope,end.Int64);err!=nil{return 0,err}
	n,err:=res.RowsAffected()
	if err!=nil{return 0,err}
	return int(n),tx.Commit()
}

func decodeCatalogConfig(raw []byte,node *map[string]any)error{
	return yaml.Unmarshal(raw,node)
}

func catalogToken()(string,error){
	var b [16]byte
	_,err:=rand.Read(b[:])
	return hex.EncodeToString(b[:]),err
}

// claimJob uses a durable lease and compare-and-swap completion. A worker
// that resumes after its lease expires cannot overwrite a newer observation.
func (c *labCatalog) claimJob(ctx context.Context, quality bool, preferred int, now time.Time)(*catalogJob,error){
	token,err:=catalogToken()
	if err!=nil{return nil,err}
	return storageWrite(c.batch,c.db,ctx,func(tx *sql.Tx)(*catalogJob,error){
	var err error
	if err:=c.checkLock(ctx,tx);err!=nil{return nil,err}
	scope:=c.jobScope()
	j:=&catalogJob{token:token}
	var raw []byte
	var name string
	var ms,hintMS int64
	classes:=[]int{preferred,catalogNew,catalogAlive,catalogFailed}
	if quality {classes=[]int{preferred,1-preferred}}
	due,until,lease:="next_probe","probe_until","probe_lease"
	extra:=""
	if quality{
		due,until,lease="next_quality","quality_until","quality_lease"
		extra=" AND j.probe_checked>=? AND j.eligible=?"
	}
	found:=false
	for _,class:=range classes{
		args:=[]any{scope,class,now.Unix(),now.Unix(),c.scope,c.sourceCutoff(now)}
		if quality{args[1]=catalogAlive;args=append(args,now.Add(-c.probeFreshness()).Unix(),class)}
		query:=`SELECT j.config_id,j.class,j.latency_ms,k.config,j.failures,coalesce(h.preferred,''),coalesce(h.timeout_ms,0),susp.config_id IS NOT NULL,
			coalesce((SELECT m.name FROM catalog_memberships m JOIN catalog_sources s ON s.id=m.source_id WHERE m.config_id=j.config_id AND s.scope=j_scope.scope ORDER BY m.source_id LIMIT 1),'')
			FROM catalog_jobs j JOIN catalog_configs k ON k.id=j.config_id
			LEFT JOIN catalog_probe_hints h ON h.scope=j.scope AND h.config_id=j.config_id
			LEFT JOIN catalog_suspicions susp ON susp.scope=j.scope AND susp.config_id=j.config_id
			CROSS JOIN (SELECT ? AS scope) j_scope
			WHERE j.scope=? AND j.class=? AND j.`+due+`<=? AND j.`+until+`<=? AND `+catalogActive+extra+
			" ORDER BY j."+due+",j.config_id LIMIT 1"
		args=append([]any{c.scope},args...)
		err=tx.QueryRowContext(ctx,query,args...).Scan(&j.id,&j.class,&ms,&raw,&j.failures,&j.preferred,&hintMS,&j.suspected,&name)
		if err==sql.ErrNoRows{continue}
		if err!=nil{return nil,err}
		found=true
		break
	}
	if !found{return nil,nil}
	// Decode as the normal YAML input does: JSON numbers become ordinary Go
	// ints through yaml.v3 when possible, preserving adapter field types.
	if err=decodeCatalogConfig(raw,&j.node);err!=nil{return nil,err}
	if name==""{name=fmt.Sprintf("catalog-%d",j.id)}
	j.node["name"]=name
	j.latency=time.Duration(ms)*time.Millisecond
	j.timeout=time.Duration(hintMS)*time.Millisecond
	if _,err=tx.ExecContext(ctx,"UPDATE catalog_jobs SET "+lease+"=?,"+until+"=? WHERE scope=? AND config_id=?",token,now.Add(catalogLease).Unix(),scope,j.id);err!=nil{return nil,err}
	return j,nil
	})
}

func (c *labCatalog) probeFreshness()time.Duration{
	return max(30*time.Minute,3*time.Duration(c.control.IntervalMinutes)*time.Minute)
}
func (c *labCatalog) qualityFreshness()time.Duration{
	return max(time.Hour,3*c.qualityRefresh())
}
func(c *labCatalog) qualityRefresh()time.Duration{
	if c.qualityInterval>0{return c.qualityInterval}
	return c.workingInterval()
}
func(c *labCatalog) failureDelay(failures int)time.Duration{
	d:=retryDelay(c.control.FailureRetryMinutes,c.control.FailureMaxMinutes,failures)
	if failures<6{return d}
	// Chronic failures cannot consume the entire discovery budget. Keep
	// the user-configured short backoff for newly failed nodes.
	cold:=7*24*time.Hour
	for i:=6;i<failures&&cold<180*24*time.Hour;i++{cold=min(2*cold,180*24*time.Hour)}
	return max(d,cold,time.Duration(c.coldRetry.Load()))
}
func (c *labCatalog) workingInterval()time.Duration{
	return time.Duration(c.control.IntervalMinutes)*time.Minute
}
func (c *labCatalog) releaseJob(ctx context.Context,j *catalogJob,quality bool,now time.Time)error{
	due,lease,until:="next_probe","probe_lease","probe_until"
	if quality{due,lease,until="next_quality","quality_lease","quality_until"}
	_,err:=storageWrite(c.batch,c.db,ctx,func(tx *sql.Tx)(bool,error){
		_,err:=tx.ExecContext(ctx,"UPDATE catalog_jobs SET "+lease+"='',"+until+"=0,"+due+"=? WHERE scope=? AND config_id=? AND "+lease+"=?",now.Add(2*time.Minute).Unix(),c.jobScope(),j.id,j.token)
		return err==nil,err
	})
	return err
}

func appendCatalogSample(raw []byte,s catalogSample,window int)([]byte,rollingScore,error){
	var samples []catalogSample
	if len(raw)>0{
		if err:=json.Unmarshal(raw,&samples);err!=nil{return nil,rollingScore{},err}
	}
	samples=append(samples,s)
	window=max(1,min(10,window))
	if len(samples)>window{samples=samples[len(samples)-window:]}
	score:=rollingScore{Samples:len(samples)}
	var speeds []float64
	for _,sample:=range samples{
		if sample.Passed{score.Passes++}
		if sample.Mbps>0{speeds=append(speeds,sample.Mbps)}
	}
	if len(speeds)>0{
		sort.Float64s(speeds)
		i:=len(speeds)/2
		score.Median=speeds[i]
		if len(speeds)%2==0{score.Median=(speeds[i-1]+speeds[i])/2}
	}
	b,err:=json.Marshal(samples)
	return b,score,err
}

func (c *labCatalog) completeProbe(ctx context.Context,j *catalogJob,alive bool,latency time.Duration,now time.Time,reasons ...string)(bool,error){
	return storageWrite(c.batch,c.db,ctx,func(tx *sql.Tx)(bool,error){
	var err error
	if err:=c.checkLock(ctx,tx);err!=nil{return false,err}
	scope:=c.jobScope()
	var class,failures int
	var samples []byte
	err=tx.QueryRowContext(ctx,"SELECT class,failures,samples FROM catalog_jobs WHERE scope=? AND config_id=? AND probe_lease=? AND probe_until>?",scope,j.id,j.token,now.Unix()).Scan(&class,&failures,&samples)
	if err==sql.ErrNoRows{return false,nil}
	if err!=nil{return false,err}
	if alive{
		_,err=tx.ExecContext(ctx,`UPDATE catalog_jobs SET class=1,failures=0,probe_checked=?,latency_ms=?,next_probe=?,probe_lease='',probe_until=0,
			next_quality=CASE WHEN class<>1 THEN 0 ELSE next_quality END WHERE scope=? AND config_id=?`,
			now.Unix(),latency.Milliseconds(),now.Add(c.workingInterval()).Unix(),scope,j.id)
	}else{
		failures++
		samples,_,err=appendCatalogSample(samples,catalogSample{},c.control.Quality.QualityWindow)
		if err!=nil{return false,err}
		_,err=tx.ExecContext(ctx,`UPDATE catalog_jobs SET class=2,failures=?,probe_checked=?,latency_ms=0,next_probe=?,probe_lease='',probe_until=0,
			eligible=0,result=NULL,samples=?,quality_lease='',quality_until=0,next_quality=0 WHERE scope=? AND config_id=?`,
			failures,now.Unix(),now.Add(c.failureDelay(failures)).Unix(),samples,scope,j.id)
	}
	if err!=nil{return false,err}
	if alive&&j.timeout>0{
		if _,err=tx.ExecContext(ctx,"INSERT INTO catalog_probe_hints VALUES(?,?,?,?) ON CONFLICT(scope,config_id) DO UPDATE SET preferred=excluded.preferred,timeout_ms=excluded.timeout_ms",scope,j.id,j.preferred,j.timeout.Milliseconds());err!=nil{return false,err}
	}
	if _,err=tx.ExecContext(ctx,"DELETE FROM catalog_suspicions WHERE scope=? AND config_id=?",scope,j.id);err!=nil{return false,err}
	reason:="failed"
	if alive{reason="ok"}else if len(reasons)>0&&reasons[0]!=""{reason=reasons[0]}
	if err:=writeCatalogObservation(ctx,tx,scope,j.id,now.Unix(),0,alive,reason,latency.Milliseconds(),nil);err!=nil{return false,err}
	return true,nil
	})
}

type catalogPoolResult struct {
	Result Result `json:"result"`
	Score rollingScore `json:"score"`
	Expires int64 `json:"expires"`
}

func (c *labCatalog) completeQuality(ctx context.Context,j *catalogJob,r Result,o qualityOutcome,now time.Time)(bool,error){
	return storageWrite(c.batch,c.db,ctx,func(tx *sql.Tx)(bool,error){
	var err error
	if err:=c.checkLock(ctx,tx);err!=nil{return false,err}
	scope:=c.jobScope()
	var failures int
	var samples []byte
	err=tx.QueryRowContext(ctx,"SELECT quality_failures,samples FROM catalog_jobs WHERE scope=? AND config_id=? AND class=1 AND quality_lease=? AND quality_until>?",scope,j.id,j.token,now.Unix()).Scan(&failures,&samples)
	if err==sql.ErrNoRows{return false,nil}
	if err!=nil{return false,err}
	passed:=o.stage=="passed" && r.QualityPassed
	samples,score,err:=appendCatalogSample(samples,catalogSample{Passed:passed,Mbps:o.large},c.control.Quality.QualityWindow)
	if err!=nil{return false,err}
	eligible:=passed && score.Samples>=c.control.Quality.QualityWindow && score.Passes>=c.control.Quality.QualityMinPasses
	next:=now.Add(c.qualityRefresh())
	if passed&&!eligible{next=now.Add(min(c.workingInterval(),30*time.Minute))}
	var result []byte
	if passed{
		failures=0
		result,err=json.Marshal(catalogPoolResult{Result:r,Score:score})
		if err!=nil{return false,err}
	}else{
		failures++
		next=now.Add(retryDelay(c.control.QualityRetryMinutes,c.control.QualityRetryMaxMinutes,failures))
	}
	_,err=tx.ExecContext(ctx,`UPDATE catalog_jobs SET quality_checked=?,quality_failures=?,next_quality=?,quality_lease='',quality_until=0,eligible=?,result=?,samples=? WHERE scope=? AND config_id=?`,
		now.Unix(),failures,next.Unix(),eligible,result,samples,scope,j.id)
	if err!=nil{return false,err}
	diagnostic,err:=json.Marshal(map[string]any{"policy":labQualityPolicy(c.control),"stage":o.stage,"large_mbps":o.large,"country":o.country,"egress_state":o.egressState,"content_passes":o.content})
	if err!=nil{return false,err}
	if err:=writeCatalogObservation(ctx,tx,scope,j.id,now.Unix(),1,passed,o.stage,j.latency.Milliseconds(),diagnostic);err!=nil{return false,err}
	return true,nil
	})
}

func (c *labCatalog) pool(ctx context.Context,now time.Time,limit int)([]catalogPoolResult,error){
	rows,err:=c.db.QueryContext(ctx,`SELECT j.result,j.probe_checked,j.quality_checked,
		(SELECT max(max(coalesce(s.last_success,0),coalesce(seen.seen,0))) FROM catalog_memberships m JOIN catalog_sources s ON s.id=m.source_id LEFT JOIN catalog_partial_seen seen ON seen.source_id=m.source_id AND seen.config_id=m.config_id WHERE m.config_id=j.config_id AND s.scope=? AND NOT EXISTS(SELECT 1 FROM catalog_retired_sources r WHERE r.source_id=s.id)) FROM catalog_jobs j
		WHERE j.scope=? AND j.class=1 AND j.eligible=1 AND j.quality_checked>=? AND j.probe_checked>=? AND `+catalogActive+
		" ORDER BY j.quality_checked DESC,j.config_id LIMIT ?",
		c.scope,c.jobScope(),now.Add(-c.qualityFreshness()).Unix(),now.Add(-c.probeFreshness()).Unix(),c.scope,c.sourceCutoff(now),limit)
	if err!=nil{return nil,err}
	defer rows.Close()
	out:=make([]catalogPoolResult,0,min(limit,128))
	var bytesUsed int
	policyCtx:=proxyutils.WithProtocolPolicy(ctx,c.control.Protocols)
	for rows.Next(){
		var raw []byte
		var probe,quality,source int64
		if err:=rows.Scan(&raw,&probe,&quality,&source);err!=nil{return nil,err}
		bytesUsed+=len(raw)
		if bytesUsed>catalogPoolByteLimit(){break}
		var p catalogPoolResult
		decoder:=json.NewDecoder(bytes.NewReader(raw))
		if err:=decoder.Decode(&p);err!=nil{return nil,err}
		p.Expires=min(probe+int64(c.probeFreshness()/time.Second),quality+int64(c.qualityFreshness()/time.Second),source+now.Unix()-c.sourceCutoff(now))
		if p.Expires<=now.Unix(){continue}
		rawProxy,err:=json.Marshal(p.Result.Proxy)
		if err!=nil{return nil,err}
		if err:=decodeCatalogConfig(rawProxy,&p.Result.Proxy);err!=nil{return nil,err}
		if proxyutils.ProtocolAllowed(policyCtx,p.Result.Proxy){out=append(out,p)}
	}
	return out,rows.Err()
}

// Small catalogs must not serialize a publication larger than their working
// storage. This bounds raw pool bytes; profile files are additionally
// constrained by the bounded runtime filesystem.
func catalogPoolByteLimit()int{
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{
  if n,e:=catalogStorageLimit();e==nil{return int(min(int64(8<<20),max(int64(128<<10),n/16)))}
 }
 return 8<<20
}

func writeCatalogObservation(ctx context.Context,tx *sql.Tx,scope string,id,checked int64,kind int,passed bool,reason string,latency int64,quality []byte)error{
 // Rolling quality scores are already durable in catalog_jobs.samples.
 // On a managed router retain a small recent diagnostic window, not an
 // unlimited second copy of all availability/quality checks.
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{
  if _,e:=tx.ExecContext(ctx,`DELETE FROM catalog_observations WHERE id IN (
   SELECT id FROM catalog_observations WHERE scope=? AND config_id=? AND kind=? ORDER BY checked DESC,id DESC LIMIT 64 OFFSET 2)`,scope,id,kind);e!=nil{return e}
 }
 _,e:=tx.ExecContext(ctx,"INSERT INTO catalog_observations(scope,config_id,checked,kind,passed,reason,latency_ms,quality) VALUES(?,?,?,?,?,?,?,?)",scope,id,checked,kind,passed,reason,latency,quality)
 return e
}
