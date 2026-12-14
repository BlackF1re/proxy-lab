package check

import "testing"

func TestCatalogCPUAdmission(t *testing.T){
 a:=catalogAdmission{probe:16,quality:2}
 a=nextCatalogAdmission(a,16,2,.50,.6,.5,.35)
 if a.probe!=8||a.quality!=0||!a.pressured{t.Fatal(a)}
 for i:=0;i<5;i++{a=nextCatalogAdmission(a,16,2,.50,.6,.5,.35)}
 if a.probe!=0{t.Fatal("minimum concurrency can exceed the budget",a)}
 a=nextCatalogAdmission(a,16,2,.1,.3,.5,.35)
 if a.probe!=1||a.quality!=1||a.pressured{t.Fatal(a)}
 a=nextCatalogAdmission(a,16,2,.1,.3,.96,.35)
 if a.probe!=0||a.quality!=0{t.Fatal("critical memory",a)}
 for i:=0;i<50;i++{a=nextCatalogAdmission(a,16,2,.1,.3,.5,.35)}
 if a.probe!=16||a.quality!=2{t.Fatal("did not recover",a)}
}

func TestCatalogCPUSettings(t *testing.T){
 t.Setenv("PROXY_LAB_ENGINE","catalog")
 t.Setenv("PROXY_LAB_CPU_CEILING","60")
 t.Setenv("PROXY_LAB_LOW_MEMORY","1")
 c:=&LabControl{CPUPercent:25,AliveWorkers:1000}
 if err:=ValidateLabControl(c);err!=nil{t.Fatal(err)}
 if c.AliveWorkers!=16||c.FetchWorkers!=1||c.ContentWorkers!=2||c.SpeedWorkers!=1{t.Fatal(c)}
 c.CPUPercent=61
 if err:=ValidateLabControl(c);err!=nil||catalogCPUUpperBound(c)!=60{t.Fatal("manual cap must be clamped",err)}
 c.CPUPercent=0
 if err:=ValidateLabControl(c);err!=nil||c.CPUPercent!=0||catalogCPUUpperBound(c)!=60{t.Fatal("auto cap",err)}
}
