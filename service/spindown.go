package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"go.uber.org/zap"
)

// Putting idle hard disks to sleep (CasaOS#213). The drives' own timers (hdparm -S) are not followed by many drives, so the box keeps the time itself, as hd-idle
// does: once a minute it reads how many reads and writes each disk's partitions have done (/proc/diskstats), and a disk whose partitions did nothing for its
// time gets hdparm -y. The counters of the whole disk are not used: SMART and power-mode commands move them without any data being read or written.
// SSDs and NVMe drives are never put to sleep: only the disks the kernel says rotate are listed. A disk is known by its name under /dev/disk/by-id, which stays
// the same when sdb becomes sdc after a reboot.

var (
	ErrNoHDParm        = errors.New("hdparm is not installed and could not be installed")
	ErrSpindownMinutes = errors.New("the time before a disk sleeps is one of 15, 30, 60, 120 or 180 minutes (0 for a disk that never sleeps)")
	ErrSpindownDisk    = errors.New("a disk is named by its name under /dev/disk/by-id, at most 64 of them")
)

// SpindownChoices are the times a disk may wait before it sleeps, in minutes: none under a quarter of an hour, which would wear a disk with spin-ups.
var SpindownChoices = []int{15, 30, 60, 120, 180}

// SpindownConfig is what was set: off or on, the time of every hard disk, and the disks set apart (0: this one never sleeps).
type SpindownConfig struct {
	Enabled bool           `json:"enabled"`
	Minutes int            `json:"minutes"`
	Disks   map[string]int `json:"disks,omitempty"`
}

// SpindownDisk is a hard disk as the dashboard shows it.
type SpindownDisk struct {
	ID     string `json:"id"`     // its name under /dev/disk/by-id
	Device string `json:"device"` // sda, which may change at the next boot
	Model  string `json:"model"`
	Size   uint64 `json:"size"`
	// Minutes is the time that applies to it (0: never), Own whether it was set for this disk rather than for all of them.
	Minutes int  `json:"minutes"`
	Own     bool `json:"own"`
	// State is what the disk answers now: active, standby or unknown.
	State      string     `json:"state"`
	SleptAt    *time.Time `json:"slept_at,omitempty"`
	WokeAt     *time.Time `json:"woke_at,omitempty"`
	Error      string     `json:"error,omitempty"`
	partitions []string
}

// SpindownState is what GET answers.
type SpindownState struct {
	Config    SpindownConfig `json:"config"`
	Choices   []int          `json:"choices"`
	Disks     []SpindownDisk `json:"disks"`
	HDParm    bool           `json:"hdparm"`
	Conflicts []string       `json:"conflicts,omitempty"`
}

// what the loop keeps of each disk between two minutes
type spindownTrack struct {
	count   uint64
	last    time.Time // the last time its partitions were seen working
	asleep  bool
	sleptAt time.Time
	wokeAt  time.Time
	err     string
}

// Seams for the tests.
var (
	spindownDir       = func() string { return config.AppInfo.DBPath }
	spindownSys       = "/sys"
	spindownByID      = "/dev/disk/by-id"
	spindownEtc       = "/etc"
	spindownDiskstats = func() (string, error) { b, err := os.ReadFile("/proc/diskstats"); return string(b), err }
	hasHDParm         = func() bool { _, err := exec.LookPath("hdparm"); return err == nil }
	spindownHDParm    = func(args ...string) (string, error) {
		// a dying disk or a stuck USB bridge can hold hdparm for ever, and it runs under spindownMu
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "hdparm", args...).CombinedOutput()
		return string(out), err
	}
	// spindownBusy: SnapRAID reads every disk while it works; no disk is put to sleep under it.
	spindownBusy = func() bool { snapraidMu.Lock(); defer snapraidMu.Unlock(); return snapraidJob != nil }
)

var (
	spindownMu      sync.Mutex // the file and the tracks
	spindownTracks  = map[string]*spindownTrack{}
	spindownIDChars = regexp.MustCompile(`^[^/\x00-\x1f]{1,200}$`)
)

func spindownPath() string { return filepath.Join(spindownDir(), "spindown.json") }

func loadSpindown() SpindownConfig {
	cfg := SpindownConfig{Minutes: 60}
	if data, err := os.ReadFile(spindownPath()); err == nil {
		_ = json.Unmarshal(data, &cfg)
	}
	// a file edited by hand keeps no time the dashboard would refuse
	if !spindownChoice(cfg.Minutes) {
		cfg.Minutes = 60
	}
	for id, m := range cfg.Disks {
		if m != 0 && !spindownChoice(m) {
			delete(cfg.Disks, id)
		}
	}
	return cfg
}

func saveSpindown(cfg SpindownConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(spindownDir(), 0o755); err != nil {
		return err
	}
	tmp := spindownPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, spindownPath())
}

func spindownChoice(minutes int) bool {
	for _, c := range SpindownChoices {
		if c == minutes {
			return true
		}
	}
	return false
}

