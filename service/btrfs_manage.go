package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"go.uber.org/zap"
)

// Repairing a Btrfs mirror: a disk added (or put in the place of the one that is missing), a disk taken out, the mirror deleted; and a check of any array, a
// scrub for Btrfs, a check of md. Only a mirror ReCasaOS made is changed; one made by hand may only be checked.

var (
	ErrRAIDNotManaged = errors.New("this Btrfs was made outside ReCasaOS: manage it by hand")
	ErrRAIDNoSuchDisk = errors.New("no such disk in this array")
	ErrRAIDNoRoom     = errors.New("the other disks cannot hold two copies of what the mirror holds")
	ErrBtrfsMember    = errors.New("this disk is part of a Btrfs mirror: delete the mirror to free its disks")
)

// keepBtrfsError keeps why a job left running after an answer did not end well: the mirror says it until a job ends well.
func keepBtrfsError(uuid, reason string) {
	logger.Error("a job of a Btrfs mirror did not end well", zap.String("mirror", uuid), zap.String("reason", reason))
	if err := updateBtrfsState(uuid, func(m *btrfsMirror) { m.LastError = reason }); err != nil {
		logger.Error("error when keeping the error of a job", zap.Error(err), zap.String("mirror", uuid))
	}
}

// Seams for the tests.
var (
	// btrfsPollWait is the pause between two readings of a long job (a replace).
	btrfsPollWait = func() { time.Sleep(30 * time.Second) }
	// raidSyncAction writes the action of an md array (check, idle) to the kernel.
	raidSyncAction = func(name, value string) error {
		return os.WriteFile(filepath.Join("/sys/block", name, "md", "sync_action"), []byte(value), 0o200)
	}
)

// btrfsJobs are the jobs left running after an answer (a replace followed, a disk taken out); the tests wait for them.
var btrfsJobs sync.WaitGroup

func btrfsGo(job func()) {
	btrfsJobs.Add(1)
	go func() {
		defer btrfsJobs.Done()
		job()
	}()
}

func waitBtrfsJobs() { btrfsJobs.Wait() }

// btrfsStateOf finds the array's entry in btrfs.json: its name is btrfs- and the start of the UUID.
func btrfsStateOf(array RAIDArray) (string, btrfsMirror, bool) {
	state, err := loadBtrfsState()
	if err != nil {
		return "", btrfsMirror{}, false
	}
	prefix := strings.TrimPrefix(array.Name, "btrfs-")
	for uuid, m := range state {
		if strings.HasPrefix(uuid, prefix) {
			return uuid, m, true
		}
	}
	return "", btrfsMirror{}, false
}

// updateBtrfsState changes the entry uuid under the lock; a mirror no longer kept is left alone.
func updateBtrfsState(uuid string, change func(*btrfsMirror)) error {
	btrfsStateMu.Lock()
	defer btrfsStateMu.Unlock()
	state, err := loadBtrfsState()
	if err != nil {
		return err
	}
	m, ok := state[uuid]
	if !ok {
		return nil
	}
	if m.Devices == nil {
		m.Devices = map[int]btrfsDeviceInfo{}
	}
	if m.Baseline == nil {
		m.Baseline = map[int]int64{}
	}
	change(&m)
	state[uuid] = m
	return saveBtrfsState(state)
}

func managedMounted(array RAIDArray) (string, btrfsMirror, error) {
	uuid, m, ok := btrfsStateOf(array)
	if !array.Managed || !ok {
		return "", m, ErrRAIDNotManaged
	}
	if array.State == "inactive" {
		return "", m, ErrRAIDNotRunning
	}
	return uuid, m, nil
}

func infoOf(disk model.LSBLKModel) btrfsDeviceInfo {
	return btrfsDeviceInfo{Disk: disk.Name, Model: disk.Model, Serial: disk.Serial, Size: int64(disk.Size)}
}

// prepareBtrfsDisk wipes a blank disk and gives it its one partition, which it answers.
func prepareBtrfsDisk(disk model.LSBLKModel) (string, error) {
	if err := ensureBtrfsProgs(); err != nil {
		return "", err
	}
	if err := wipeRAIDDisk(disk); err != nil {
		return "", err
	}
	if err := partitionForBtrfs(disk.Path); err != nil {
		return "", err
	}
	_ = raidRun("udevadm", "settle")
	return btrfsPartitionOf(disk.Path), nil
}

