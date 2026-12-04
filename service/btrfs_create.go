package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
)

// Making a Btrfs mirror (RAID1: two copies of every block, data and metadata) out of blank disks. Each disk gets one partition, as a storage of one disk does,
// so that the start of the box finds the mirror among the partitions it mounts again.

var (
	ErrNoBtrfsProgs  = errors.New("btrfs-progs is not installed and could not be installed")
	ErrNoBtrfsKernel = errors.New("the kernel of this system has no Btrfs")
	ErrRAIDEngine    = errors.New("the engine of an array is md or btrfs")
)

// btrfsScrubHourDefault is the hour of a new mirror's monthly scrub: the hour of the SnapRAID sync when the box has one, else 3 in the night.
var btrfsScrubHourDefault = func() int {
	if f, ok := loadSnapRAID(); ok && f.Config.Hour >= 0 && f.Config.Hour <= 23 {
		return f.Config.Hour
	}
	return snapraidDefaultHour
}

// btrfsKernelFacts are what the kernel check looks at, replaced in the tests: whether /sys/fs/btrfs exists, where modprobe is ("" when nowhere), and whether
// `modprobe -n btrfs` succeeds.
var btrfsKernelFacts = struct {
	sysfs    func() bool
	modprobe func() string
	dryRun   func(modprobe string) bool
}{
	sysfs: func() bool { _, err := os.Stat("/sys/fs/btrfs"); return err == nil },
	modprobe: func() string {
		if p, err := lookPath("modprobe"); err == nil {
			return p
		}
		for _, p := range []string{"/usr/sbin/modprobe", "/sbin/modprobe"} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		return ""
	},
	dryRun: func(modprobe string) bool { return exec.Command(modprobe, "-n", "btrfs").Run() == nil },
}

// kernelHasBtrfs refuses only on evidence that the kernel lacks Btrfs: /sys/fs/btrfs means yes; without it, a modprobe that cannot even pretend to load the
// module means no; no modprobe to ask means yes (unknown is not absence). It does not need root: modprobe -n only pretends to load the module.
func kernelHasBtrfs() bool {
	f := btrfsKernelFacts
	if f.sysfs() {
		return true
	}
	modprobe := f.modprobe()
	return modprobe == "" || f.dryRun(modprobe)
}

// hasBtrfsKernel says whether the kernel can do Btrfs (AlmaLinux 9's cannot), a var for the tests.
var hasBtrfsKernel = kernelHasBtrfs

// ensureBtrfsProgs installs btrfs-progs with the package manager of the box when it lacks it, as ensureMDADM does for mdadm.
func ensureBtrfsProgs() error {
	if hasBtrfs() {
		return nil
	}
	if err := raidInstall("btrfs-progs"); err != nil {
		return fmt.Errorf("%w: %v", ErrNoBtrfsProgs, err)
	}
	if !hasBtrfs() {
		return ErrNoBtrfsProgs
	}
	return nil
}

var endsWithDigit = regexp.MustCompile(`\d$`)

// btrfsPartitionOf is the first partition of a disk: sdb1, but nvme0n1p1 and mmcblk0p1 for a disk whose name ends with a digit.
func btrfsPartitionOf(diskPath string) string {
	if endsWithDigit.MatchString(diskPath) {
		return diskPath + "p1"
	}
	return diskPath + "1"
}

// partitionForBtrfs gives a wiped disk a GPT table and one partition over all of it, aligned.
func partitionForBtrfs(diskPath string) error {
	for _, args := range [][]string{
		{"parted", "-s", diskPath, "mklabel", "gpt"},
		{"parted", "-s", "-a", "optimal", diskPath, "mkpart", "primary", "1MiB", "100%"},
		{"partprobe", "-s", diskPath},
	} {
		if err := raidRun(args[0], args[1:]...); err != nil {
			return fmt.Errorf("partitioning %s: %w", diskPath, err)
		}
	}
	return nil
}

// CreateBtrfsMirror wipes the disks (what RAIDCandidate gave), makes one partition on each and a Btrfs RAID1 over the partitions, labelled label, and keeps it
// in btrfs.json. It answers the first partition, which mounts the mirror. Nothing is wiped while btrfs-progs is missing; nothing is kept unless mkfs worked.
func CreateBtrfsMirror(disks []model.LSBLKModel, label string) (string, error) {
	if len(disks) < 2 {
		return "", fmt.Errorf("%w: a mirror needs 2", ErrRAIDTooFewDisks)
	}
	seen := map[string]bool{}
	for _, d := range disks {
		if seen[d.Path] {
			return "", ErrRAIDSameDisk
		}
		seen[d.Path] = true
	}
	if !hasBtrfsKernel() {
		return "", ErrNoBtrfsKernel
	}
	if err := ensureBtrfsProgs(); err != nil {
		return "", err
	}
	for _, d := range disks {
		if err := wipeRAIDDisk(d); err != nil {
			return "", err
		}
	}
	parts := make([]string, 0, len(disks))
	for _, d := range disks {
		if err := partitionForBtrfs(d.Path); err != nil {
			return "", err
		}
		parts = append(parts, btrfsPartitionOf(d.Path))
	}
	_ = raidRun("udevadm", "settle")
	args := append([]string{"-f", "-L", label, "-d", "raid1", "-m", "raid1"}, parts...)
	if err := raidRun("mkfs.btrfs", args...); err != nil {
		return "", fmt.Errorf("mkfs.btrfs on %v: %w", parts, err)
	}
	_ = raidRun("udevadm", "settle")

	out, _ := btrfsOutput("btrfs", "filesystem", "show", "--raw", parts[0])
	shown := parseBtrfsShow(out)
	if len(shown) != 1 {
		return parts[0], fmt.Errorf("the mirror on %v is made but btrfs does not show it", parts)
	}
	fs := shown[0]
	mirror := btrfsMirror{UUID: fs.UUID, Profile: "raid1", Devices: map[int]btrfsDeviceInfo{}, Baseline: map[int]int64{}, ScrubHour: btrfsScrubHourDefault()}
	// mkfs gives the devids in the order of the devices it was given
	for i, d := range disks {
		mirror.Devices[i+1] = btrfsDeviceInfo{Disk: d.Name, Model: d.Model, Serial: d.Serial, Size: int64(d.Size)}
		mirror.Baseline[i+1] = 0
	}
	btrfsStateMu.Lock()
	defer btrfsStateMu.Unlock()
	state, err := loadBtrfsState()
	if err != nil {
		return parts[0], fmt.Errorf("the mirror is made but btrfs.json cannot be read: %w", err)
	}
	state[fs.UUID] = mirror
	if err := saveBtrfsState(state); err != nil {
		return parts[0], fmt.Errorf("the mirror is made but could not be kept in btrfs.json: %w", err)
	}
	return parts[0], nil
}
