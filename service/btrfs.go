package service

import (
	"bufio"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
)

// Btrfs mirrors as RAID arrays: what GET /v1/disks/raid lists beside the md arrays. Reading only, and only what the kernel holds: a mounted filesystem is
// asked through its mount point (ioctls, no disk read), a mirror of ours that is not mounted is told from btrfs.json. No `btrfs filesystem show` without a
// mount point: that one reads the superblock of every disk, and would wake a sleeping one.

// btrfsReading is what the status commands said of a mounted filesystem.
type btrfsReading struct {
	Mount                   string // empty when it is not mounted
	Data, Meta              []string
	Errors                  map[int]int64
	Scrub, Replace, Balance btrfsProgress
}

// Seams for the tests.
var (
	// btrfsOutput runs a btrfs command and answers what it printed, also when it exits non-zero: btrfs balance status exits 1 while a balance runs.
	// (command.ExecuteCommand drops the output of a command that fails.)
	btrfsOutput = func(name string, args ...string) (string, error) {
		out, err := exec.Command(name, args...).Output()
		return string(out), err
	}
	hasBtrfs = func() bool { _, err := exec.LookPath("btrfs"); return err == nil }
	// btrfsMounts are the mount points of the Btrfs filesystems, from /proc/self/mounts, the system's own "/" left out.
	btrfsMounts = mountedBtrfs
)

var btrfsPartitionSuffix = regexp.MustCompile(`^(.*?)(p?\d+)$`)

// BtrfsArrays lists the Btrfs filesystems of two disks or more that are mounted, ours or made by hand, and the mirrors ReCasaOS made that are not.
// A mirror of ours seen missing a disk is remembered as degraded (btrfs.json), for the day the disk is back.
func BtrfsArrays() []RAIDArray {
	arrays := []RAIDArray{}
	if !hasBtrfs() {
		return arrays
	}
	state, _ := loadBtrfsState()
	seen := map[string]bool{}
	for _, mount := range btrfsMounts() {
		out, _ := btrfsOutput("btrfs", "filesystem", "show", "--raw", mount)
		shown := parseBtrfsShow(out)
		if len(shown) != 1 || len(shown[0].Devices) < 2 || seen[shown[0].UUID] {
			continue
		}
		fs := shown[0]
		seen[fs.UUID] = true
		var st *btrfsMirror
		if m, ok := state[fs.UUID]; ok {
			if fs.Missing > 0 && !m.Degraded {
				m.Degraded = true
				_ = updateBtrfsState(fs.UUID, func(kept *btrfsMirror) { kept.Degraded = true })
			}
			st = &m
		}
		arrays = append(arrays, btrfsArray(fs, readBtrfs(fs, mount), st))
	}
	for uuid, m := range state {
		if seen[uuid] {
			continue
		}
		m := m
		fs := btrfsFS{UUID: uuid}
		for devid, d := range m.Devices {
			fs.Devices = append(fs.Devices, btrfsDevice{DevID: devid, Size: d.Size})
		}
		sort.Slice(fs.Devices, func(i, j int) bool { return fs.Devices[i].DevID < fs.Devices[j].DevID })
		idle := btrfsProgress{Percent: -1}
		arrays = append(arrays, btrfsArray(fs, btrfsReading{Scrub: idle, Replace: idle, Balance: idle}, &m))
	}
	sort.Slice(arrays, func(i, j int) bool { return arrays[i].Name < arrays[j].Name })
	return arrays
}

// InBtrfsMirror says whether the filesystem uuid is a mirror ReCasaOS made: none of its disks is formatted alone.
func InBtrfsMirror(uuid string) bool {
	if uuid == "" {
		return false
	}
	state, err := loadBtrfsState()
	if err != nil {
		return false
	}
	_, ok := state[uuid]
	return ok
}

// FilesystemMountPoint is where a disk of list shows the filesystem uuid mounted, "" when none does: the disks of a Btrfs filesystem share it, lsblk shows the mount on
// one of them only, and the kernel does not hold one that came back.
func FilesystemMountPoint(uuid string, list []model.LSBLKModel) string {
	if uuid == "" {
		return ""
	}
	for _, d := range list {
		if b := WalkDisk(d, 5, func(b model.LSBLKModel) bool { return b.UUID == uuid && b.MountPoint != "" }); b != nil {
			return b.MountPoint
		}
	}
	return ""
}

// InUnmountedBtrfsMirror says whether disk is in a mirror ReCasaOS made whose disks are all in list and which is not mounted: it only has to be mounted. Beside a
// mounted mirror, a free disk with its UUID is one that left it; one that lacks a disk does not mount from the dashboard. The disks of both may be erased.
func InUnmountedBtrfsMirror(disk model.LSBLKModel, list []model.LSBLKModel) bool {
	state, err := loadBtrfsState()
	if err != nil {
		return false
	}
	return WalkDisk(disk, 5, func(b model.LSBLKModel) bool {
		mirror, ours := state[b.UUID]
		return ours && FilesystemMountPoint(b.UUID, list) == "" && !btrfsMissingMembers(list, map[string]btrfsMirror{b.UUID: mirror})
	}) != nil
}

// AllRAIDArrays is the md arrays then the Btrfs mirrors.
func AllRAIDArrays(sys string) []RAIDArray {
	return append(RAIDArrays(sys), BtrfsArrays()...)
}

