package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/patrickmn/go-cache"
)

// fakeSys is a /sys of the test's own: files by their path under it, links as the kernel makes them.
func fakeSys(t *testing.T, files, links map[string]string) {
	t.Helper()
	saved := diskSys
	t.Cleanup(func() { diskSys = saved })
	diskSys = t.TempDir()
	for name, value := range files {
		write(t, filepath.Join(diskSys, name), value)
	}
	for name, target := range links {
		path := filepath.Join(diskSys, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnNVMeTemperatureIsReadFromTheKernel(t *testing.T) {
	pci := "devices/pci0000:00/0000:00:01.0"
	fakeSys(t, map[string]string{
		// Linux 5.10.152 on: the sensor is under the controller
		pci + "/nvme/nvme0/nvme0n1/size":       "1",
		pci + "/nvme/nvme0/hwmon2/name":        "nvme",
		pci + "/nvme/nvme0/hwmon2/temp1_input": "38850", // 312 K, smartctl says 39
		// before: under the PCI device
		"devices/b/nvme/nvme1/nvme1n1/size":  "1",
		"devices/b/hwmon/hwmon1/name":        "other", // a sensor that is not the disk's
		"devices/b/hwmon/hwmon1/temp1_input": "99000",
		"devices/b/hwmon/hwmon3/name":        "nvme",
		"devices/b/hwmon/hwmon3/temp1_input": "41850",
		// native multipath: the disk hangs off the subsystem, which links its controllers
		"devices/virtual/nvme-subsystem/nvme-subsys2/nvme2n1/size": "1",
		"devices/c/nvme/nvme5/hwmon4/name":                         "nvme",
		"devices/c/nvme/nvme5/hwmon4/temp1_input":                  "30850",
		// the same disk on a kernel before 5.10.152
		"devices/virtual/nvme-subsystem/nvme-subsys3/nvme3n1/size": "1",
		"devices/f/nvme/nvme7/model":                               "m",
		"devices/f/hwmon/hwmon6/name":                              "nvme",
		"devices/f/hwmon/hwmon6/temp1_input":                       "35850",
		// not an NVMe sensor: drivetemp asks the disk with ATA commands
		"devices/d/host0/0:0:0:0/block/sda/size":           "1",
		"devices/d/host0/0:0:0:0/hwmon/hwmon5/name":        "drivetemp",
		"devices/d/host0/0:0:0:0/hwmon/hwmon5/temp1_input": "33000",
		// a kernel without CONFIG_NVME_HWMON
		"devices/e/nvme/nvme6/nvme6n1/size": "1",
	}, map[string]string{
		"block/nvme0n1":                       "../" + pci + "/nvme/nvme0/nvme0n1",
		pci + "/nvme/nvme0/nvme0n1/device":    "..",
		"block/nvme1n1":                       "../devices/b/nvme/nvme1/nvme1n1",
		"devices/b/nvme/nvme1/nvme1n1/device": "..",
		"devices/b/nvme/nvme1/device":         "../..",
		"block/nvme2n1":                       "../devices/virtual/nvme-subsystem/nvme-subsys2/nvme2n1",
		"devices/virtual/nvme-subsystem/nvme-subsys2/nvme2n1/device": "..",
		"devices/virtual/nvme-subsystem/nvme-subsys2/nvme5":          "../../../c/nvme/nvme5",
		"block/nvme3n1": "../devices/virtual/nvme-subsystem/nvme-subsys3/nvme3n1",
		"devices/virtual/nvme-subsystem/nvme-subsys3/nvme3n1/device": "..",
		"devices/virtual/nvme-subsystem/nvme-subsys3/nvme7":          "../../../f/nvme/nvme7",
		"devices/f/nvme/nvme7/device":                                "../..",
		"block/sda":                                                  "../devices/d/host0/0:0:0:0/block/sda",
		"devices/d/host0/0:0:0:0/block/sda/device":                   "../..",
		"block/nvme6n1":                                              "../devices/e/nvme/nvme6/nvme6n1",
		"devices/e/nvme/nvme6/nvme6n1/device":                        "..",
	})

	for name, want := range map[string]int{"nvme0n1": 39, "nvme1n1": 42, "nvme2n1": 31, "nvme3n1": 36, "sda": 0, "nvme6n1": 0, "nvme9n1": 0} {
		if got, ok := NVMeTemperature(name); got != want || ok != (want != 0) {
			t.Errorf("%s = %d, %v, want %d", name, got, ok, want)
		}
	}
}

func TestAVirtualDiskIsNotAskedItsSMART(t *testing.T) {
	savedCache, savedRun := Cache, smartctlRun
	t.Cleanup(func() { Cache, smartctlRun = savedCache, savedRun })
	Cache = cache.New(time.Hour, time.Hour)
	var asked []string
	smartctlRun = func(path string) []byte { asked = append(asked, path); return nil }
	fakeSys(t, map[string]string{
		"devices/virtual/block/zram0/size":                         "1",
		"devices/virtual/nvme-subsystem/nvme-subsys0/nvme0n1/size": "1",
		"devices/pci0000:00/virtio1/block/vda/size":                "1",
	}, map[string]string{
		"class/block/zram0":   "../../devices/virtual/block/zram0",
		"class/block/nvme0n1": "../../devices/virtual/nvme-subsystem/nvme-subsys0/nvme0n1",
		"class/block/vda":     "../../devices/pci0000:00/virtio1/block/vda",
	})
	d := &diskService{}
	for _, path := range []string{"/dev/zram0", "/dev/nvme0n1", "/dev/vda", "/dev/nowhere"} {
		d.SmartCTL(path)
		d.SmartFresh(path)
	}
	if len(asked) != 6 {
		t.Fatalf("asked %v, want all but zram0, twice each", asked)
	}
	for _, path := range asked {
		if path == "/dev/zram0" {
			t.Fatalf("asked %v", asked)
		}
	}
}

// An NVMe disk has no spindown to disturb: its read is not kept a day, as the one of a disk that spins is.
func TestAnNVMeReportIsKeptTenMinutes(t *testing.T) {
	savedCache, savedRun := Cache, smartctlRun
	t.Cleanup(func() { Cache, smartctlRun = savedCache, savedRun })
	Cache = cache.New(time.Hour, time.Hour)
	reports := map[string]string{
		"/dev/sdb":     `{"smartctl":{"argv":["smartctl"],"exit_status":0},"smart_status":{"passed":true}}`,
		"/dev/nvme0n1": `{"smartctl":{"argv":["smartctl"],"exit_status":4},"smart_status":{"passed":true},"nvme_smart_health_information_log":{"critical_warning":0}}`,
	}
	smartctlRun = func(path string) []byte { return []byte(reports[path]) }
	d := &diskService{}
	for _, read := range []func(string) model.SmartctlA{d.SmartCTL, d.SmartFresh} {
		for path, want := range map[string]time.Duration{"/dev/sdb": 24 * time.Hour, "/dev/nvme0n1": 10 * time.Minute} {
			Cache.Flush()
			read(path)
			_, until, found := Cache.GetWithExpiration("system_smart_" + path)
			if left := time.Until(until); !found || left > want || left < want-time.Minute {
				t.Errorf("%s kept %v (found %v), want %v", path, left, found, want)
			}
		}
	}
}
