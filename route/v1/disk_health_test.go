package v1

import (
	"encoding/json"
	"testing"

	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
)

func TestTheHealthOfEachDiskIsReadAfresh(t *testing.T) {
	reports := map[string]string{
		"/dev/sda":     `{"smartctl":{"argv":["smartctl"],"exit_status":0},"serial_number":"S1","rotation_rate":0,"smart_status":{"passed":true},"temperature":{"current":41},"ata_smart_attributes":{"table":[{"id":5,"raw":{"value":8}},{"id":197,"raw":{"value":2}}]}}`,
		"/dev/sdb":     `{"smartctl":{"argv":["smartctl"],"exit_status":2,"messages":[{"string":"Device is in STANDBY mode, exit(2)"}]}}`,
		"/dev/nvme0n1": `{"smartctl":{"argv":["smartctl"],"exit_status":0},"smart_status":{"passed":true},"temperature":{"current":55},"nvme_smart_health_information_log":{"critical_warning":0,"available_spare":99,"available_spare_threshold":10,"percentage_used":3,"media_errors":1}}`,
	}
	saved, savedVirtual := smartFresh, virtualDisk
	t.Cleanup(func() { smartFresh, virtualDisk = saved, savedVirtual })
	virtualDisk = func(path string) bool { return path == "/dev/zram0" }
	var read []string
	smartFresh = func(path string) model1.SmartctlA {
		read = append(read, path)
		var m model1.SmartctlA
		_ = json.Unmarshal([]byte(reports[path]), &m)
		return m
	}

	got := disksHealth([]model1.LSBLKModel{
		{Name: "sda", Path: "/dev/sda", Type: "disk", Model: "USB SSD", Rota: true}, // a bridge that says it rotates
		{Name: "sdb", Path: "/dev/sdb", Type: "disk", Serial: "WD-1", Rota: true},
		{Name: "nvme0n1", Path: "/dev/nvme0n1", Type: "disk", Serial: "N1"},
		{Name: "md0", Path: "/dev/md0", Type: "raid1"},
		{Name: "zram0", Path: "/dev/zram0", Type: "disk"},
	})

	if len(read) != 3 || len(got) != 3 {
		t.Fatalf("read %v, answered %+v", read, got)
	}
	sda, sdb, nvme := got[0], got[1], got[2]
	if sda.Serial != "S1" || sda.Rotational || sda.Temperature != 41 || sda.State != model1.HealthOK || *sda.Reallocated != 8 || *sda.Pending != 2 || sda.Uncorrectable != nil || sda.MediaErrors != nil {
		t.Errorf("sda = %+v", sda)
	}
	if sdb.Serial != "WD-1" || !sdb.Rotational || sdb.State != model1.HealthAsleep || sdb.Temperature != 0 {
		t.Errorf("sdb = %+v", sdb)
	}
	if nvme.Rotational || nvme.State != model1.HealthOK || *nvme.MediaErrors != 1 || nvme.Reallocated != nil {
		t.Errorf("nvme = %+v", nvme)
	}
	if *nvme.CriticalWarning != 0 || *nvme.AvailableSpare != 99 || *nvme.AvailableSpareThreshold != 10 || *nvme.PercentageUsed != 3 {
		t.Errorf("nvme's health log = %+v", nvme)
	}
	if sda.CriticalWarning != nil || sda.AvailableSpare != nil || sda.AvailableSpareThreshold != nil || sda.PercentageUsed != nil {
		t.Errorf("an ATA disk has no NVMe log: %+v", sda)
	}
}

func TestAnEMMCsWearIsInItsOwnFields(t *testing.T) {
	saved, savedVirtual := smartFresh, virtualDisk
	t.Cleanup(func() { smartFresh, virtualDisk = saved, savedVirtual })
	virtualDisk = func(string) bool { return false }
	wear := map[string]*model1.EMMCHealth{
		"/dev/mmcblk0": {PreEOL: 1, LifeTime: 2},
		"/dev/mmcblk1": {PreEOL: 3}, // life time not told
	}
	smartFresh = func(path string) model1.SmartctlA { return model1.SmartctlA{EMMC: wear[path]} }

	got := disksHealth([]model1.LSBLKModel{
		{Name: "mmcblk0", Path: "/dev/mmcblk0", Type: "disk"},
		{Name: "mmcblk1", Path: "/dev/mmcblk1", Type: "disk"},
		{Name: "sda", Path: "/dev/sda", Type: "disk"},
	})
	if len(got) != 3 {
		t.Fatalf("answered %+v", got)
	}
	if e := got[0]; e.State != model1.HealthOK || e.EMMCPreEOL == nil || *e.EMMCPreEOL != 1 || e.EMMCLifeTime == nil || *e.EMMCLifeTime != 2 || e.PercentageUsed != nil || e.AvailableSpare != nil {
		t.Errorf("mmcblk0 = %+v", e)
	}
	if e := got[1]; e.State != model1.HealthFailed || e.EMMCPreEOL == nil || *e.EMMCPreEOL != 3 || e.EMMCLifeTime != nil {
		t.Errorf("mmcblk1 = %+v", e)
	}
	if e := got[2]; e.EMMCPreEOL != nil || e.EMMCLifeTime != nil {
		t.Errorf("sda = %+v", e)
	}
}