func readBtrfs(fs btrfsFS, mount string) btrfsReading {
	r := btrfsReading{Mount: mount}
	if out, _ := btrfsOutput("btrfs", "device", "stats", mount); out != "" {
		r.Errors = parseBtrfsStats(out, fs.Devices)
	}
	out, _ := btrfsOutput("btrfs", "filesystem", "df", mount)
	r.Data, r.Meta = parseBtrfsProfiles(out)
	out, _ = btrfsOutput("btrfs", "scrub", "status", mount)
	r.Scrub = parseScrubStatus(out)
	out, _ = btrfsOutput("btrfs", "replace", "status", "-1", mount)
	r.Replace = parseReplaceStatus(out)
	out, _ = btrfsOutput("btrfs", "balance", "status", mount)
	r.Balance = parseBalanceStatus(out)
	return r
}

// btrfsArray puts a Btrfs filesystem in the words of a RAID array. st is its entry in btrfs.json, nil for one made by hand.
func btrfsArray(fs btrfsFS, r btrfsReading, st *btrfsMirror) RAIDArray {
	a := RAIDArray{
		Engine:    "btrfs",
		Managed:   st != nil,
		Name:      "btrfs-" + fs.UUID[:min(8, len(fs.UUID))],
		Path:      r.Mount,
		Disks:     len(fs.Devices),
		Missing:   fs.Missing,
		Size:      mirrorRoom(fs.Devices),
		Used:      fs.Used,
		Action:    "idle",
		Progress:  -1,
		Remaining: -1,
		Members:   []RAIDMember{},
	}
	if a.Path == "" {
		a.Path = "UUID=" + fs.UUID
	}
	if st != nil {
		hour := st.ScrubHour
		a.ScrubHour = &hour
		if !st.LastScrub.IsZero() {
			last := st.LastScrub
			a.LastScrub = &last
			found, lost := st.ScrubErrors, st.ScrubUncorrectable
			a.ScrubErrors, a.ScrubUncorrectable = &found, &lost
		}
	}
	extra := false // chunks kept in another profile than raid1: written while a disk was missing
	if onlyRAID1(r.Data) && onlyRAID1(r.Meta) {
		a.Level = "raid1"
	} else if hasRAID1(r.Data) && hasRAID1(r.Meta) && st != nil {
		a.Level, extra = "raid1", true
	} else {
		a.Level = strings.Join(append(append([]string{}, r.Data...), notIn(r.Meta, r.Data)...), ",")
	}
	for _, d := range fs.Devices {
		m := RAIDMember{Slot: d.DevID, Errors: r.Errors[d.DevID], State: "active", Size: d.Size}
		var kept btrfsDeviceInfo
		if st != nil {
			kept = st.Devices[d.DevID]
		}
		switch {
		case d.Missing:
			// gone: named as it was when it joined, the name the kernel gave it then
			m.Name, m.State, m.Disk, m.Model, m.Serial = "missing", "missing", kept.Disk, kept.Model, kept.Serial
		case d.Path == "":
			// a mirror of ours that is not mounted: what was kept is all there is
			m.State, m.Disk, m.Model, m.Serial = "missing", kept.Disk, kept.Model, kept.Serial
		default:
			// there: named by the partition it is on now (a reboot may have given the disks other names)
			m.Name = strings.TrimPrefix(d.Path, "/dev/")
			m.Disk = btrfsPartitionSuffix.ReplaceAllString(m.Name, "$1")
			base := int64(0)
			if st != nil {
				base = st.Baseline[d.DevID]
			}
			if m.Errors > base {
				m.State = "faulty"
			}
		}
		a.Members = append(a.Members, m)
	}
	for _, p := range []btrfsProgress{r.Replace, r.Balance, r.Scrub} {
		if p.Running {
			a.Action, a.Progress = p.Action, p.Percent
			break
		}
	}
	switch {
	case r.Mount == "":
		a.State, a.Reason = "inactive", "not mounted"
	case r.Replace.Running:
		a.State = "rebuilding"
		for i := range a.Members {
			if a.Members[i].State == "missing" {
				a.Members[i].State = "rebuilding"
			}
		}
	case fs.Missing > 0:
		a.State, a.Reason = "degraded", "a disk is missing"
	case st != nil && st.Degraded:
		a.State, a.Reason = "degraded", "the mirror ran without one of its disks: it needs a resync"
	case extra && !r.Balance.Running:
		a.State, a.Reason = "degraded", "some data was written while a disk was missing and has one copy: the mirror needs a resync"
	case r.Balance.Running:
		a.State = "reshaping"
	case r.Scrub.Running:
		a.State = "checking"
	default:
		a.State = "ok"
	}
	if st != nil && st.LastError != "" && a.Reason == "" {
		a.Reason = st.LastError
	} else if st != nil && st.LastError != "" {
		a.Reason += "; " + st.LastError
	}
	return a
}

// mirrorRoom is what two copies of everything leave of the devices: half of all, unless the biggest holds more than all the others.
func mirrorRoom(devs []btrfsDevice) int64 {
	var sum, largest int64
	for _, d := range devs {
		sum += d.Size
		if d.Size > largest {
			largest = d.Size
		}
	}
	return min(sum/2, sum-largest)
}

func onlyRAID1(profiles []string) bool { return len(profiles) == 1 && profiles[0] == "raid1" }

func hasRAID1(profiles []string) bool {
	for _, p := range profiles {
		if p == "raid1" {
			return true
		}
	}
	return false
}

func notIn(list, other []string) []string {
	var out []string
	for _, p := range list {
		found := false
		for _, o := range other {
			found = found || o == p
		}
		if !found {
			out = append(out, p)
		}
	}
	return out
}

// mountedBtrfs reads /proc/self/mounts for the mount points of Btrfs filesystems but "/", each once.
func mountedBtrfs() []string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	var mounts []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 3 && fields[2] == "btrfs" && fields[1] != "/" && !seen[fields[0]] {
			seen[fields[0]] = true
			mounts = append(mounts, strings.ReplaceAll(fields[1], `\040`, " "))
		}
	}
	return mounts
}
