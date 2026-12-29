package check

import (
 "context"
 "database/sql"
 "encoding/hex"
 "encoding/json"
 "fmt"
 "os"
 "path/filepath"
 "sort"
 "strings"
 "time"
)

// Read only the current catalog policy, never create or migrate tables from
// an HTTP request. The returned rows expose no connection credentials.
func readCatalog(base string,control *LabControl)(*labCatalog,error){
 path:=filepath.Join(base,"lab.sqlite")
 if _,err:=os.Stat(path);os.IsNotExist(err){return nil,nil}else if err!=nil{return nil,err}
 db,err:=sql.Open(labSQLiteDriver,path)
 if err!=nil{return nil,err}
 db.SetMaxOpenConns(1)
 if _,err=db.Exec("PRAGMA query_only=ON");err!=nil{db.Close();return nil,err}
 if _,err=db.Exec("PRAGMA busy_timeout=2000");err!=nil{db.Close();return nil,err}
 var exists int
 if err=db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='catalog_observations'").Scan(&exists);err!=nil||exists==0{db.Close();return nil,err}
 scope,err:=catalogAcquisitionScope(control)
 if err!=nil{db.Close();return nil,err}
 return &labCatalog{db:db,scope:scope,control:control},nil
}

func ReadCatalogNodes(base string,control *LabControl,filter,query string,offset int,order ...string)([]LabNodeRow,error){
 return readCatalogNodes(context.Background(),base,control,filter,query,offset,order...)
}

func readCatalogNodes(parent context.Context,base string,control *LabControl,filter,query string,offset int,order ...string)([]LabNodeRow,error){
 out:=make([]LabNodeRow,0,100)
 c,err:=readCatalog(base,control)
 if err!=nil||c==nil{return out,err}
 defer c.db.Close()
 ctx,cancel:=context.WithTimeout(parent,10*time.Second)
 defer cancel()
 condition:=""
 switch filter{
 case "alive":condition=" AND j.class=1 AND j.probe_checked>0 AND j.probe_checked>=? AND "+catalogNoSuspicion
 case "failed":condition=" AND j.class=2"
 case "quality":condition=" AND j.class=1 AND j.eligible=1 AND j.probe_checked>=? AND j.quality_checked>=? AND "+catalogNoSuspicion
 case "","all":
 default:return nil,fmt.Errorf("invalid node filter")
 }
 if offset<0||offset>10000000{return nil,fmt.Errorf("invalid offset")}
 now:=time.Now()
 if interval,err:=catalogQualityInterval();err==nil{c.qualityInterval=interval}
 args:=[]any{c.jobScope(),c.scope,c.sourceCutoff(now)}
 if query!="" {
  condition=` AND (instr(lower(json_extract(k.config,'$.server')),lower(?))>0
   OR instr(lower(hex(k.hash)),lower(?))>0
   OR instr(lower(json_extract(k.config,'$.type')),lower(?))>0)`+condition
  args=append(args,query,query,query)
 }
 probeCutoff:=now.Add(-c.probeFreshness()).Unix()
 qualityCutoff:=now.Add(-c.qualityFreshness()).Unix()
 if filter=="alive"{args=append(args,probeCutoff)}
 if filter=="quality"{args=append(args,probeCutoff,qualityCutoff)}
 args=append(args,offset,probeCutoff,qualityCutoff,c.jobScope())
 sortKey,direction:="j.probe_checked"," DESC"
 qualityJoin:=` LEFT JOIN catalog_observations o ON o.id=(SELECT id FROM catalog_observations WHERE scope=j.scope AND config_id=j.config_id AND kind=1 ORDER BY checked DESC,id DESC LIMIT 1)`
 sortJoin:=""
 needsSortConfig:=query!=""
 jobs:="catalog_jobs j"
 tieDirection:=" ASC"
 if len(order)>0{
  allowed:=map[string]string{"server":"json_extract(k.config,'$.server')","protocol":"json_extract(k.config,'$.type')","checked":"j.probe_checked","state":"j.class","speed":"CAST(json_extract(o.quality,'$.large_mbps') AS REAL)","latency":"j.latency_ms","country":"json_extract(o.quality,'$.country')"}
  if col,ok:=allowed[order[0]];ok{
   sortKey,direction=col," ASC"
   if len(order)>1&&order[1]=="desc"{direction=" DESC"}
   needsSortConfig=needsSortConfig||order[0]=="server"||order[0]=="protocol"
   if order[0]=="speed"||order[0]=="country"{sortJoin=qualityJoin}
   if order[0]=="latency"&&filter=="alive"{
    jobs+=" INDEXED BY catalog_alive_latency"
    tieDirection=direction
   }
  }
 }
 if (filter=="alive"||filter=="quality")&&jobs=="catalog_jobs j"{jobs+=" INDEXED BY catalog_probe_due"}
 if needsSortConfig{sortJoin=" JOIN catalog_configs k ON k.id=j.config_id"+sortJoin}
 rows,err:=c.db.QueryContext(ctx,`WITH page AS MATERIALIZED (
 SELECT j.config_id,`+sortKey+` AS sort_value FROM `+jobs+sortJoin+`
 WHERE j.scope=? AND `+catalogActive+condition+`
 ORDER BY sort_value`+direction+`,j.config_id`+tieDirection+` LIMIT 100 OFFSET ?
 )
 SELECT lower(hex(k.hash)),coalesce(json_extract(k.config,'$.server'),''),coalesce(json_extract(k.config,'$.type'),''),j.probe_checked,j.class=1 AND j.probe_checked>0,
 CASE WHEN j.probe_checked=0 THEN 'pending' WHEN j.class=1 THEN 'ok' ELSE coalesce(p.reason,'failed') END,j.latency_ms,CASE WHEN j.class=1 THEN o.quality ELSE NULL END,
 j.class=1 AND j.eligible=1 AND j.probe_checked>=? AND j.quality_checked>=?
 FROM page CROSS JOIN catalog_jobs j ON j.config_id=page.config_id
 JOIN catalog_configs k ON k.id=j.config_id`+qualityJoin+`
 LEFT JOIN catalog_observations p ON j.class=2 AND p.id=(SELECT id FROM catalog_observations WHERE scope=j.scope AND config_id=j.config_id AND kind=0 ORDER BY checked DESC,id DESC LIMIT 1)
 WHERE j.scope=? ORDER BY page.sort_value`+direction+`,page.config_id`+tieDirection,args...)
 if err!=nil{return nil,err}
 defer rows.Close()
 for rows.Next(){
  var v LabNodeRow
  var raw []byte
  if err=rows.Scan(&v.ID,&v.Server,&v.Protocol,&v.Checked,&v.Alive,&v.Reason,&v.LatencyMS,&raw,&v.Eligible);err!=nil{return nil,err}
  if json.Valid(raw){v.Quality=json.RawMessage(raw)}
  out=append(out,v)
 }
 return out,rows.Err()
}

