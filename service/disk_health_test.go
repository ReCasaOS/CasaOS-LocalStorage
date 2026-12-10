package service

import (
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/patrickmn/go-cache"
)

// A fresh read replaces the dashboard's day-long read only when it tells the disk's health: a disk
// asleep, or one that did not answer, keeps what the dashboard last knew of it.
func TestAFreshReadReplacesTheDashboardsOnlyWhenItTellsTheHealth(t *testing.T) {
	savedCache, savedRun := Cache, smartctlRun
	t.Cleanup(func() { Cache, smartctlRun = savedCache, savedRun })
	Cache = cache.New(time.Hour, time.Hour)
	var answer string
	smartctlRun = func(string) []byte {
		if answer == "" {
			return nil
		}
		return []byte(answer)
	}
	d := &diskService{}
	good := `{"smartctl":{"argv":["smartctl"],"exit_status":0},"smart_status":{"passed":true},"temperature":{"current":38}}`

	answer = good
	if m := d.SmartCTL("/dev/sdb"); m.Temperature.Current != 38 {
		t.Fatalf("first read: %+v", m)
	}
	for _, other := range []string{
		`{"smartctl":{"argv":["smartctl"],"exit_status":2,"messages":[{"string":"Device is in STANDBY mode, exit(2)"}]}}`,
		"", // no output: a stuck bridge, smartctl killed after 6 s
	} {
		answer = other
		if state := d.SmartFresh("/dev/sdb").HealthState(); state == model.HealthOK {
			t.Fatalf("fresh read of %q = ok", other)
		}
		if m := d.SmartCTL("/dev/sdb"); m.Temperature.Current != 38 || m.SmartHealth() != model.SmartHealthPassed {
			t.Fatalf("the dashboard lost its read after %q: %+v", other, m)
		}
	}
	answer = `{"smartctl":{"argv":["smartctl"],"exit_status":0},"smart_status":{"passed":true},"temperature":{"current":44}}`
	d.SmartFresh("/dev/sdb")
	answer = ""
	if m := d.SmartCTL("/dev/sdb"); m.Temperature.Current != 44 {
		t.Fatalf("a good fresh read is not the dashboard's: %+v", m)
	}
}
