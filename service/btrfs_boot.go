package service

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/file"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/utils/command"
	"go.uber.org/zap"
)

// A Btrfs mirror at the start of the box, and the disk that was missing when it comes back. A mirror whose disk is late is waited for as an md array is; one
// whose disk is gone mounts with -o degraded, once, and says so; never is degraded written anywhere to stay. A disk that comes back while the mirror runs is
// taken in by the kernel at the next scan, its data behind: the mirror reads degraded until a resync (a scrub, then the chunks written with one copy given
// their second).

// Seams for the tests.
var (
	// btrfsDegradedMount mounts a mirror that lacks a disk.
	btrfsDegradedMount = func(path, mountPoint string) error {
		if err := file.IsNotExistMkDir(mountPoint); err != nil {
			return err
		}
		if out, err := command.ExecuteCommand("mount", "-t", "btrfs", "-o", "degraded", path, mountPoint); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	// btrfsMountOptions are the options a mount point is mounted with, from /proc/self/mounts.
	btrfsMountOptions = mountOptionsOf
)

// btrfsMissingMembers says whether a mirror ReCasaOS made has fewer partitions in list than it has disks.
func btrfsMissingMembers(list []model.LSBLKModel, state map[string]btrfsMirror) bool {
	seen := map[string]int{}
	for _, d := range list {
		WalkDisk(d, 5, func(b model.LSBLKModel) bool {
			if b.FsType == "btrfs" && b.UUID != "" {
				seen[b.UUID]++
			}
			return false
		})
	}
	for uuid, m := range state {
		if seen[uuid] < len(m.Devices) {
			return true
		}
	}
	return false
}

// awaitBtrfsMirrors reads the disks with list again, once a second (wait), while a mirror misses a disk, for tries seconds at most.
func awaitBtrfsMirrors(disks []model.LSBLKModel, state map[string]btrfsMirror, list func() []model.LSBLKModel, wait func(), tries int) []model.LSBLKModel {
	for ; tries > 0 && btrfsMissingMembers(disks, state); tries-- {
		wait()
		disks = list()
	}
	return disks
}

func (d *diskService) awaitBtrfsMirrors(disks []model.LSBLKModel) []model.LSBLKModel {
	state, err := loadBtrfsState()
	if err != nil || len(state) == 0 || !hasBtrfs() {
		return disks
	}
	_ = raidRun("btrfs", "device", "scan")
	return awaitBtrfsMirrors(disks, state, func() []model.LSBLKModel { d.RemoveLSBLKCache(); return d.LSBLK(true) }, func() { time.Sleep(time.Second) }, raidAssemblyTries)
}

// mountBtrfs mounts a Btrfs storage with plain; when that fails because the filesystem misses a disk, once more with -o degraded. It says whether it is degraded.
func mountBtrfs(path, mountPoint string, plain func(path, mountPoint string) error) (bool, error) {
	err := plain(path, mountPoint)
	if err == nil {
		return false, nil
	}
	out, _ := btrfsOutput("btrfs", "filesystem", "show", "--raw", path)
	fs := parseBtrfsShow(out)
	if len(fs) != 1 || fs[0].Missing == 0 {
		return false, err
	}
	logger.Error("a Btrfs mirror misses a disk: it is mounted degraded", zap.String("path", path), zap.String("mount point", mountPoint), zap.Int("missing", fs[0].Missing))
	if derr := btrfsDegradedMount(path, mountPoint); derr != nil {
		return false, fmt.Errorf("%v; and degraded: %w", err, derr)
	}
	return true, nil
}

// btrfsMountedUUIDs are the Btrfs storages already mounted where they belong (mountPoints, by UUID): another member of the same mirror is not to be mounted again.
func btrfsMountedUUIDs(list []model.LSBLKModel, mountPoints map[string]string) map[string]bool {
	mounted := map[string]bool{}
	for _, d := range list {
		WalkDisk(d, 5, func(b model.LSBLKModel) bool {
			if b.FsType == "btrfs" && b.MountPoint != "" && b.MountPoint == mountPoints[b.UUID] {
				mounted[b.UUID] = true
			}
			return false
		})
	}
	return mounted
}

// NoteReturnedBtrfsDisks marks, in btrfs.json, a mirror mounted degraded that no longer misses a disk: the disk came back, behind. Nothing is mounted again.
func NoteReturnedBtrfsDisks() {
	if !hasBtrfs() {
		return
	}
	state, err := loadBtrfsState()
	if err != nil || len(state) == 0 {
		return
	}
	_ = raidRun("btrfs", "device", "scan")
	out, _ := btrfsOutput("btrfs", "filesystem", "show", "--raw")
	for _, fs := range parseBtrfsShow(out) {
		m, ok := state[fs.UUID]
		if !ok || m.Returned || fs.Missing > 0 {
			continue
		}
		mount := btrfsMountOf(fs)
		if mount == "" || !strings.Contains(","+btrfsMountOptions(mount)+",", ",degraded,") {
			continue
		}
		logger.Info("a disk of a Btrfs mirror came back: the mirror needs a resync", zap.String("mount", mount))
		if err := updateBtrfsState(fs.UUID, func(m *btrfsMirror) { m.Returned = true }); err != nil {
			logger.Error("error when keeping a returned disk", zap.Error(err), zap.String("mirror", fs.UUID))
		}
	}
}

// ResyncBtrfsMirror brings a mirror whose every disk is there back to two copies of everything: a scrub, which rewrites what a returned disk has behind from
// the good copy, then a balance that gives their second copy to the chunks written while a disk was missing. It runs in the background; the mirror stays mounted.
func ResyncBtrfsMirror(array RAIDArray) error {
	uuid, _, err := managedMounted(array)
	if err != nil {
		return err
	}
	if array.Missing > 0 {
		return fmt.Errorf("%w: a disk is still missing, replace it", ErrRAIDTooFewDisks)
	}
	if array.State != "degraded" {
		return ErrRAIDWhole
	}
	mount := array.Path
	btrfsGo(func() {
		if err := raidRun("btrfs", "scrub", "start", "-B", mount); err != nil {
			logger.Error("error when scrubbing a Btrfs mirror to resync it", zap.Error(err), zap.String("mount", mount))
		}
		if err := raidRun("btrfs", "balance", "start", "-dconvert=raid1,soft", "-mconvert=raid1,soft", mount); err != nil {
			logger.Error("error when giving a Btrfs mirror its second copies", zap.Error(err), zap.String("mount", mount))
			return
		}
		if err := updateBtrfsState(uuid, func(m *btrfsMirror) { m.Returned = false }); err != nil {
			logger.Error("error when keeping a resync", zap.Error(err), zap.String("mirror", uuid))
		}
	})
	return nil
}

// ResyncBtrfsMirrorsThatNeedIt resyncs, at the start of the box, the mirrors that are whole again but still have chunks with one copy or a disk that came back.
func ResyncBtrfsMirrorsThatNeedIt() {
	for _, a := range BtrfsArrays() {
		if a.Managed && a.State == "degraded" && a.Missing == 0 {
			if err := ResyncBtrfsMirror(a); err != nil {
				logger.Error("error when resyncing a Btrfs mirror at start", zap.Error(err), zap.String("mirror", a.Name))
			}
		}
	}
}

func mountOptionsOf(mount string) string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 4 && strings.ReplaceAll(fields[1], `\040`, " ") == mount {
			return fields[3]
		}
	}
	return ""
}