// spindownDisks lists the disks that rotate, each with its by-id name and its partitions. A disk without a by-id name cannot be told apart after a reboot and
// is left out.
func spindownDisks() []SpindownDisk {
	ids := map[string]string{} // sda: its by-id name
	entries, _ := os.ReadDir(spindownByID)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	// the ata- and scsi- names say the model and the serial, wwn- only a number: the first ones are taken when a disk has both
	sort.Slice(names, func(i, j int) bool {
		wi, wj := strings.HasPrefix(names[i], "wwn-"), strings.HasPrefix(names[j], "wwn-")
		if wi != wj {
			return !wi
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		// lvm-pv-uuid- and the like name what is on the disk, and change when it is made again
		if strings.Contains(name, "-part") || !(strings.HasPrefix(name, "ata-") || strings.HasPrefix(name, "scsi-") || strings.HasPrefix(name, "usb-") || strings.HasPrefix(name, "wwn-")) {
			continue
		}
		target, err := filepath.EvalSymlinks(filepath.Join(spindownByID, name))
		if err != nil {
			continue
		}
		dev := filepath.Base(target)
		if _, ok := ids[dev]; !ok {
			ids[dev] = name
		}
	}
	block, _ := os.ReadDir(filepath.Join(spindownSys, "block"))
	var disks []SpindownDisk
	for _, b := range block {
		dev := b.Name()
		// card readers and USB sticks say they rotate too: what the kernel calls removable is left out
		if !strings.HasPrefix(dev, "sd") || readSys(filepath.Join(spindownSys, "block", dev, "queue"), "rotational") != "1" || ids[dev] == "" ||
			readSys(filepath.Join(spindownSys, "block", dev), "removable") == "1" {
			continue
		}
		d := SpindownDisk{ID: ids[dev], Device: dev, Model: readSys(filepath.Join(spindownSys, "block", dev, "device"), "model"), State: "unknown"}
		if sectors, err := strconv.ParseUint(readSys(filepath.Join(spindownSys, "block", dev), "size"), 10, 64); err == nil {
			d.Size = sectors * 512
		}
		// a disk held whole (an md member or an LVM volume on the disk itself) works on its own node, whatever old partitions it shows: it is counted whole
		if holders, _ := os.ReadDir(filepath.Join(spindownSys, "block", dev, "holders")); len(holders) == 0 {
			parts, _ := os.ReadDir(filepath.Join(spindownSys, "block", dev))
			for _, p := range parts {
				if strings.HasPrefix(p.Name(), dev) {
					d.partitions = append(d.partitions, p.Name())
				}
			}
		}
		disks = append(disks, d)
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Device < disks[j].Device })
	return disks
}

// spindownCounts reads, for each block device of /proc/diskstats, its reads and writes completed.
func spindownCounts(text string) map[string]uint64 {
	counts := map[string]uint64{}
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		reads, err1 := strconv.ParseUint(f[3], 10, 64)
		writes, err2 := strconv.ParseUint(f[7], 10, 64)
		if err1 == nil && err2 == nil {
			counts[f[2]] = reads + writes
		}
	}
	return counts
}

// activity is what a disk's partitions did; a disk counted whole (no partition, or held whole) has only its own counters, which our own hdparm calls may move:
// spindownRecount takes them again after each.
func (d SpindownDisk) activity(counts map[string]uint64) uint64 {
	if len(d.partitions) == 0 {
		return counts[d.Device]
	}
	var n uint64
	for _, p := range d.partitions {
		n += counts[p]
	}
	return n
}

func (cfg SpindownConfig) minutesOf(id string) (int, bool) {
	if m, ok := cfg.Disks[id]; ok {
		return m, true
	}
	return cfg.Minutes, false
}

// RunSpindown is the minute of the loop: each disk that did nothing for its time is put to sleep.
func RunSpindown(now time.Time) {
	spindownMu.Lock()
	defer spindownMu.Unlock()
	cfg := loadSpindown()
	if !cfg.Enabled || !hasHDParm() {
		spindownTracks = map[string]*spindownTrack{}
		return
	}
	text, err := spindownDiskstats()
	if err != nil {
		logger.Error("error when reading the disks' activity", zap.Error(err))
		return
	}
	counts := spindownCounts(text)
	busy := spindownBusy()
	for _, d := range spindownDisks() {
		t := spindownTracks[d.ID]
		count := d.activity(counts)
		if t == nil {
			spindownTracks[d.ID] = &spindownTrack{count: count, last: now}
			continue
		}
		if count != t.count {
			if t.asleep {
				t.asleep, t.wokeAt = false, now
			}
			t.count, t.last = count, now
			continue
		}
		minutes, _ := cfg.minutesOf(d.ID)
		if busy {
			t.last = now
			continue
		}
		if minutes <= 0 || now.Sub(t.last) < time.Duration(minutes)*time.Minute {
			continue
		}
		// asleep as far as the counters know: something that moves none of them (a SMART read without -n standby) may have woken it
		if t.asleep {
			state := spindownPowerState(d.Device)
			spindownRecount(d, t)
			if state != "active" {
				t.last = now
				continue
			}
			t.asleep, t.wokeAt = false, now
		}
		out, err := spindownHDParm("-y", "/dev/"+d.Device)
		spindownRecount(d, t)
		if err != nil {
			t.err = strings.TrimSpace(out)
			if t.err == "" {
				t.err = err.Error()
			}
			t.last = now // tried again after another wait, not every minute
			logger.Error("error when putting a disk to sleep", zap.String("disk", d.ID), zap.String("output", t.err))
			continue
		}
		t.asleep, t.sleptAt, t.last, t.err = true, now, now, ""
		logger.Info("disk put to sleep", zap.String("disk", d.ID), zap.Int("minutes", minutes))
	}
}