func ReadCatalogNodeHistory(base string,control *LabControl,id string)(LabNodeHistory,error){
 out:=LabNodeHistory{Rows:make([]LabObservation,0,30)}
 hash,err:=hex.DecodeString(id)
 if err!=nil||len(hash)!=32{return out,fmt.Errorf("invalid config ID")}
 c,err:=readCatalog(base,control)
 if err!=nil||c==nil{return out,err}
 defer c.db.Close()
 ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second)
 defer cancel()
 rows,err:=c.db.QueryContext(ctx,`SELECT o.kind,o.checked,o.passed,o.reason,o.latency_ms,o.quality FROM catalog_observations o JOIN catalog_configs k ON k.id=o.config_id
 WHERE o.scope=? AND k.hash=? ORDER BY o.checked DESC,o.id DESC LIMIT 30`,c.jobScope(),hash)
 if err!=nil{return out,err}
 defer rows.Close()
 speeds:=make([]float64,0,30)
 for rows.Next(){
  var v LabObservation
  var kind int
  var passed bool
  var raw []byte
  if err=rows.Scan(&kind,&v.Checked,&passed,&v.Reason,&v.LatencyMS,&raw);err!=nil{return out,err}
  v.Run="catalog-probe"
  v.Alive=passed
  if kind==0{out.PrimarySamples++;if passed{out.PrimaryPassed++}}else{
   v.Run="catalog-quality"
   v.Alive=true
   out.QualitySamples++
   if passed{out.QualityPassed++}
   if json.Valid(raw){
    v.Quality=json.RawMessage(raw)
    var q struct{Speed float64 `json:"large_mbps"`}
    if json.Unmarshal(raw,&q)==nil&&q.Speed>0{speeds=append(speeds,q.Speed)}
   }
  }
  out.Rows=append(out.Rows,v)
 }
 if err=rows.Err();err!=nil{return out,err}
 sort.Float64s(speeds)
 if n:=len(speeds);n>0{out.MedianMbps=(speeds[(n-1)/2]+speeds[n/2])/2}
 return out,nil
}


// ReadCatalogNodeConfigs retrieves stored configurations by stable catalog ID.
// The API is read-only and resolves IDs in bounded batches to keep SQL queries
// below SQLite's parameter limit.
func ReadCatalogNodeConfigs(base string, control *LabControl, ids []string) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(ids))
	if len(ids) == 0 { return out, nil }
	if len(ids) > 5000 { return nil, fmt.Errorf("too many selected node IDs") }
	hashes := make([][]byte, 0, len(ids))
	wanted := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 32 { return nil, fmt.Errorf("invalid config ID") }
		key := strings.ToLower(id)
		if _, ok := wanted[key]; ok { continue }
		wanted[key] = struct{}{}
		hashes = append(hashes, raw)
	}
	c, err := readCatalog(base, control)
	if err != nil || c == nil { return out, err }
	defer c.db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for start := 0; start < len(hashes); start += 400 {
		end := min(start+400, len(hashes))
		args := []any{c.jobScope()}
		marks := make([]string, 0, end-start)
		for _, hash := range hashes[start:end] {
			marks = append(marks, "?")
			args = append(args, hash)
		}
		query := `SELECT lower(hex(k.hash)),k.config
			FROM catalog_jobs j JOIN catalog_configs k ON k.id=j.config_id
			WHERE j.scope=? AND k.hash IN (` + strings.Join(marks, ",") + `)`
		rows, err := c.db.QueryContext(ctx, query, args...)
		if err != nil { return nil, err }
		for rows.Next() {
			var id string
			var raw []byte
			if err = rows.Scan(&id, &raw); err != nil { rows.Close(); return nil, err }
			if !json.Valid(raw) { rows.Close(); return nil, fmt.Errorf("invalid stored configuration") }
			out[id] = append(json.RawMessage(nil), raw...)
		}
		if err = rows.Err(); err != nil { rows.Close(); return nil, err }
		rows.Close()
	}
	return out, nil
}

func ReadCatalogNodeConfig(base string, control *LabControl, id string) (map[string]any, error) {
	configs, err := ReadCatalogNodeConfigs(base, control, []string{id})
	if err != nil { return nil, err }
	raw, ok := configs[strings.ToLower(id)]
	if !ok { return nil, sql.ErrNoRows }
	var node map[string]any
	if err = json.Unmarshal(raw, &node); err != nil || node == nil {
		return nil, fmt.Errorf("invalid stored configuration")
	}
	return node, nil
}
