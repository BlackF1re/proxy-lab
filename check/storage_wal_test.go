package check

import (
 "context"
 "database/sql"
 "os"
 "path/filepath"
 "testing"
 "time"
)

func TestStorageWALTruncatesReusedFile(t *testing.T){
 path:=filepath.Join(t.TempDir(),"wal.sqlite")
 db,e:=sql.Open(labSQLiteDriver,path);if e!=nil{t.Fatal(e)};defer db.Close()
 db.SetMaxOpenConns(1)
 for _,q:=range []string{"PRAGMA journal_mode=WAL","PRAGMA wal_autocheckpoint=0","CREATE TABLE x(id INTEGER PRIMARY KEY,body BLOB)"}{if _,e=db.Exec(q);e!=nil{t.Fatal(e)}}
 t.Setenv("PROXY_LAB_STORAGE_MANAGED","1")
 for i:=range 12{if _,e=db.Exec("INSERT INTO x VALUES(?,?)",i,make([]byte,512<<10));e!=nil{t.Fatal(e)}}
 st,e:=os.Stat(path+"-wal");if e!=nil||st.Size()<storageWALHighWater(){t.Fatal("fixture WAL did not grow",e)}
 if e=guardStorageWAL(context.Background(),db,path);e!=nil{t.Fatal(e)}
 st,e=os.Stat(path+"-wal");if e!=nil||st.Size()!=0{t.Fatal("WAL was not truncated",e)}
 var n int;if e=db.QueryRow("SELECT count(*) FROM x").Scan(&n);e!=nil||n!=12{t.Fatal(n,e)}
}

func TestStorageRoundAvoidsDuplicateMemberships(t *testing.T){
 c:=&LabControl{NetworkID:"test",FailureRetryMinutes:60,FailureMaxMinutes:240}
 s,e:=openLabStore(t.TempDir(),c,"run-1");if e!=nil{t.Fatal(e)};defer s.close()
 if e=s.saveSources(map[string]*auditSource{"a":{url:"https://example.org",status:"ok",parsed:1000}});e!=nil{t.Fatal(e)}
 var n int
 if e=s.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='memberships'").Scan(&n);e!=nil||n!=0{t.Fatal(n,e)}
 if e=s.db.QueryRow("SELECT count(*) FROM sources").Scan(&n);e!=nil||n!=1{t.Fatal(n,e)}
 if e=s.probe("a",map[string]any{"type":"ss","server":"example.com","password":"private"}, "",time.Now());e!=nil{t.Fatal(e)}
 var secret sql.NullString
 if e=s.db.QueryRow("SELECT json_extract(config,'$.password') FROM nodes").Scan(&secret);e!=nil||secret.Valid{t.Fatal("duplicated secret",e)}
}

func TestStorageWALPinnedReader(t *testing.T){
 t.Setenv("PROXY_LAB_STORAGE_MANAGED","1")
 path:=filepath.Join(t.TempDir(),"pinned.sqlite")
 writer,e:=sql.Open(labSQLiteDriver,path);if e!=nil{t.Fatal(e)};defer writer.Close()
 writer.SetMaxOpenConns(1)
 for _,q:=range []string{"PRAGMA journal_mode=WAL","PRAGMA busy_timeout=100","PRAGMA wal_autocheckpoint=0","CREATE TABLE x(id INTEGER PRIMARY KEY,body BLOB)"}{if _,e=writer.Exec(q);e!=nil{t.Fatal(e)}}
 reader,e:=sql.Open(labSQLiteDriver,path);if e!=nil{t.Fatal(e)};defer reader.Close()
 tx,e:=reader.Begin();if e!=nil{t.Fatal(e)};defer tx.Rollback()
 var n int;if e=tx.QueryRow("SELECT count(*) FROM x").Scan(&n);e!=nil{t.Fatal(e)}
 for i:=range 10{if _,e=writer.Exec("INSERT INTO x VALUES(?,?)",i,make([]byte,512<<10));e!=nil{t.Fatal(e)}}
 if e=guardStorageWAL(context.Background(),writer,path);e==nil{t.Fatal("pinned WAL accepted")}
 if e=tx.Rollback();e!=nil{t.Fatal(e)}
 if e=guardStorageWAL(context.Background(),writer,path);e!=nil{t.Fatal(e)}
 if e=writer.QueryRow("SELECT count(*) FROM x").Scan(&n);e!=nil||n!=10{t.Fatal(n,e)}
}
