package service

import (
	"fmt"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/file"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/utils/command"
	"go.uber.org/zap"
)

// A Btrfs mirror at the start of the box, and the disk that was missing when it comes back. A mirror whose disk is late is waited for as an md array is; one
// whose disk is gone mounts with -o degraded, once, and says so; never is degraded written anywhere to stay. That it ran degraded is kept in btrfs.json: a
// disk that is back (the kernel takes it in at the scan, or the next boot mounts plainly) has its data behind, and the mirror reads degraded until a resync
// (a scrub, then the chunks written with one copy given their second), a replace or the removal of the missing disk.

// Seams for the tests.
var (
	// btrfsDegradedMount mounts a mirror that lacks a disk.
	btrfsDegradedMount = func(path, mountPoint, options string) error {
		if err := file.IsNotExistMkDir(mountPoint); err != nil {
			return err
		}
		if out, err := command.ExecuteCommand("mount", "-t", "btrfs", "-o", options, path, mountPoint); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	btrfsWait = func() { time.Sleep(time.Second) }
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
// One made outside ReCasaOS is not waited for at boot (awaitBtrfsMirrors) and nobody resyncs it: its disk is waited for here, then it is mounted read-only.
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
	options := "degraded"
	if !InBtrfsMirror(fs[0].UUID) {
		options = "degraded,ro"
		for tries := raidAssemblyTries; tries > 0; tries-- {
			btrfsWait()
			_, _ = btrfsOutput("btrfs", "device", "scan")
			if plain(path, mountPoint) == nil {
				return false, nil
			}
		}
	}
	logger.Error("a Btrfs mirror misses a disk: it is mounted degraded", zap.String("path", path), zap.String("mount point", mountPoint), zap.Int("missing", fs[0].Missing), zap.String("options", options))
	if derr := btrfsDegradedMount(path, mountPoint, options); derr != nil {
		return false, fmt.Errorf("%v; and degraded: %w", err, derr)
	}
	// remembered, for the boot where the disk is back and the mount is plain again
	if err := updateBtrfsState(fs[0].UUID, func(m *btrfsMirror) { m.Degraded = true }); err != nil {
		logger.Error("error when keeping a degraded mount", zap.Error(err), zap.String("mirror", fs[0].UUID))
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
	if array.Action != "idle" {
		return ErrRAIDNotSettled
	}
	mount := array.Path
	btrfsGo(func() {
		// the stale copies are only trusted once a scrub has read everything and repaired what differs
		if err := raidRun("btrfs", "scrub", "start", "-B", mount); err != nil {
			keepBtrfsError(uuid, fmt.Sprintf("the resync's check did not end: %v", err))
			return
		}
		out, _ := btrfsOutput("btrfs", "scrub", "status", mount)
		if p := parseScrubStatus(out); p.Uncorrectable > 0 {
			_ = updateBtrfsState(uuid, func(m *btrfsMirror) { m.ScrubErrors, m.ScrubUncorrectable = p.Errors, p.Uncorrectable })
			keepBtrfsError(uuid, fmt.Sprintf("the resync's check found %d errors it could not repair", p.Uncorrectable))
			return
		}
		if err := raidRun("btrfs", "balance", "start", "-dconvert=raid1,soft", "-mconvert=raid1,soft", mount); err != nil {
			keepBtrfsError(uuid, fmt.Sprintf("the second copies could not be made: %v", err))
			return
		}
		if err := updateBtrfsState(uuid, func(m *btrfsMirror) { m.Degraded, m.LastError = false, "" }); err != nil {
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
