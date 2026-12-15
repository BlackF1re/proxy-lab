//go:build !linux

package utils
func preferenceFree(string)int64{return -1}