// AddBtrfsDisk adds a blank disk to a mirror. A mirror that misses a disk gets it in that disk's place (ReplaceBtrfsDisk); a healthy one only grows: nothing
// is moved, new writes fill the new disk over time.
func AddBtrfsDisk(array RAIDArray, disk model.LSBLKModel) error {
	uuid, _, err := managedMounted(array)
	if err != nil {
		return err
	}
	for _, m := range array.Members {
		if m.State == "missing" {
			return ReplaceBtrfsDisk(array, m.Slot, disk)
		}
	}
	part, err := prepareBtrfsDisk(disk)
	if err != nil {
		return err
	}
	if err := raidRun("btrfs", "device", "add", "-f", part, array.Path); err != nil {
		return fmt.Errorf("adding %s to %s: %w", part, array.Path, err)
	}
	out, _ := btrfsOutput("btrfs", "filesystem", "show", "--raw", array.Path)
	return updateBtrfsState(uuid, func(m *btrfsMirror) {
		for _, fs := range parseBtrfsShow(out) {
			for _, d := range fs.Devices {
				if _, known := m.Devices[d.DevID]; !known && !d.Missing {
					m.Devices[d.DevID] = infoOf(disk)
					m.Baseline[d.DevID] = 0
				}
			}
		}
	})
}

// ReplaceBtrfsDisk puts a blank disk in the place of the device devid, which is missing: the disk must hold at least what it held. The replace runs in the
// background; when it is over, the data written while the disk was missing is given its second copy again (followBtrfsReplace).
func ReplaceBtrfsDisk(array RAIDArray, devid int, disk model.LSBLKModel) error {
	uuid, m, err := managedMounted(array)
	if err != nil {
		return err
	}
	if was := m.Devices[devid].Size; was > 0 && int64(disk.Size) < was {
		return ErrRAIDDiskTooSmall
	}
	part, err := prepareBtrfsDisk(disk)
	if err != nil {
		return err
	}
	if err := raidRun("btrfs", "replace", "start", strconv.Itoa(devid), part, array.Path); err != nil {
		return fmt.Errorf("putting %s in the place of device %d of %s: %w", part, devid, array.Path, err)
	}
	if err := updateBtrfsState(uuid, func(m *btrfsMirror) { m.Devices[devid] = infoOf(disk) }); err != nil {
		logger.Error("error when keeping the disk of a replace", zap.Error(err), zap.String("mirror", uuid))
	}
	mount := array.Path
	btrfsGo(func() { followBtrfsReplace(uuid, mount, devid) })
	return nil
}

// followBtrfsReplace waits for the replace of devid to end. Once it is finished, what was written with one copy gets its second one (a balance that converts
// only those chunks, in the background) and the new disk's errors start from its counters of now.
func followBtrfsReplace(uuid, mount string, devid int) {
	// btrfs replace start goes on in the background: its status may say "Never started" for a moment
	notYet := 10
	for {
		out, _ := btrfsOutput("btrfs", "replace", "status", "-1", mount)
		p := parseReplaceStatus(out)
		if p.Running || (p.Status == "" && notYet > 0) {
			if !p.Running {
				notYet--
			}
			btrfsPollWait()
			continue
		}
		if p.Status != "finished" {
			keepBtrfsError(uuid, fmt.Sprintf("the replace of disk %d did not finish: %s", devid, strings.TrimSpace(out)))
			return
		}
		break
	}
	balanced := true
	if err := raidRun("btrfs", "balance", "start", "--bg", "-dconvert=raid1,soft", "-mconvert=raid1,soft", mount); err != nil {
		keepBtrfsError(uuid, fmt.Sprintf("the second copies could not be made after the replace: %v", err))
		balanced = false
	}
	stats, _ := btrfsOutput("btrfs", "device", "stats", mount)
	show, _ := btrfsOutput("btrfs", "filesystem", "show", "--raw", mount)
	var devs []btrfsDevice
	if fs := parseBtrfsShow(show); len(fs) == 1 {
		devs = fs[0].Devices
	}
	errs := parseBtrfsStats(stats, devs)
	if err := updateBtrfsState(uuid, func(m *btrfsMirror) {
		m.Baseline[devid] = errs[devid]
		if balanced {
			m.Degraded, m.LastError = false, ""
		}
	}); err != nil {
		logger.Error("error when keeping the baseline of a replaced disk", zap.Error(err), zap.String("mirror", uuid))
	}
}

