package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
)

// spindownBox is a box with these disks: sda a hard disk with two partitions (and both an ata- and a wwn- name), sdb an SSD, sdc a hard disk with none,
// sdd a hard disk with only an lvm-pv name, sde a card reader that says it rotates. hdparm is a fake that keeps what it was asked and the power of each
// disk; like the kernel, it counts its own commands on the whole disk.
type spindownBox struct {
	stats  map[string][2]uint64 // device: reads, writes
	ran    []string
	fail   bool
	power  map[string]string // device: what hdparm -C says
	busy   bool
	hdparm bool
}

func newSpindownBox(t *testing.T) *spindownBox {
	t.Helper()
	logger.LogInitConsoleOnly()
	root := t.TempDir()
	sys, byID, etc, db := filepath.Join(root, "sys"), filepath.Join(root, "by-id"), filepath.Join(root, "etc"), filepath.Join(root, "db")
	for dev, rotational := range map[string]string{"sda": "1", "sdb": "0", "sdc": "1", "sdd": "1", "sde": "1"} {
		write(t, filepath.Join(sys, "block", dev, "queue", "rotational"), rotational)
		write(t, filepath.Join(sys, "block", dev, "device", "model"), "MODEL "+dev)
		write(t, filepath.Join(sys, "block", dev, "size"), "7814037168")
		write(t, filepath.Join(root, "dev", dev), "")
	}
	for _, p := range []string{"sda1", "sda2"} {
		write(t, filepath.Join(sys, "block", "sda", p, "size"), "1")
		write(t, filepath.Join(root, "dev", p), "")
	}
	write(t, filepath.Join(sys, "block", "loop0", "queue", "rotational"), "1")
	write(t, filepath.Join(sys, "block", "sde", "removable"), "1")
	if err := os.MkdirAll(byID, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, dev := range map[string]string{
		"wwn-0x5000c500a3d1d419": "sda", "ata-WDC_WD40EFZZ_A": "sda", "ata-WDC_WD40EFZZ_A-part1": "sda1",
		"ata-Samsung_SSD_850": "sdb", "ata-WDC_WD40EFZZ_C": "sdc", "usb-Generic_Card_Reader": "sde", "lvm-pv-uuid-abc": "sdd",
	} {
		if err := os.Symlink(filepath.Join(root, "dev", dev), filepath.Join(byID, name)); err != nil {
			t.Fatal(err)
		}
	}
	box := &spindownBox{stats: map[string][2]uint64{"sda": {10, 10}, "sda1": {5, 5}, "sda2": {1, 1}, "sdb": {9, 9}, "sdc": {3, 3}}, power: map[string]string{}, hdparm: true}
	savedDir, savedSys, savedByID, savedEtc, savedStats, savedHas, savedHDParm, savedBusy, savedInstall := spindownDir, spindownSys, spindownByID, spindownEtc, spindownDiskstats, hasHDParm, spindownHDParm, spindownBusy, raidInstall
	spindownDir = func() string { return db }
	spindownSys, spindownByID, spindownEtc = sys, byID, etc
	spindownDiskstats = func() (string, error) {
		var b strings.Builder
		for dev, s := range box.stats {
			fmt.Fprintf(&b, "   8       0 %s %d 0 0 0 %d 0 0 0 0 0 0 0 0 0 0 0 0\n", dev, s[0], s[1])
		}
		return b.String(), nil
	}
	hasHDParm = func() bool { return box.hdparm }
	spindownHDParm = func(args ...string) (string, error) {
		box.ran = append(box.ran, strings.Join(args, " "))
		dev := filepath.Base(args[1])
		s := box.stats[dev]
		box.stats[dev] = [2]uint64{s[0], s[1] + 1}
		if args[0] == "-C" {
			state := box.power[dev]
			if state == "" {
				state = "active/idle"
			}
			return "\n" + args[1] + ":\n drive state is:  " + state + "\n", nil
		}
		if box.fail {
			return "SG_IO: bad/missing sense data", errors.New("exit status 1")
		}
		box.power[dev] = "standby"
		return "", nil
	}
	spindownBusy = func() bool { return box.busy }
	spindownTracks = map[string]*spindownTrack{}
	t.Cleanup(func() {
		spindownDir, spindownSys, spindownByID, spindownEtc, spindownDiskstats, hasHDParm, spindownHDParm, spindownBusy, raidInstall = savedDir, savedSys, savedByID, savedEtc, savedStats, savedHas, savedHDParm, savedBusy, savedInstall
		spindownTracks = map[string]*spindownTrack{}
	})
	return box
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (b *spindownBox) sleeps() []string {
	var out []string
	for _, r := range b.ran {
		if strings.HasPrefix(r, "-y ") {
			out = append(out, r)
		}
	}
	return out
}

func TestOnlyTheHardDisksWithAStableNameAreListed(t *testing.T) {
	newSpindownBox(t)
	disks := spindownDisks()
	var got []string
	for _, d := range disks {
		got = append(got, d.Device+"="+d.ID+fmt.Sprint(d.partitions))
	}
	if strings.Join(got, " ") != "sda=ata-WDC_WD40EFZZ_A[sda1 sda2] sdc=ata-WDC_WD40EFZZ_C[]" {
		t.Fatalf("%v", got)
	}
	if disks[0].Size != 7814037168*512 || disks[0].Model != "MODEL sda" {
		t.Fatalf("%+v", disks[0])
	}
}

func TestADiskThatDidNothingForItsTimeIsPutToSleepOnce(t *testing.T) {
	box := newSpindownBox(t)
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	RunSpindown(start) // the first look only counts
	RunSpindown(start.Add(14 * time.Minute))
	if len(box.sleeps()) != 0 {
		t.Fatalf("slept too early: %v", box.ran)
	}
	// SMART and the power-mode questions move the counters of the whole disk, not its partitions: that is no activity
	box.stats["sda"] = [2]uint64{50, 80}
	RunSpindown(start.Add(15 * time.Minute))
	if got := strings.Join(box.sleeps(), ","); got != "-y /dev/sda,-y /dev/sdc" {
		t.Fatalf("%s", got)
	}
	RunSpindown(start.Add(40 * time.Minute))
	if len(box.sleeps()) != 2 {
		t.Fatalf("put to sleep again while asleep: %v", box.ran)
	}
	// sdc is counted whole: our own -y and -C moved its counters, which is not taken for a wake
	if state := SpindownStatus(); state.Disks[1].WokeAt != nil {
		t.Fatalf("sdc taken for woken by our own commands: %+v", state.Disks[1])
	}

	// something reads sda1: it is awake, and sleeps again 15 minutes after it stops
	box.stats["sda1"] = [2]uint64{6, 5}
	RunSpindown(start.Add(41 * time.Minute))
	state := SpindownStatus()
	if state.Disks[0].WokeAt == nil || state.Disks[0].SleptAt == nil {
		t.Fatalf("%+v", state.Disks[0])
	}
	RunSpindown(start.Add(55 * time.Minute))
	if len(box.sleeps()) != 2 {
		t.Fatalf("%v", box.ran)
	}
	RunSpindown(start.Add(56 * time.Minute))
	if got := box.sleeps(); len(got) != 3 || got[2] != "-y /dev/sda" {
		t.Fatalf("%v", got)
	}
}

func TestADiskSetApartKeepsItsOwnTime(t *testing.T) {
	box := newSpindownBox(t)
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15, Disks: map[string]int{"ata-WDC_WD40EFZZ_A": 0, "ata-WDC_WD40EFZZ_C": 60}}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	RunSpindown(start)
	RunSpindown(start.Add(59 * time.Minute))
	if len(box.sleeps()) != 0 {
		t.Fatalf("%v", box.ran)
	}
	RunSpindown(start.Add(60 * time.Minute))
	if got := strings.Join(box.sleeps(), ","); got != "-y /dev/sdc" {
		t.Fatalf("%s", got)
	}
	state := SpindownStatus()
	if state.Disks[0].Minutes != 0 || !state.Disks[0].Own || state.Disks[1].Minutes != 60 {
		t.Fatalf("%+v", state.Disks)
	}
}

func TestNothingSleepsWhenItIsOffOrWhileSnapRAIDWorks(t *testing.T) {
	box := newSpindownBox(t)
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	RunSpindown(start)
	RunSpindown(start.Add(time.Hour))
	if len(box.ran) != 0 {
		t.Fatalf("off, but ran %v", box.ran)
	}

	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15}); err != nil {
		t.Fatal(err)
	}
	RunSpindown(start)
	box.busy = true
	RunSpindown(start.Add(20 * time.Minute))
	if len(box.sleeps()) != 0 {
		t.Fatalf("slept under SnapRAID: %v", box.ran)
	}
	// the wait starts again when SnapRAID is done
	box.busy = false
	RunSpindown(start.Add(34 * time.Minute))
	if len(box.sleeps()) != 0 {
		t.Fatalf("%v", box.ran)
	}
	RunSpindown(start.Add(35 * time.Minute))
	if len(box.sleeps()) != 2 {
		t.Fatalf("%v", box.ran)
	}
}

