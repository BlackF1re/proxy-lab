//go:build linux

package check

import (
 "log/slog"
 "os"
 "path/filepath"
 "strconv"
 "strings"
 "syscall"
)

// Linux nice is per thread. Lower (never raise) the priority of existing Go
// threads; later threads inherit their parent's nice value. Managed OpenWrt
// already starts the whole process with nice +10. Failure is nonfatal.
func ApplyCatalogBackgroundPriority(){
 failed:=false
 for pass:=0;pass<2;pass++{
  tasks,e:=os.ReadDir("/proc/self/task")
  if e!=nil{failed=true;break}
  for _,task:=range tasks{
   id,e:=strconv.Atoi(task.Name());if e!=nil{continue}
   raw,e:=os.ReadFile(filepath.Join("/proc/self/task",task.Name(),"stat"));if e!=nil{continue}
   text:=string(raw);end:=strings.LastIndex(text,")")
   if end<0{continue}
   fields:=strings.Fields(text[end+1:])
   // Field 3 starts after comm, field 19 is nice.
   if len(fields)<=16{continue}
   n,e:=strconv.Atoi(fields[16]);if e!=nil||n>=10{continue}
   if e=syscall.Setpriority(syscall.PRIO_PROCESS,id,10);e!=nil&&e!=syscall.ESRCH{failed=true}
  }
 }
 if failed{slog.Warn("Background nice priority not fully available")}
}
