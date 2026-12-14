//go:build !linux

package check

// The logical SQLite budget still applies on other platforms.
func catalogDiskFree(string)int64{return -1}
