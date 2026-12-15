//go:build linux

package check

import "testing"

func TestStorageMountIdentity(t *testing.T){
 raw:="21 1 8:1 / /mnt/disk rw - ext4 /dev/sda1 rw\n22 1 0:30 / /overlay rw - tmpfs tmpfs rw\n"
 if !mountIdentityMatches(raw,"/mnt/disk","21"){t.Fatal("mount missing")}
 if mountIdentityMatches(raw,"/mnt/disk","22")||mountIdentityMatches(raw,"/mnt/other","21"){t.Fatal("accepted wrong mount")}
 if mountIdentityMatches("31 1 8:2 / /mnt/disk rw - ext4 /dev/sdb1 rw\n","/mnt/disk","21"){t.Fatal("accepted replacement device")}
}