// RemoveBtrfsDisk takes a device out of a mirror: member is its name (sdc1) or "missing" for the one that is gone. At least two disks stay; the data moves off
// the disk first, in the background.
func RemoveBtrfsDisk(array RAIDArray, member string) error {
	uuid, _, err := managedMounted(array)
	if err != nil {
		return err
	}
	present, devid, found := 0, 0, false
	for _, m := range array.Members {
		if m.State != "missing" {
			present++
		}
		if m.Name == member {
			devid, found = m.Slot, true
		}
	}
	if !found {
		return ErrRAIDNoSuchDisk
	}
	left := present
	if member != "missing" {
		left--
	}
	if left < 2 {
		return fmt.Errorf("%w: a mirror keeps two disks", ErrRAIDTooFewDisks)
	}
	if member != "missing" {
		var rest []btrfsDevice
		for _, m := range array.Members {
			if m.State != "missing" && m.Name != member {
				rest = append(rest, btrfsDevice{DevID: m.Slot, Size: m.Size})
			}
		}
		// a tenth kept free: Btrfs needs room of its own to move the chunks
		if room := mirrorRoom(rest); array.Used > 0 && room-room/10 < array.Used {
			return ErrRAIDNoRoom
		}
	}
	if err := ensureBtrfsProgs(); err != nil {
		return err
	}
	target := member
	if member != "missing" {
		target = "/dev/" + member
	}
	mount := array.Path
	btrfsGo(func() {
		if err := raidRun("btrfs", "device", "remove", target, mount); err != nil {
			keepBtrfsError(uuid, fmt.Sprintf("taking %s out did not end: %v", strings.TrimPrefix(target, "/dev/"), err))
			return
		}
		if err := updateBtrfsState(uuid, func(m *btrfsMirror) {
			delete(m.Devices, devid)
			delete(m.Baseline, devid)
			m.LastError = ""
			// the missing disk taken out: what is left is whole
			if target == "missing" {
				m.Degraded = false
			}
		}); err != nil {
			logger.Error("error when forgetting a disk taken out", zap.Error(err), zap.String("mirror", uuid))
		}
	})
	return nil
}

// DeleteBtrfsMirror erases the disks of a mirror the caller has unmounted, and forgets it.
func DeleteBtrfsMirror(array RAIDArray, disks []model.LSBLKModel) error {
	uuid, _, ok := btrfsStateOf(array)
	if !array.Managed || !ok {
		return ErrRAIDNotManaged
	}
	for _, d := range disks {
		if err := wipeRAIDDisk(d); err != nil {
			return err
		}
	}
	btrfsStateMu.Lock()
	defer btrfsStateMu.Unlock()
	state, err := loadBtrfsState()
	if err != nil {
		return err
	}
	delete(state, uuid)
	return saveBtrfsState(state)
}

// StartRAIDCheck reads all of an array to find what is damaged: a scrub of a Btrfs mirror (which repairs from the other copy), a check of an md array.
func StartRAIDCheck(array RAIDArray) error {
	if array.State == "inactive" {
		return ErrRAIDNotRunning
	}
	if array.Engine == "btrfs" {
		if err := raidRun("btrfs", "scrub", "start", array.Path); err != nil {
			return fmt.Errorf("starting a scrub of %s: %w", array.Path, err)
		}
		return nil
	}
	return raidSyncAction(array.Name, "check")
}

// StopRAIDCheck stops it.
func StopRAIDCheck(array RAIDArray) error {
	if array.Engine == "btrfs" {
		if err := raidRun("btrfs", "scrub", "cancel", array.Path); err != nil {
			return fmt.Errorf("stopping the scrub of %s: %w", array.Path, err)
		}
		return nil
	}
	return raidSyncAction(array.Name, "idle")
}