func TestADiskThatRefusesToSleepIsTriedAgainAfterAnotherWait(t *testing.T) {
	box := newSpindownBox(t)
	box.fail = true
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15, Disks: map[string]int{"ata-WDC_WD40EFZZ_C": 0}}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	RunSpindown(start)
	RunSpindown(start.Add(15 * time.Minute))
	RunSpindown(start.Add(16 * time.Minute))
	if len(box.sleeps()) != 1 {
		t.Fatalf("%v", box.ran)
	}
	if got := SpindownStatus().Disks[0].Error; !strings.Contains(got, "SG_IO") {
		t.Fatalf("error %q", got)
	}
	RunSpindown(start.Add(30 * time.Minute))
	if len(box.sleeps()) != 2 {
		t.Fatalf("%v", box.ran)
	}
}

func TestTheStateIsAskedOfEachDisk(t *testing.T) {
	box := newSpindownBox(t)
	box.power["sda"] = "standby"
	state := SpindownStatus()
	if !state.HDParm || state.Disks[0].State != "standby" || state.Config.Minutes != 60 || state.Config.Enabled {
		t.Fatalf("%+v", state)
	}
	if got := SpindownStatus().Disks[1].State; got != "active" {
		t.Fatalf("%s", got)
	}
	box.hdparm = false
	if got := SpindownStatus().Disks[0].State; got != "unknown" {
		t.Fatalf("without hdparm: %s", got)
	}
}

