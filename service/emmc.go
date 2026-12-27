package service

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
)

// EMMCHealth is the wear an eMMC reports (name as lsblk gives it, mmcblk0), from the kernel's sysfs:
// smartctl has no eMMC support. Nil for another disk, an SD card, the boot areas of an eMMC
// (mmcblk0boot0) and one that does not tell its state (before eMMC 5.0). The kernel reads the
// registers when it sets the card up, so the values may be as old as the last boot.
func EMMCHealth(name string) *model.EMMCHealth {
	device := filepath.Join(diskSys, "block", name, "device")
	if readSys(device, "type") != "MMC" { // an SD card says SD
		return nil
	}
	preEOL := emmcRegister(readSys(device, "pre_eol_info"), model.EMMCPreEOLUrgent)
	if preEOL == 0 {
		return nil // not told: no word on the health either way
	}
	health := &model.EMMCHealth{PreEOL: preEOL}
	// two estimates, one for each type of memory in the chip: "0x02 0x01"
	for _, estimate := range strings.Fields(readSys(device, "life_time")) {
		health.LifeTime = max(health.LifeTime, emmcRegister(estimate, model.EMMCLifeTimeExceeded))
	}
	return health
}

// emmcRegister is a register as sysfs writes it (0x02), 0 (not defined) for one that is missing or
// over last, the highest value the eMMC standard gives a meaning.
func emmcRegister(text string, last int64) int64 {
	value, err := strconv.ParseInt(text, 0, 64)
	if err != nil || value < 0 || value > last {
		return 0
	}
	return value
}
