//go:build linux

package check

import "syscall"

func catalogDiskFree(path string)int64{
	var stat syscall.Statfs_t
	if syscall.Statfs(path,&stat)!=nil{return -1}
	return int64(stat.Bavail)*int64(stat.Bsize)
}
