//go:build !linux

package check

func(r *catalogResource)sample()(float64,float64){return -1,-1}
