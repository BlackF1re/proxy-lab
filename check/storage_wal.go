package check

import (
 "context"
 "database/sql"
 "fmt"
 "os"
 "time"
)

// journal_size_limit only trims reusable WAL space after checkpointing. It
// cannot cap an active transaction or a WAL pinned by a concurrent reader.
// Refuse new writes when the high-water mark cannot be reclaimed. Never
// remove/truncate a live SQLite journal using filesystem operations.
func storageWALHighWater()int64{
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{return 4<<20}
 return 16<<20
}
func guardStorageWAL(ctx context.Context,db *sql.DB,path string)error{
 if path==""{return nil}
 if !catalogStoragePresent(){return fmt.Errorf("selected storage mount unavailable")}
 st,e:=os.Stat(path+"-wal")
 if os.IsNotExist(e){return nil}
 if e!=nil{return e}
 if st.Size()<storageWALHighWater(){return nil}
 ctx,cancel:=context.WithTimeout(ctx,5*time.Second)
 defer cancel()
 var busy,frames,done int
 if e=db.QueryRowContext(ctx,"PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy,&frames,&done);e!=nil{return fmt.Errorf("SQLite WAL checkpoint: %w",e)}
 if busy!=0||done<frames{return fmt.Errorf("SQLite WAL checkpoint blocked (%d of %d pages); refusing additional writes",done,frames)}
 st,e=os.Stat(path+"-wal")
 if e==nil&&st.Size()>=storageWALHighWater(){return fmt.Errorf("SQLite WAL did not shrink after checkpoint")}
 if e!=nil&&!os.IsNotExist(e){return e}
 return nil
}