func TestWhatIsSetIsChecked(t *testing.T) {
	box := newSpindownBox(t)
	for name, cfg := range map[string]SpindownConfig{
		"no time":        {Enabled: true},
		"too short":      {Enabled: true, Minutes: 5},
		"disk too short": {Enabled: true, Minutes: 60, Disks: map[string]int{"ata-X": 1}},
		"bad name":       {Enabled: true, Minutes: 60, Disks: map[string]int{"../x": 30}},
		"dot dot":        {Enabled: true, Minutes: 60, Disks: map[string]int{"..": 30}},
	} {
		if _, err := SetSpindown(cfg); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	// turned on without hdparm, it is installed
	box.hdparm = false
	var installed string
	raidInstall = func(pkg string) error { installed = pkg; box.hdparm = true; return nil }
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 30}); err != nil || installed != "hdparm" {
		t.Fatalf("%v %q", err, installed)
	}
	box.hdparm = false
	raidInstall = func(string) error { return errors.New("no network") }
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 30}); !errors.Is(err, ErrNoHDParm) {
		t.Fatalf("%v", err)
	}
	// turned off, nothing is needed
	if _, err := SetSpindown(SpindownConfig{Minutes: 30}); err != nil {
		t.Fatal(err)
	}
}

func TestOtherToolsThatPutDisksToSleepAreTold(t *testing.T) {
	newSpindownBox(t)
	if got := SpindownStatus().Conflicts; len(got) != 0 {
		t.Fatalf("%v", got)
	}
	write(t, filepath.Join(spindownEtc, "default", "hd-idle"), "START_HD_IDLE=true\nHD_IDLE_OPTS=\"-i 600\"\n")
	write(t, filepath.Join(spindownEtc, "hdparm.conf"), "#spindown_time = 24\n/dev/sda {\n  spindown_time = 120\n}\n")
	if got := strings.Join(SpindownStatus().Conflicts, ","); got != "hd-idle,hdparm.conf" {
		t.Fatalf("%s", got)
	}
}