// SpindownQuiet runs read, SMART reads of the disks, out of the disk sleep's sight: a disk counted
// whole would see its counters move and its idle time start again, and a read every quarter hour
// would keep it from ever sleeping. The minute's loop waits meanwhile; then every disk counted whole
// has its counters taken again.
func SpindownQuiet(read func()) {
	spindownMu.Lock()
	defer spindownMu.Unlock()
	if len(spindownTracks) == 0 { // disk sleep off
		read()
		return
	}
	disks := spindownDisks()
	// what a disk counted whole did since the last minute is activity, as the minute would have seen it:
	// the recount after the read must not take it for the read's
	if text, err := spindownDiskstats(); err == nil {
		counts, now := spindownCounts(text), time.Now()
		for _, d := range disks {
			if t := spindownTracks[d.ID]; t != nil && len(d.partitions) == 0 && d.activity(counts) != t.count {
				t.count, t.last = d.activity(counts), now
				if t.asleep {
					t.asleep, t.wokeAt = false, now
				}
			}
		}
	}
	read()
	for _, d := range disks {
		spindownRecount(d, spindownTracks[d.ID])
	}
}

// spindownRecount takes the counters of a disk counted whole again, after one of our own hdparm calls that may have moved them.
func spindownRecount(d SpindownDisk, t *spindownTrack) {
	if len(d.partitions) > 0 || t == nil {
		return
	}
	if text, err := spindownDiskstats(); err == nil {
		t.count = d.activity(spindownCounts(text))
	}
}

// spindownPowerState asks the disk how it is (hdparm -C asks without waking it).
func spindownPowerState(device string) string {
	out, err := spindownHDParm("-C", "/dev/"+device)
	if err != nil {
		return "unknown"
	}
	switch {
	case strings.Contains(out, "standby"), strings.Contains(out, "sleeping"):
		return "standby"
	case strings.Contains(out, "active"), strings.Contains(out, "idle"):
		return "active"
	}
	return "unknown"
}

// spindownConflicts are other tools of the box that put disks to sleep too: two of them at once make it hard to tell which one does what.
func spindownConflicts() []string {
	var found []string
	if data, err := os.ReadFile(filepath.Join(spindownEtc, "default", "hd-idle")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "START_HD_IDLE=true") {
				found = append(found, "hd-idle")
				break
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(spindownEtc, "hdparm.conf")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "#") && strings.HasPrefix(line, "spindown_time") {
				found = append(found, "hdparm.conf")
				break
			}
		}
	}
	return found
}

// SpindownStatus is how things stand.
func SpindownStatus() SpindownState {
	spindownMu.Lock()
	defer spindownMu.Unlock()
	cfg := loadSpindown()
	state := SpindownState{Config: cfg, Choices: SpindownChoices, HDParm: hasHDParm(), Conflicts: spindownConflicts(), Disks: []SpindownDisk{}}
	for _, d := range spindownDisks() {
		d.Minutes, d.Own = cfg.minutesOf(d.ID)
		t := spindownTracks[d.ID]
		if state.HDParm {
			d.State = spindownPowerState(d.Device)
			spindownRecount(d, t)
		}
		if t != nil {
			if !t.sleptAt.IsZero() {
				at := t.sleptAt
				d.SleptAt = &at
			}
			if !t.wokeAt.IsZero() {
				at := t.wokeAt
				d.WokeAt = &at
			}
			d.Error = t.err
		}
		state.Disks = append(state.Disks, d)
	}
	return state
}

// SetSpindown keeps what was set. Turning it on installs hdparm when the box lacks it.
func SetSpindown(cfg SpindownConfig) (SpindownState, error) {
	if !spindownChoice(cfg.Minutes) {
		return SpindownState{}, ErrSpindownMinutes
	}
	if len(cfg.Disks) > 64 {
		return SpindownState{}, ErrSpindownDisk
	}
	for id, m := range cfg.Disks {
		if !spindownIDChars.MatchString(id) || id == "." || id == ".." {
			return SpindownState{}, fmt.Errorf("%w: %q", ErrSpindownDisk, id)
		}
		if m != 0 && !spindownChoice(m) {
			return SpindownState{}, ErrSpindownMinutes
		}
	}
	if cfg.Enabled && !hasHDParm() {
		if err := raidInstall("hdparm"); err != nil || !hasHDParm() {
			return SpindownState{}, fmt.Errorf("%w: %v", ErrNoHDParm, err)
		}
	}
	spindownMu.Lock()
	err := saveSpindown(cfg)
	spindownMu.Unlock()
	if err != nil {
		return SpindownState{}, err
	}
	return SpindownStatus(), nil
}
