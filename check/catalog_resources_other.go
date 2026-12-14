//go:build !linux

package check

import "time"

func(r *catalogResource)sample()(float64,float64,float64){
 return r.processCPU(time.Now(),runtimeCPUSeconds()),-1,-1
}

func applyCatalogCPUQuota(int)bool{return false}