// A disk woken by something that moves none of its counters (a SMART read without -n standby) is put to sleep again after its time.
func TestADiskWokenWithoutAnyReadIsPutToSleepAgain(t *testing.T) {
	box := newSpindownBox(t)
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15, Disks: map[string]int{"ata-WDC_WD40EFZZ_C": 0}}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	RunSpindown(start)
	RunSpindown(start.Add(15 * time.Minute))
	// still asleep after another wait: only asked, not sent again
	RunSpindown(start.Add(30 * time.Minute))
	if len(box.sleeps()) != 1 {
		t.Fatalf("%v", box.ran)
	}
	box.power["sda"] = "active/idle"
	RunSpindown(start.Add(45 * time.Minute))
	if len(box.sleeps()) != 2 {
		t.Fatalf("not put to sleep again: %v", box.ran)
	}
}

// An md member or LVM volume on the whole disk works on its own node, whatever old partitions it shows: it is counted whole.
func TestADiskHeldWholeIsCountedWhole(t *testing.T) {
	box := newSpindownBox(t)
	write(t, filepath.Join(spindownSys, "block", "sda", "holders", "md0", "x"), "")
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15, Disks: map[string]int{"ata-WDC_WD40EFZZ_C": 0}}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	RunSpindown(start)
	box.stats["sda"] = [2]uint64{500, 900} // the array reads and writes sda itself
	RunSpindown(start.Add(15 * time.Minute))
	if len(box.sleeps()) != 0 {
		t.Fatalf("a working array member was put to sleep: %v", box.ran)
	}
}

func TestAFileEditedByHandKeepsNoTimeTheDashboardRefuses(t *testing.T) {
	newSpindownBox(t)
	write(t, spindownPath(), `{"enabled": true, "minutes": 1, "disks": {"ata-WDC_WD40EFZZ_A": 2, "ata-WDC_WD40EFZZ_C": 0}}`)
	cfg := loadSpindown()
	if cfg.Minutes != 60 || len(cfg.Disks) != 1 || cfg.Disks["ata-WDC_WD40EFZZ_C"] != 0 {
		t.Fatalf("%+v", cfg)
	}
}

func TestDiskstatsIsRead(t *testing.T) {
	counts := spindownCounts("   8       0 sda 100 0 0 0 7 0 0 0 0 0 0\n   8       1 sda1 3 0 0 0 4 0 0 0 0 0 0\nshort line\n")
	if counts["sda"] != 107 || counts["sda1"] != 7 || len(counts) != 2 {
		t.Fatalf("%v", counts)
	}
}

func TestASMARTReadOfTheAlertsLeavesADiskCountedWholeIdle(t *testing.T) {
	box := newSpindownBox(t)
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 60}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	RunSpindown(start)
	// sdc has no partition: the SMART read moves the counters the disk sleep follows
	for minute := 30; minute <= 90; minute += 30 {
		SpindownQuiet(func() {
			s := box.stats["sdc"]
			box.stats["sdc"] = [2]uint64{s[0] + 3, s[1]}
		})
		RunSpindown(start.Add(time.Duration(minute) * time.Minute))
	}
	if got := strings.Join(box.sleeps(), ","); !strings.Contains(got, "-y /dev/sdc") {
		t.Fatalf("sdc never slept: the reads were taken for activity (%v)", box.ran)
	}
}

func TestTheQuietSectionTakesAgainEveryDiskCountedWhole(t *testing.T) {
	box := newSpindownBox(t)
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	RunSpindown(start)
	// the health route reads every disk in one section: sdc (whole) and sda (partitions)
	SpindownQuiet(func() {
		for _, dev := range []string{"sda", "sdc"} {
			s := box.stats[dev]
			box.stats[dev] = [2]uint64{s[0] + 3, s[1]}
		}
	})
	RunSpindown(start.Add(15 * time.Minute))
	if got := strings.Join(box.sleeps(), ","); got != "-y /dev/sda,-y /dev/sdc" {
		t.Fatalf("%s", got)
	}
}

func TestWhatADiskCountedWholeDidBeforeTheQuietSectionIsStillActivity(t *testing.T) {
	box := newSpindownBox(t)
	if _, err := SetSpindown(SpindownConfig{Enabled: true, Minutes: 15}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	RunSpindown(start)
	s := box.stats["sdc"]
	box.stats["sdc"] = [2]uint64{s[0], s[1] + 40} // written to just before the health route runs
	SpindownQuiet(func() {})
	RunSpindown(start.Add(15 * time.Minute))
	if got := strings.Join(box.sleeps(), ","); got != "-y /dev/sda" {
		t.Fatalf("sdc put to sleep right after it was written to: %s", got)
	}
}
