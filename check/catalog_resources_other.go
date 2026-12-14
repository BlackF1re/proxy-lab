//go:build !linux

package check

import "time"

func(r *catalogResource)sample()(float64,float64,float64){
 r.signals=routerSignals{available:-1,total:-1,cpuPSI:-1,memoryPSI:-1,ioPSI:-1,softIRQ:-1,forwardPPS:-1}
 return r.processCPU(time.Now(),runtimeCPUSeconds()),-1,-1
}

func applyCatalogCPUQuota(int)bool{return false}

func platformCatalogMemoryEnvelope()int64{return -1}

func platformCatalogAvailableMemory()(int64,int64){return -1,-1}
