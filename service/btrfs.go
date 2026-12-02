package service

import (
	"bufio"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

// Btrfs mirrors as RAID arrays: what GET /v1/disks/raid lists beside the md arrays. Reading only: the six commands below ask the kernel, they write nothing.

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
	// btrfsMountOf is where the filesystem is mounted, from /proc/self/mounts; empty when it is not.
	btrfsMountOf = mountOfBtrfs
)

var btrfsPartitionSuffix = regexp.MustCompile(`^(.*?)(p?\d+)$`)

// BtrfsArrays lists the Btrfs filesystems of two disks or more: those ReCasaOS made (in btrfs.json), mounted or not, and those made by hand that are mounted.
func BtrfsArrays() []RAIDArray {
	arrays := []RAIDArray{}
	if !hasBtrfs() {
		return arrays
	}
	out, err := btrfsOutput("btrfs", "filesystem", "show", "--raw")
	if err != nil && out == "" {
		return arrays
	}
	state, _ := loadBtrfsState()
	for _, fs := range parseBtrfsShow(out) {
		if len(fs.Devices) < 2 {
			continue
		}
		var st *btrfsMirror
		if m, ok := state[fs.UUID]; ok {
			st = &m
		}
		r := btrfsReading{Mount: btrfsMountOf(fs), Scrub: btrfsProgress{Percent: -1}, Replace: btrfsProgress{Percent: -1}, Balance: btrfsProgress{Percent: -1}}
		if r.Mount == "" && st == nil {
			continue
		}
		if r.Mount != "" {
			r = readBtrfs(fs, r.Mount)
		}
		arrays = append(arrays, btrfsArray(fs, r, st))
	}
	sort.Slice(arrays, func(i, j int) bool { return arrays[i].Name < arrays[j].Name })
	return arrays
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
		m := RAIDMember{Slot: d.DevID, Errors: r.Errors[d.DevID], State: "active"}
		if st != nil {
			m.Disk = st.Devices[d.DevID].Disk
		}
		switch {
		case d.Missing:
			m.Name, m.State = "missing", "missing"
		default:
			m.Name = strings.TrimPrefix(d.Path, "/dev/")
			if m.Disk == "" {
				m.Disk = btrfsPartitionSuffix.ReplaceAllString(m.Name, "$1")
			}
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
	case st != nil && st.Returned:
		a.State, a.Reason = "degraded", "a disk came back: the mirror needs a resync"
	case extra && !r.Balance.Running:
		a.State, a.Reason = "degraded", "some data was written while a disk was missing and has one copy: the mirror needs a resync"
	case r.Balance.Running:
		a.State = "reshaping"
	case r.Scrub.Running:
		a.State = "checking"
	default:
		a.State = "ok"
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

// mountOfBtrfs reads /proc/self/mounts for the first mount of one of the filesystem's devices.
func mountOfBtrfs(fs btrfsFS) string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return ""
	}
	defer f.Close()
	paths := map[string]bool{}
	for _, d := range fs.Devices {
		if d.Path != "" {
			paths[d.Path] = true
		}
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 3 && fields[2] == "btrfs" && paths[fields[0]] && fields[1] != "/" {
			return strings.ReplaceAll(fields[1], `\040`, " ")
		}
	}
	return ""
}
