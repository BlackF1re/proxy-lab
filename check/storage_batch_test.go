package check

import (
 "context"
 "database/sql"
 "errors"
 "fmt"
 "path/filepath"
 "sync"
 "os"
 "strings"
 "strconv"
 "testing"
 "time"
)

func TestStorageBatchCommitsAndIsolation(t *testing.T){
 db,err:=sql.Open(labSQLiteDriver,filepath.Join(t.TempDir(),"batch.sqlite"));if err!=nil{t.Fatal(err)}
 defer db.Close()
 db.SetMaxOpenConns(1)
 if _,err=db.Exec("CREATE TABLE items(id INTEGER PRIMARY KEY)");err!=nil{t.Fatal(err)}
 b:=newStorageBatch(db,50*time.Millisecond)
 var wg sync.WaitGroup
 start:=make(chan struct{})
 for i:=range 32{
  wg.Add(1)
  go func(){defer wg.Done();<-start
   _,e:=storageWrite(b,db,context.Background(),func(tx *sql.Tx)(bool,error){
    _,e:=tx.Exec("INSERT INTO items VALUES(?)",i)
    if e==nil&&i==7{return false,errors.New("rollback only this item")}
    return e==nil,e
   })
   if (i==7)!=(e!=nil){t.Error(i,e)}
  }()
 }
 close(start);wg.Wait()
 b.close()
 var n int
 if err=db.QueryRow("SELECT count(*) FROM items").Scan(&n);err!=nil||n!=31{t.Fatal(n,err)}
 if b.commits.Load()>=31||b.operations.Load()!=31{t.Fatal(fmt.Sprintf("commits=%d operations=%d",b.commits.Load(),b.operations.Load()))}
 if _,err=storageWrite(b,db,context.Background(),func(tx *sql.Tx)(bool,error){return true,nil});err==nil{t.Fatal("closed queue accepted write")}
}

func TestStorageBatchCancellation(t *testing.T){
 db,err:=sql.Open(labSQLiteDriver,filepath.Join(t.TempDir(),"cancel.sqlite"));if err!=nil{t.Fatal(err)}
 defer db.Close()
 b:=newStorageBatch(db,20*time.Millisecond);defer b.close()
 ctx,cancel:=context.WithCancel(context.Background());cancel()
 _,err=storageWrite(b,db,ctx,func(tx *sql.Tx)(bool,error){t.Error("canceled request executed");return true,nil})
 if !errors.Is(err,context.Canceled){t.Fatal(err)}
}


// Same deterministic workload, with normal SQLite durability in both modes.
// The test proves transaction coalescing; process IO counters are diagnostic
// and are not an estimate of raw NAND/NOR erase cycles.
func TestStorageWriteAmplification(t *testing.T){
 for _,batched:=range []bool{false,true}{
  name:="direct";if batched{name="batched"}
  if mode:=os.Getenv("PROXY_LAB_WRITE_TEST_MODE");mode!=""&&mode!=name{continue}
  t.Run(name,func(t *testing.T){
   db,err:=sql.Open(labSQLiteDriver,filepath.Join(t.TempDir(),"write.sqlite"));if err!=nil{t.Fatal(err)}
   defer db.Close()
   db.SetMaxOpenConns(1)
   for _,q:=range []string{"PRAGMA journal_mode=WAL","PRAGMA synchronous=FULL","CREATE TABLE items(id INTEGER PRIMARY KEY,body TEXT)"}{if _,err=db.Exec(q);err!=nil{t.Fatal(err)}}
   delay:=time.Duration(0);if batched{delay=50*time.Millisecond}
   b:=newStorageBatch(db,delay)
   before:=storageIOBytes()
   var wg sync.WaitGroup
   start:=make(chan struct{})
   for i:=range 64{
    wg.Add(1)
    go func(){defer wg.Done();<-start
     _,err:=storageWrite(b,db,context.Background(),func(tx *sql.Tx)(bool,error){
      _,err:=tx.Exec("INSERT INTO items VALUES(?,?)",i,strings.Repeat("x",1024))
      return err==nil,err
     })
     if err!=nil{t.Error(err)}
    }()
   }
   close(start);wg.Wait()
   b.close()
   if _,err=db.Exec("PRAGMA wal_checkpoint(TRUNCATE)");err!=nil{t.Fatal(err)}
   var n int
   if err=db.QueryRow("SELECT count(*) FROM items").Scan(&n);err!=nil||n!=64{t.Fatal(n,err)}
   commits:=uint64(64)
   if batched{commits=b.commits.Load();if commits>=64||b.operations.Load()!=64{t.Fatal(commits,b.operations.Load())}}
   t.Logf("STORAGE_WRITE_RESULT mode=%s rows=%d commits=%d process_write_bytes=%d",name,n,commits,storageIOBytes()-before)
  })
 }
}

func storageIOBytes()int64{
 raw,err:=os.ReadFile("/proc/self/io");if err!=nil{return 0}
 for _,line:=range strings.Split(string(raw),"\n"){
  fields:=strings.Fields(line)
  if len(fields)==2&&fields[0]=="write_bytes:"{n,_:=strconv.ParseInt(fields[1],10,64);return n}
 }
 return 0
}

func TestStorageBatchSQLiteFull(t *testing.T){
 db,err:=sql.Open(labSQLiteDriver,filepath.Join(t.TempDir(),"full.sqlite"));if err!=nil{t.Fatal(err)}
 defer db.Close()
 db.SetMaxOpenConns(1)
 for _,q:=range []string{"CREATE TABLE items(id INTEGER PRIMARY KEY,body BLOB)","PRAGMA max_page_count=16"}{if _,err=db.Exec(q);err!=nil{t.Fatal(err)}}
 b:=newStorageBatch(db,20*time.Millisecond)
 _,err=storageWrite(b,db,context.Background(),func(tx *sql.Tx)(bool,error){
  _,err:=tx.Exec("INSERT INTO items VALUES(?,?)",1,make([]byte,1<<20));return err==nil,err
 })
 if err==nil{t.Fatal("oversized transaction unexpectedly succeeded")}
 b.close()
 var n int
 if err=db.QueryRow("SELECT count(*) FROM items").Scan(&n);err!=nil||n!=0{t.Fatal(n,err)}
 var integrity string
 if err=db.QueryRow("PRAGMA integrity_check").Scan(&integrity);err!=nil||integrity!="ok"{t.Fatal(integrity,err)}
}

func TestOverdueWritesDrainTogether(t *testing.T) {
 db,err:=sql.Open(labSQLiteDriver,filepath.Join(t.TempDir(),"backlog.sqlite"))
 if err!=nil{t.Fatal(err)}
 defer db.Close()
 b:=&storageBatch{db:db,delay:time.Minute,queue:make(chan storageBatchRequest,8),done:make(chan struct{})}
 results:=make(chan storageBatchResult,8)
 for range 8{
  b.queue<-storageBatchRequest{queued:time.Now().Add(-2*time.Minute),ctx:context.Background(),done:results,run:func(tx *sql.Tx)(any,error){
   _,e:=tx.Exec("CREATE TABLE IF NOT EXISTS backlog(id INTEGER PRIMARY KEY)")
   return true,e
  }}
 }
 go b.loop()
 defer b.close()
 select{
 case result:=<-results:
  if result.err!=nil{t.Fatal(result.err)}
 case <-time.After(3*time.Second):t.Fatal("overdue writes waited a second batch interval")
 }
 if b.operations.Load()!=8||b.commits.Load()!=1{t.Fatal("backlog split across commits")}
}
