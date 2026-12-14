//go:build linux

package check

import("os";"strings")

func mountIdentityMatches(raw,path,id string)bool{
 for _,line:=range strings.Split(raw,"\n"){
  fields:=strings.Fields(line)
  if len(fields)>6&&fields[0]==id&&fields[4]==path{return true}
 }
 return false
}
func catalogStoragePresent()bool{
 id:=os.Getenv("PROXY_LAB_STORAGE_MOUNT_ID")
 if id==""{return true}
 raw,e:=os.ReadFile("/proc/self/mountinfo")
 return e==nil&&mountIdentityMatches(string(raw),os.Getenv("PROXY_LAB_STORAGE_MOUNT"),id)
}
