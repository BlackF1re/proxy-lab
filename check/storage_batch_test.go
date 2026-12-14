package check

import (
 "context"
 "database/sql"
 "errors"
 "fmt"
 "path/filepath"
 "sync"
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
