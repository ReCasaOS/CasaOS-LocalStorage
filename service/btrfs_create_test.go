package service

import (
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

var (
	mirrorDiskB = model.LSBLKModel{Name: "sdb", Path: "/dev/sdb", Type: "disk", Tran: "sata", Size: 4000, Model: "WDC WD40EFRX", Serial: "WD-1"}
	mirrorDiskC = model.LSBLKModel{Name: "sdc", Path: "/dev/sdc", Type: "disk", Tran: "sata", Size: 4000, Model: "ST4000VN008", Serial: "ZDH2",
		Children: []model.LSBLKModel{{Name: "sdc1", Path: "/dev/sdc1", Type: "part"}}}
	mirrorNVMe = model.LSBLKModel{Name: "nvme0n1", Path: "/dev/nvme0n1", Type: "disk", Tran: "nvme", Size: 4000}
)

// recordBtrfs records the commands of a creation: raidRun for what changes the disks, btrfsOutput for what is read back.
func recordBtrfs(t *testing.T, progs bool, fail string) *[]string {
	t.Helper()
	ran := recordRuns(t, false, fail)
	savedHas, savedOut, savedKernel := hasBtrfs, btrfsOutput, hasBtrfsKernel
	hasBtrfs = func() bool { return progs }
	hasBtrfsKernel = func() bool { return true }
	btrfsOutput = func(name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		*ran = append(*ran, line)
		if strings.HasPrefix(line, "btrfs filesystem show") {
			return btrfsOut(t, "6.14", "show-healthy.txt"), nil
		}
		return "", nil
	}
	t.Cleanup(func() { hasBtrfs, btrfsOutput, hasBtrfsKernel = savedHas, savedOut, savedKernel })
	btrfsStateIn(t)
	return ran
}

func TestAMirrorIsMadeOfOnePartitionPerDisk(t *testing.T) {
	ran := recordBtrfs(t, true, "")
	member, err := CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB, mirrorDiskC}, "Data")
	assert.NilError(t, err)
	assert.Equal(t, "/dev/sdb1", member)
	assert.DeepEqual(t, []string{
		"wipefs --all /dev/sdb",
		"wipefs --all /dev/sdc1", "wipefs --all /dev/sdc",
		"parted -s /dev/sdb mklabel gpt", "parted -s -a optimal /dev/sdb mkpart primary 1MiB 100%", "partprobe -s /dev/sdb",
		"parted -s /dev/sdc mklabel gpt", "parted -s -a optimal /dev/sdc mkpart primary 1MiB 100%", "partprobe -s /dev/sdc",
		"udevadm settle",
		"mkfs.btrfs -f -L Data -d raid1 -m raid1 /dev/sdb1 /dev/sdc1",
		"udevadm settle",
		"btrfs filesystem show --raw /dev/sdb1",
	}, *ran)
}

func TestANVMeDiskHasItsPartitionAfterAP(t *testing.T) {
	assert.Equal(t, "/dev/nvme0n1p1", btrfsPartitionOf(mirrorNVMe.Path))
	assert.Equal(t, "/dev/sdb1", btrfsPartitionOf(mirrorDiskB.Path))
}

func TestOneDiskIsNotAMirror(t *testing.T) {
	ran := recordBtrfs(t, true, "")
	_, err := CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB}, "Data")
	assert.ErrorIs(t, err, ErrRAIDTooFewDisks)
	_, err = CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB, mirrorDiskB}, "Data")
	assert.ErrorIs(t, err, ErrRAIDSameDisk)
	assert.Assert(t, is.Len(*ran, 0))
}

func TestNoDiskIsWipedWithoutBtrfsProgs(t *testing.T) {
	ran := recordBtrfs(t, false, "apt-get")
	_, err := CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB, mirrorDiskC}, "Data")
	assert.ErrorIs(t, err, ErrNoBtrfsProgs)
	assert.DeepEqual(t, []string{"apt-get install btrfs-progs"}, *ran)
}

func TestABtrfsMirrorIsRefusedWithoutTheKernelModule(t *testing.T) {
	ran := recordBtrfs(t, false, "")
	hasBtrfsKernel = func() bool { return false }
	_, err := CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB, mirrorDiskC}, "Data")
	assert.ErrorIs(t, err, ErrNoBtrfsKernel)
	assert.Equal(t, 0, len(*ran)) // nothing installed, nothing wiped
}

func TestBtrfsProgsIsInstalledWhenTheBoxLacksIt(t *testing.T) {
	ran := recordBtrfs(t, false, "")
	installed := false
	raidInstall = func(pkg string) error {
		*ran = append(*ran, "apt-get install "+pkg)
		installed = true
		hasBtrfs = func() bool { return installed }
		return nil
	}
	_, err := CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB, mirrorDiskC}, "Data")
	assert.NilError(t, err)
	assert.Equal(t, "apt-get install btrfs-progs", (*ran)[0])
}

func TestARefusedMkfsLeavesNoStateEntry(t *testing.T) {
	recordBtrfs(t, true, "mkfs.btrfs")
	_, err := CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB, mirrorDiskC}, "Data")
	assert.ErrorContains(t, err, "mkfs.btrfs")
	state, err := loadBtrfsState()
	assert.NilError(t, err)
	assert.Assert(t, is.Len(state, 0))
}

func TestTheMirrorIsRemembered(t *testing.T) {
	recordBtrfs(t, true, "")
	saved := btrfsScrubHourDefault
	btrfsScrubHourDefault = func() int { return 4 }
	t.Cleanup(func() { btrfsScrubHourDefault = saved })
	_, err := CreateBtrfsMirror([]model.LSBLKModel{mirrorDiskB, mirrorDiskC}, "Data")
	assert.NilError(t, err)
	state, err := loadBtrfsState()
	assert.NilError(t, err)
	m, ok := state[testUUID]
	assert.Assert(t, ok)
	assert.Equal(t, "raid1", m.Profile)
	assert.Equal(t, 4, m.ScrubHour)
	assert.DeepEqual(t, map[int]btrfsDeviceInfo{
		1: {Disk: "sdb", Model: "WDC WD40EFRX", Serial: "WD-1", Size: 4000},
		2: {Disk: "sdc", Model: "ST4000VN008", Serial: "ZDH2", Size: 4000},
	}, m.Devices)
	assert.DeepEqual(t, map[int]int64{1: 0, 2: 0}, m.Baseline)
}

func TestTheKernelIsSaidToLackBtrfsOnlyOnEvidence(t *testing.T) {
	saved := btrfsKernelFacts
	t.Cleanup(func() { btrfsKernelFacts = saved })
	for name, c := range map[string]struct {
		sysfs    bool
		modprobe string
		dryRun   bool
		want     bool
	}{
		"sysfs present":                     {true, "", false, true},
		"no sysfs, no modprobe anywhere":    {false, "", false, true},
		"no sysfs, modprobe, dry run fails": {false, "/sbin/modprobe", false, false},
		"no sysfs, modprobe, dry run works": {false, "/sbin/modprobe", true, true},
	} {
		btrfsKernelFacts.sysfs = func() bool { return c.sysfs }
		btrfsKernelFacts.modprobe = func() string { return c.modprobe }
		btrfsKernelFacts.dryRun = func(string) bool { return c.dryRun }
		if got := kernelHasBtrfs(); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
