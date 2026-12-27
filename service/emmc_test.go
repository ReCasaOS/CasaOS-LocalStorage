package service

import (
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/patrickmn/go-cache"
)

// fakeCard puts a card in a fake /sys, laid out as the kernel does, boot area included.
func fakeCard(t *testing.T, registers map[string]string) {
	t.Helper()
	card := "devices/pci0000:00/mmc_host/mmc0/mmc0:0001"
	files := map[string]string{card + "/block/mmcblk0/mmcblk0boot0/size": "1"}
	for name, value := range registers {
		files[card+"/"+name] = value + "\n"
	}
	fakeSys(t, files, map[string]string{
		"block/mmcblk0":                             "../" + card + "/block/mmcblk0",
		card + "/block/mmcblk0/device":              "../../../mmc0:0001",
		"block/mmcblk0boot0":                        "../" + card + "/block/mmcblk0/mmcblk0boot0",
		card + "/block/mmcblk0/mmcblk0boot0/device": "../../mmcblk0",
	})
}

func TestAnEMMCsWearIsReadFromTheKernel(t *testing.T) {
	for name, c := range map[string]struct {
		registers     map[string]string
		preEOL, life  int64
		health, state string
	}{
		"healthy": {map[string]string{"type": "MMC", "pre_eol_info": "0x01", "life_time": "0x02 0x02"},
			1, 2, model.SmartHealthPassed, model.HealthOK},
		"the worse estimate counts": {map[string]string{"type": "MMC", "pre_eol_info": "0x01", "life_time": "0x01 0x09"},
			1, 9, model.SmartHealthPassed, model.HealthOK},
		"reserved blocks at the warning step": {map[string]string{"type": "MMC", "pre_eol_info": "0x02", "life_time": "0x0a 0x03"},
			2, 10, model.SmartHealthPassed, model.HealthOK},
		"reserved blocks at the urgent step": {map[string]string{"type": "MMC", "pre_eol_info": "0x03", "life_time": "0x05 0x05"},
			3, 5, model.SmartHealthFailed, model.HealthFailed},
		"past its life time, blocks to spare": {map[string]string{"type": "MMC", "pre_eol_info": "0x01", "life_time": "0x0b 0x01"},
			1, 11, model.SmartHealthPassed, model.HealthOK},
		"no life time told": {map[string]string{"type": "MMC", "pre_eol_info": "0x01", "life_time": "0x00 0x00"},
			1, 0, model.SmartHealthPassed, model.HealthOK},
		"a life time with no meaning": {map[string]string{"type": "MMC", "pre_eol_info": "0x01", "life_time": "0xff 0x03"},
			1, 3, model.SmartHealthPassed, model.HealthOK},
	} {
		t.Run(name, func(t *testing.T) {
			fakeCard(t, c.registers)
			got := EMMCHealth("mmcblk0")
			if got == nil || got.PreEOL != c.preEOL || got.LifeTime != c.life {
				t.Fatalf("read %+v, want pre-EOL %d and life time %d", got, c.preEOL, c.life)
			}
			m := model.SmartctlA{EMMC: got}
			if m.SmartHealth() != c.health || m.HealthState() != c.state {
				t.Errorf("health %s, state %s, want %s, %s", m.SmartHealth(), m.HealthState(), c.health, c.state)
			}
			if EMMCHealth("mmcblk0boot0") != nil {
				t.Error("a boot area has a health of its own")
			}
		})
	}
}

// What does not tell its state is left to smartctl, not called healthy.
func TestACardThatDoesNotTellItsWearHasNone(t *testing.T) {
	for name, registers := range map[string]map[string]string{
		"an SD card":               {"type": "SD"},
		"an eMMC before 5.0":       {"type": "MMC", "pre_eol_info": "0x00", "life_time": "0x00 0x00"},
		"a kernel without it":      {"type": "MMC"},
		"a state with no meaning":  {"type": "MMC", "pre_eol_info": "0x07", "life_time": "0x01 0x01"},
		"a file that is no number": {"type": "MMC", "pre_eol_info": "?", "life_time": "0x01 0x01"},
	} {
		t.Run(name, func(t *testing.T) {
			fakeCard(t, registers)
			if got := EMMCHealth("mmcblk0"); got != nil {
				t.Errorf("read %+v", got)
			}
		})
	}
}

func TestTheDashboardAndTheAlertsReadAnEMMCWithoutSmartctl(t *testing.T) {
	savedCache, savedRun := Cache, smartctlRun
	t.Cleanup(func() { Cache, smartctlRun = savedCache, savedRun })
	Cache = cache.New(time.Hour, time.Hour)
	var asked []string
	smartctlRun = func(path string) []byte { asked = append(asked, path); return nil }
	fakeCard(t, map[string]string{"type": "MMC", "pre_eol_info": "0x01", "life_time": "0x02 0x02"})

	d := &diskService{}
	if m := d.SmartCTL("/dev/mmcblk0"); m.SmartHealth() != model.SmartHealthPassed {
		t.Errorf("the dashboard's read = %+v", m)
	}
	if m := d.SmartFresh("/dev/mmcblk0"); m.HealthState() != model.HealthOK {
		t.Errorf("the alerts' read = %+v", m)
	}
	if asked != nil {
		t.Errorf("smartctl was run on %v", asked)
	}
	d.SmartFresh("/dev/sda")
	if len(asked) != 1 || asked[0] != "/dev/sda" {
		t.Errorf("smartctl was run on %v, want /dev/sda", asked)
	}
}
