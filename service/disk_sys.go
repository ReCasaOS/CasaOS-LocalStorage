package service

import (
	"path/filepath"
	"strconv"
	"strings"
)

// diskSys is where the kernel's block devices are read, a var for the tests.
var diskSys = "/sys"

// NVMeTemperature is an NVMe disk's temperature in °C (name as lsblk gives it, nvme0n1), from the
// kernel's hwmon: no smartctl to run, the kernel reads the controller's SMART log each time it is
// asked. False for another disk, or a kernel without CONFIG_NVME_HWMON.
func NVMeTemperature(name string) (int, bool) {
	device := filepath.Join(diskSys, "block", name, "device")
	for _, sensors := range []string{
		"hwmon*",              // under the controller, as Linux 6.1 does
		"device/hwmon/hwmon*", // under its PCI device, as Linux 5.10 does
		"nvme*/hwmon*",        // native multipath: device is the subsystem, which links its controllers
	} {
		found, _ := filepath.Glob(filepath.Join(device, sensors))
		for _, sensor := range found {
			if readSys(sensor, "name") != "nvme" {
				continue
			}
			// millidegrees, from Kelvin - 273.15: rounded, it is smartctl's Kelvin - 273
			if milli, err := strconv.Atoi(readSys(sensor, "temp1_input")); err == nil {
				return (milli + 500) / 1000, true
			}
		}
	}
	return 0, false
}

// VirtualDisk tells a block device no hardware is behind (zram, loop, ram, md, dm): it has no SMART
// to ask. A multipath NVMe disk is under /sys/devices/virtual too, but not under block.
func VirtualDisk(path string) bool {
	real, err := filepath.EvalSymlinks(filepath.Join(diskSys, "class", "block", filepath.Base(path)))
	return err == nil && strings.Contains(filepath.ToSlash(real), "/devices/virtual/block/")
}
