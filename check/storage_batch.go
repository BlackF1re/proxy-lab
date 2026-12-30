package check

import (
 "context"
 "database/sql"
 "fmt"
 "os"
 "strconv"
 "sync"
 "sync/atomic"
 "time"
)

// Queue bounded by both operation count and delay. Requests are acknowledged
// only after their containing transaction commits. No SQL transaction is held
// open while collecting the batch. Each operation has an isolated savepoint.
type storageBatchRequest struct {
 queued time.Time
 ctx context.Context
 run func(*sql.Tx)(any,error)
 done chan storageBatchResult
}
type storageBatchResult struct{ value any; err error }
type storageBatch struct {
 db *sql.DB
 path string
 delay time.Duration
 queue chan storageBatchRequest
 done chan struct{}
 mu sync.RWMutex
 closed bool
 commits,operations atomic.Uint64
 slowest atomic.Int64
 waitMicros,txnMicros,requestCount,batchCount atomic.Uint64
}

func(b *storageBatch) latencyMS()(float64,float64){
 if b==nil{return 0,0}
 return float64(b.waitMicros.Load())/1000/float64(max(uint64(1),b.requestCount.Load())),float64(b.txnMicros.Load())/1000/float64(max(uint64(1),b.batchCount.Load()))
}

func storageBatchDelay()(time.Duration,error){
 raw:=os.Getenv("PROXY_LAB_WRITE_BATCH_MS")
 if raw==""{return 10*time.Millisecond,nil}
 if raw=="0"{return 0,nil}
 n,err:=strconv.Atoi(raw)
 if err!=nil||n<10||n>2000{return 0,fmt.Errorf("invalid write batch delay (10..2000 ms)")}
 return time.Duration(n)*time.Millisecond,nil
}

func newStorageBatch(db *sql.DB, delay time.Duration,paths ...string)*storageBatch{
 if delay==0&&len(paths)==0{return nil}
 b:=&storageBatch{db:db,delay:delay,queue:make(chan storageBatchRequest,64),done:make(chan struct{})}
 if len(paths)>0{b.path=paths[0]}
 go b.loop()
 return b
}

func(b *storageBatch)close(){
 if b==nil{return}
 b.mu.Lock()
 if !b.closed{b.closed=true;close(b.queue)}
 b.mu.Unlock()
 <-b.done
}

func(b *storageBatch)loop(){
 defer close(b.done)
 for first:=range b.queue{
  group:=[]storageBatchRequest{first}
  // Time spent behind the previous transaction counts toward the delay.
  // Drain the backlog even when the oldest request is already overdue.
  if b.delay>0 {
   deadline:=first.queued.Add(b.delay)
   var timer *time.Timer
  collect:
   for len(group)<32{
    select{
    case req,ok:=<-b.queue:
     if !ok{break collect}
     group=append(group,req)
     continue
    default:
    }
    remaining:=time.Until(deadline)
    if remaining<=0{break}
    if timer==nil{timer=time.NewTimer(remaining)}
    select{
    case req,ok:=<-b.queue:
     if !ok{break collect}
     group=append(group,req)
    case <-timer.C:break collect
    }
   }
   if timer!=nil{timer.Stop()}
  }
  b.execute(group)
 }
}

func(b *storageBatch)execute(group []storageBatchRequest){
 started:=time.Now()
 results:=make([]storageBatchResult,len(group))
 ctx,cancel:=context.WithTimeout(context.Background(),75*time.Second)
 defer cancel()
 var tx *sql.Tx
 var err error
 if err=guardStorageWAL(ctx,b.db,b.path);err==nil{
  if !catalogStoragePresent(){err=fmt.Errorf("selected storage mount unavailable")}else{tx,err=b.db.BeginTx(ctx,nil)}
 }
 committed:=uint64(0)
 if err==nil{
  defer tx.Rollback()
  for i,q:=range group{
   if e:=q.ctx.Err();e!=nil{results[i].err=e;continue}
   // A single request can use the enclosing transaction as its savepoint.
   if len(group)==1{
    results[i].value,err=q.run(tx)
    if err!=nil{_ = tx.Rollback();break}
    committed++
    continue
   }
   if _,err=tx.ExecContext(ctx,"SAVEPOINT proxy_lab_batch");err!=nil{break}
   v,e:=q.run(tx)
   if e!=nil{
    results[i].err=e
    if _,err=tx.ExecContext(ctx,"ROLLBACK TO proxy_lab_batch");err!=nil{break}
   }else{results[i].value=v;committed++}
   if _,err=tx.ExecContext(ctx,"RELEASE proxy_lab_batch");err!=nil{break}
  }
  if err==nil{err=tx.Commit()}
  if err==nil&&committed>0{b.commits.Add(1);b.operations.Add(committed)}
 }
 b.txnMicros.Add(uint64(time.Since(started).Microseconds()))
 b.batchCount.Add(1)
 b.requestCount.Add(uint64(len(group)))
 for i,q:=range group{
  if !q.queued.IsZero(){b.waitMicros.Add(uint64(max(int64(0),started.Sub(q.queued).Microseconds())))}
  if err!=nil{results[i]=storageBatchResult{err:err}}
  q.done<-results[i]
 }
}

func storageWrite[T any](b *storageBatch,db *sql.DB,ctx context.Context,fn func(*sql.Tx)(T,error))(T,error){
 var zero T
 if !catalogStoragePresent(){return zero,fmt.Errorf("selected storage mount unavailable")}
 if b==nil{
  tx,err:=db.BeginTx(ctx,nil)
  if err!=nil{return zero,err}
  defer tx.Rollback()
  v,err:=fn(tx)
  if err!=nil{return zero,err}
  if err=tx.Commit();err!=nil{return zero,err}
  return v,nil
 }
 start:=time.Now()
 q:=storageBatchRequest{queued:start,ctx:ctx,done:make(chan storageBatchResult,1),run:func(tx *sql.Tx)(any,error){return fn(tx)}}
 b.mu.RLock()
 if b.closed{b.mu.RUnlock();return zero,sql.ErrConnDone}
 select{
 case <-ctx.Done():b.mu.RUnlock();return zero,ctx.Err()
 case b.queue<-q:b.mu.RUnlock()
 }
 // Once admitted, wait for the definitive transaction outcome, even if the
 // caller's context expires. This prevents a worker reusing a job while its
 // previous completion can still commit.
 result:=<-q.done
 elapsed:=time.Since(start).Milliseconds()
 for old:=b.slowest.Load();old<elapsed;old=b.slowest.Load(){
  if b.slowest.CompareAndSwap(old,elapsed){break}
 }
 if result.err!=nil{return zero,result.err}
 return result.value.(T),nil
}
