package check

import (
	"testing"
	"time"
)

func TestCatalogCPUAdmission(t *testing.T) {
	if a := nextCatalogAdmission(catalogAdmission{pressured: true}, 32, 2, .34, .85, .76, .35); a.probe != 1 || a.quality != 0 {
		t.Fatal("stalled recovery", a)
	}
	a := catalogAdmission{probe: 16, quality: 2}
	a = nextCatalogAdmission(a, 16, 2, .50, .6, .5, .35)
	if a.probe != 11 || a.quality != 0 || !a.pressured {
		t.Fatal(a)
	}
	for i := 0; i < 5; i++ {
		a = nextCatalogAdmission(a, 16, 2, .50, .6, .5, .35)
	}
	if a.probe != 1 || a.quality != 0 {
		t.Fatal("checker CPU pressure stopped primary work", a)
	}
	a = nextCatalogAdmission(a, 16, 2, .50, .96, .5, .35)
	if a.probe != 0 {
		t.Fatal("must yield to router CPU pressure", a)
	}
	a = nextCatalogAdmission(a, 16, 2, .1, .3, .5, .35)
	if a.probe != 1 || a.quality != 1 || a.pressured {
		t.Fatal(a)
	}
	a = nextCatalogAdmission(a, 16, 2, .1, .3, .96, .35)
	if a.probe != 0 || a.quality != 0 {
		t.Fatal("critical memory", a)
	}
	for i := 0; i < 50; i++ {
		a = nextCatalogAdmission(a, 16, 2, .1, .3, .5, .35)
	}
	if a.probe != 16 || a.quality != 2 {
		t.Fatal("did not recover", a)
	}
}

func TestCatalogNearQuotaRecovery(t *testing.T) {
	a := catalogAdmission{probe: 1, pressured: true}
	for i := 0; i < 20; i++ {
		a = nextCatalogAdmission(a, 128, 2, .49, .59, .56, .50)
	}
	if a.probe != 8 {
		t.Fatal(a)
	}
	a = nextCatalogAdmission(catalogAdmission{probe: 64}, 128, 2, .53, .60, .56, .50)
	if a.probe != 60 {
		t.Fatal(a)
	}
}

func TestCatalogProbeCooldown(t *testing.T) {
	if got := catalogProbeCooldown(8*time.Second, .30, .15); got != 8*time.Second {
		t.Fatal(got)
	}
	if got := catalogProbeCooldown(8*time.Second, .15, .15); got != 0 {
		t.Fatal(got)
	}
	if got := catalogProbeCooldown(time.Minute, .30, .05); got != 30*time.Second {
		t.Fatal(got)
	}
}

func TestCatalogCPUSettings(t *testing.T) {
	t.Setenv("PROXY_LAB_ENGINE", "catalog")
	t.Setenv("PROXY_LAB_CPU_CEILING", "60")
	t.Setenv("PROXY_LAB_LOW_MEMORY", "1")
	t.Setenv("PROXY_LAB_MEMORY_CAP_MIB", "72")
	c := &LabControl{CPUPercent: 25, AliveWorkers: 1000}
	if err := ValidateLabControl(c); err != nil {
		t.Fatal(err)
	}
	if c.AliveWorkers != 128 || c.FetchWorkers != 1 || c.ContentWorkers != 2 || c.SpeedWorkers != 1 {
		t.Fatal(c)
	}
	c.CPUPercent = 61
	if err := ValidateLabControl(c); err != nil || catalogCPUUpperBound(c) != 60 {
		t.Fatal("manual cap must be clamped", err)
	}
	c.CPUPercent = 0
	if err := ValidateLabControl(c); err != nil || c.CPUPercent != 0 || catalogCPUUpperBound(c) != 60 {
		t.Fatal("auto cap", err)
	}
}
