package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
)

const snapraidDiffOutput = `Loading state from /x/snapraid.content...
Comparing...
add a.bin
remove b.txt

       2 equal
       1 added
      %d removed
       0 updated
       0 moved
       0 copied
       0 restored
There are differences!
`

// snapraidBox puts a box where /mnt/d1, /mnt/d2 and /mnt/p1 are three mounts, and snapraid is a fake that answers by the subcommand it is given. It gives back
// what was run and what the dashboard was told.
type snapraidBox struct {
	ran     [][]string
	told    []string
	outputs map[string]string
	codes   map[string]int
	mounts  map[string]string
	now     time.Time
	pools   [][]string
}

func newSnapRAIDBox(t *testing.T) *snapraidBox {
	t.Helper()
	logger.LogInitConsoleOnly()
	box := &snapraidBox{
		outputs: map[string]string{},
		codes:   map[string]int{},
		mounts:  map[string]string{"/mnt/d1": "8:1", "/mnt/d2": "8:17", "/mnt/p1": "8:33", "/mnt/p2": "8:49"},
		now:     time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
	}
	savedDir, savedHas, savedMounts, savedUsage, savedExec, savedNotify, savedNow, savedPools := snapraidDir, hasSnapRAID, snapraidMounts, snapraidUsage, snapraidExec, snapraidNotify, snapraidNow, snapraidPools
	snapraidPools = func() [][]string { return box.pools }
	snapraidNow = func() time.Time { return box.now }
	dir := t.TempDir()
	snapraidDir = func() string { return dir }
	hasSnapRAID = func() bool { return true }
	snapraidMounts = func() (map[string]string, error) { return box.mounts, nil }
	snapraidUsage = func(path string) (uint64, uint64, uint64, error) {
		if strings.HasPrefix(path, "/mnt/p") {
			return 100, 90, 10, nil
		}
		return 100, 50, 50, nil
	}
	snapraidExec = func(ctx context.Context, args []string, line func(string)) (int, error) {
		box.ran = append(box.ran, args)
		for _, a := range args {
			switch a {
			case "diff", "sync", "scrub", "fix":
				for _, l := range strings.Split(box.outputs[a], "\n") {
					line(l)
				}
				return box.codes[a], nil
			}
		}
		return 0, nil
	}
	snapraidNotify = func(action string, result SnapRAIDResult) {
		box.told = append(box.told, action+":"+map[bool]string{true: "ok", false: "no"}[result.OK])
	}
	snapraidJob, snapraidStop = nil, nil
	t.Cleanup(func() {
		snapraidDir, hasSnapRAID, snapraidMounts, snapraidUsage, snapraidExec, snapraidNotify, snapraidNow, snapraidPools = savedDir, savedHas, savedMounts, savedUsage, savedExec, savedNotify, savedNow, savedPools
		snapraidJob, snapraidStop = nil, nil
	})
	return box
}

func (b *snapraidBox) subcommands() []string {
	var out []string
	for _, args := range b.ran {
		for _, a := range args {
			if a == "diff" || a == "sync" || a == "scrub" || a == "fix" {
				out = append(out, a)
			}
		}
	}
	return out
}

func setUpSnapRAID(t *testing.T) SnapRAIDConfig {
	t.Helper()
	cfg, err := SetSnapRAID([]string{"/mnt/d1", "/mnt/d2"}, []string{"/mnt/p1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestTheConfigurationIsWrittenForSnapRAID(t *testing.T) {
	newSnapRAIDBox(t)
	cfg, err := SetSnapRAID([]string{"/mnt/d1", "/mnt/d2"}, []string{"/mnt/p1", "/mnt/p2"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRemoved != 40 || cfg.Hour != 3 {
		t.Fatalf("defaults: %+v", cfg)
	}
	conf, err := os.ReadFile(snapraidConfPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"parity /mnt/p1/snapraid.parity\n", "2-parity /mnt/p2/snapraid.parity\n",
		"content " + filepath.Join(snapraidDir(), "snapraid.content") + "\n", "content /mnt/p1/snapraid.content\n", "content /mnt/p2/snapraid.content\n",
		"data d1 /mnt/d1/\n", "data d2 /mnt/d2/\n",
	} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("missing %q in\n%s", want, conf)
		}
	}
}

func TestADiskKeepsItsNameWhenTheOthersChange(t *testing.T) {
	box := newSnapRAIDBox(t)
	box.mounts["/mnt/d3"] = "8:65"
	first, _ := SetSnapRAID([]string{"/mnt/d1", "/mnt/d2"}, []string{"/mnt/p1"}, nil, nil)
	// d2 leaves and d3 arrives: d3 does not take the name d2 had
	second, err := SetSnapRAID([]string{"/mnt/d1", "/mnt/d3"}, []string{"/mnt/p1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Data[0].Name != "d1" || second.Data[0].Name != "d1" || second.Data[1].Name != "d3" {
		t.Fatalf("first %+v second %+v", first.Data, second.Data)
	}
}

func TestDisksThatCannotBeProtectedAreRefused(t *testing.T) {
	box := newSnapRAIDBox(t)
	box.mounts["/mnt/d3"] = "8:1" // the same device as d1
	for name, c := range map[string]struct {
		data, parity []string
		want         error
	}{
		"no parity":        {[]string{"/mnt/d1"}, nil, ErrSnapRAIDParity},
		"three parity":     {[]string{"/mnt/d1"}, []string{"/mnt/p1", "/mnt/p2", "/mnt/d2"}, ErrSnapRAIDParity},
		"no data":          {nil, []string{"/mnt/p1"}, ErrSnapRAIDData},
		"a folder":         {[]string{"/mnt/d1", "/home/gary/docs"}, []string{"/mnt/p1"}, ErrSnapRAIDNotMounted},
		"the same device":  {[]string{"/mnt/d1", "/mnt/d3"}, []string{"/mnt/p1"}, ErrSnapRAIDSameDisk},
		"data as parity":   {[]string{"/mnt/d1"}, []string{"/mnt/d1"}, ErrSnapRAIDSameDisk},
		"a path with dots": {[]string{"/mnt/d1/../d1", "/mnt/d1"}, []string{"/mnt/p1"}, ErrSnapRAIDSameDisk},
	} {
		if _, err := SetSnapRAID(c.data, c.parity, nil, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if _, err := os.Stat(snapraidStatePath()); err == nil {
		t.Error("a refused setup left a setup")
	}

	// the parity disk has 90 free, the fullest data disk 150 used
	snapraidUsage = func(path string) (uint64, uint64, uint64, error) {
		if strings.HasPrefix(path, "/mnt/p") {
			return 200, 90, 110, nil
		}
		return 200, 50, 150, nil
	}
	if _, err := SetSnapRAID([]string{"/mnt/d1"}, []string{"/mnt/p1"}, nil, nil); !errors.Is(err, ErrSnapRAIDParitySize) {
		t.Errorf("a small parity disk: %v", err)
	}
}

func TestMountInfoGivesTheDeviceOfEachMountPoint(t *testing.T) {
	got := parseMountInfo("36 35 98:0 / /mnt/my\\040disk rw,noatime - ext4 /dev/sdb1 rw\n37 35 0:41 / /tmp/x rw - tmpfs tmpfs rw\nshort\n")
	if got["/mnt/my disk"] != "98:0" || got["/tmp/x"] != "0:41" || len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func TestASyncThatForgetsManyFilesIsHeldBack(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	box.outputs["diff"], box.codes["diff"] = strings.Replace(snapraidDiffOutput, "%d", "41", 1), 2

	result, err := runSnapRAIDNow("sync", SnapRAIDOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.OK || !result.Blocked || result.Diff.Removed != 41 || !strings.Contains(result.Message, "41 files were removed") {
		t.Fatalf("%+v", result)
	}
	if got := box.subcommands(); len(got) != 1 || got[0] != "diff" {
		t.Fatalf("a held back sync ran %v", got)
	}
	if last := SnapRAIDStatus().Last["sync"]; !last.Blocked {
		t.Fatalf("the reason was not kept: %+v", last)
	}

	// said to go on, it goes on
	result, err = runSnapRAIDNow("sync", SnapRAIDOptions{Force: true})
	if err != nil || !result.OK {
		t.Fatalf("%+v %v", result, err)
	}
	if got := strings.Join(box.subcommands(), " "); got != "diff diff sync" {
		t.Fatalf("ran %s", got)
	}
}

// CasaOS#212: sync anyway met SnapRAID's own refusal of a disk whose files are all gone, and nothing in the dashboard went past it.
func TestASyncPastAnEmptyDiskNeedsSnapRAIDsRefusalAndTheDiskTyped(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	box.outputs["diff"], box.codes["diff"] = strings.Replace(snapraidDiffOutput, "%d", "597", 1), 2

	// no refusal yet: force_empty is not taken
	if _, err := StartSnapRAID("sync", SnapRAIDOptions{ForceEmpty: true, Confirm: "d1"}); !errors.Is(err, ErrSnapRAIDEmptyConsent) {
		t.Fatalf("taken before any refusal: %v", err)
	}

	box.outputs["sync"] = "Self test...\nLoading state from /x...\nScanning...\nWARNING! All the files previously present in disk\n'd1' at dir '/mnt/d1/' are now missing\nor have been rewritten!\nThis could occur when some disks are not mounted\nin the expected directory.\nIf you want to 'sync' anyway, use 'snapraid --force-empty sync'."
	box.codes["sync"] = 1
	result, err := runSnapRAIDNow("sync", SnapRAIDOptions{Force: true})
	if err != nil || result.OK || strings.Join(result.Empty, ",") != "d1" || !strings.Contains(result.Message, "--force-empty") {
		t.Fatalf("%+v %v", result, err)
	}

	for name, opts := range map[string]SnapRAIDOptions{
		"nothing typed": {ForceEmpty: true},
		"another disk":  {ForceEmpty: true, Confirm: "d2"},
	} {
		if _, err := StartSnapRAID("sync", opts); !errors.Is(err, ErrSnapRAIDEmptyConsent) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := StartSnapRAID("scrub", SnapRAIDOptions{ForceEmpty: true, Confirm: "d1"}); !errors.Is(err, ErrSnapRAIDEmptyConsent) {
		t.Errorf("scrub took force_empty: %v", err)
	}

	box.outputs["sync"], box.codes["sync"] = "", 0
	ran := len(box.ran)
	result, err = runSnapRAIDNow("sync", SnapRAIDOptions{ForceEmpty: true, Confirm: "d1"})
	if err != nil || !result.OK || len(result.Empty) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if got := strings.Join(box.ran[len(box.ran)-1], " "); len(box.ran) != ran+2 || !strings.HasSuffix(got, "--force-empty sync") {
		t.Fatalf("ran %v", box.ran[ran:])
	}

	// once it went through, the next force_empty needs a new refusal
	if _, err := StartSnapRAID("sync", SnapRAIDOptions{ForceEmpty: true, Confirm: "d1"}); !errors.Is(err, ErrSnapRAIDEmptyConsent) {
		t.Fatalf("taken again: %v", err)
	}
}

func TestASyncOfFewRemovalsGoesOn(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	box.outputs["diff"], box.codes["diff"] = strings.Replace(snapraidDiffOutput, "%d", "40", 1), 2
	result, _ := runSnapRAIDNow("sync", SnapRAIDOptions{})
	if !result.OK || result.Blocked || strings.Join(box.subcommands(), " ") != "diff sync" {
		t.Fatalf("%+v ran %v", result, box.subcommands())
	}
	if strings.Join(box.told, ",") != "sync:ok" {
		t.Fatalf("told %v", box.told)
	}
}

func TestAFailureIsToldInSnapRAIDsWordsWithoutTheNoise(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	box.outputs["scrub"] = "Self test...\nLoading state from /x...\nScrubbing...\n8%, 0 MB\nWARNING! Unexpected file errors!\n100% completed\n     d1  0% | \n       1 file errors\n       0 io errors\nSaving state to /x...\nVerifying..."
	box.codes["scrub"] = 1
	result, _ := runSnapRAIDNow("scrub", SnapRAIDOptions{})
	if result.OK || result.Message != "Scrubbing...\nWARNING! Unexpected file errors!\n1 file errors\n0 io errors" {
		t.Fatalf("%+v", result)
	}
	if strings.Join(box.told, ",") != "scrub:no" {
		t.Fatalf("told %v", box.told)
	}
}

func TestAScrubOfAnEmptyArrayIsNoProblem(t *testing.T) {
	for _, said := range []string{"The array appears to be empty.", "The array is empty."} {
		box := newSnapRAIDBox(t)
		setUpSnapRAID(t)
		box.outputs["scrub"] = "Self test...\nLoading state from /x...\n" + said
		box.codes["scrub"] = 1
		result, _ := runSnapRAIDNow("scrub", SnapRAIDOptions{})
		if !result.OK || result.Message != "" {
			t.Fatalf("%q: %+v", said, result)
		}
		if strings.Join(box.told, ",") != "scrub:ok" {
			t.Fatalf("%q: told %v", said, box.told)
		}
	}
}

func TestAFullScrubReadsAllOfIt(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	runSnapRAIDNow("scrub", SnapRAIDOptions{Full: true})
	if last := strings.Join(box.ran[len(box.ran)-1], " "); !strings.HasSuffix(last, "scrub -p 100 -o 0") {
		t.Fatalf("%s", last)
	}
}

func TestNothingRunsWhileADiskIsNotWhereItShouldBe(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	delete(box.mounts, "/mnt/d2")
	for _, action := range []string{"diff", "sync", "scrub", "fix"} {
		_, err := StartSnapRAID(action, SnapRAIDOptions{Confirm: "all"})
		if !errors.Is(err, ErrSnapRAIDNotMounted) || !strings.Contains(err.Error(), "d2") {
			t.Errorf("%s: %v", action, err)
		}
	}
	if len(box.ran) != 0 {
		t.Fatalf("ran %v", box.ran)
	}
	if got := SnapRAIDStatus().Missing; len(got) != 1 || got[0] != "d2" {
		t.Fatalf("missing %v", got)
	}
}

func TestFixNeedsTheDiskTypedAgain(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	for name, opts := range map[string]SnapRAIDOptions{
		"nothing typed":    {Disk: "d1"},
		"another disk":     {Disk: "d1", Confirm: "d2"},
		"all not typed":    {},
		"a disk not there": {Disk: "d9", Confirm: "d9"},
	} {
		if _, err := StartSnapRAID("fix", opts); err == nil {
			t.Errorf("%s: started", name)
		}
	}
	if len(box.ran) != 0 {
		t.Fatalf("ran %v", box.ran)
	}

	result, err := runSnapRAIDNow("fix", SnapRAIDOptions{Disk: "d1", Confirm: "d1"})
	if err != nil || !result.OK {
		t.Fatalf("%+v %v", result, err)
	}
	if last := strings.Join(box.ran[len(box.ran)-1], " "); !strings.HasSuffix(last, "-d d1 fix") {
		t.Fatalf("%s", last)
	}
}

func TestOneActionAtATime(t *testing.T) {
	newSnapRAIDBox(t)
	setUpSnapRAID(t)
	started := make(chan struct{})
	release := make(chan struct{})
	snapraidExec = func(ctx context.Context, args []string, line func(string)) (int, error) {
		line("42%, 10 MB")
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return 0, nil
	}
	if _, err := StartSnapRAID("scrub", SnapRAIDOptions{}); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := StartSnapRAID("sync", SnapRAIDOptions{}); !errors.Is(err, ErrSnapRAIDBusy) {
		t.Fatalf("a second action: %v", err)
	}
	if _, err := SetSnapRAID([]string{"/mnt/d1"}, []string{"/mnt/p1"}, nil, nil); !errors.Is(err, ErrSnapRAIDBusy) {
		t.Fatalf("a change of setup at work: %v", err)
	}
	if err := ClearSnapRAID(); !errors.Is(err, ErrSnapRAIDBusy) {
		t.Fatalf("a clear at work: %v", err)
	}
	if job := SnapRAIDStatus().Job; job == nil || job.Action != "scrub" || job.Percent != 42 {
		t.Fatalf("job %+v", job)
	}

	// stopped, it ends and says so
	if !StopSnapRAID() {
		t.Fatal("nothing to stop")
	}
	deadline := time.Now().Add(5 * time.Second)
	for SnapRAIDStatus().Job != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if SnapRAIDStatus().Job != nil {
		t.Fatal("the job did not end")
	}
}

func TestTheNightlySyncRunsOnceAtItsHour(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	box.outputs["diff"], box.codes["diff"] = strings.Replace(snapraidDiffOutput, "%d", "0", 1), 2
	day := time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC) // a Tuesday

	run := func(at time.Time) {
		box.now = at
		RunSnapRAIDSchedule(at)
	}
	run(day.Add(-time.Hour)) // 2 o'clock
	if len(box.ran) != 0 {
		t.Fatalf("ran before its hour: %v", box.ran)
	}
	run(day)
	if got := strings.Join(box.subcommands(), " "); got != "diff sync" {
		t.Fatalf("ran %q", got)
	}
	run(day.Add(10 * time.Minute)) // the hour again, after a restart
	if len(box.subcommands()) != 2 {
		t.Fatalf("ran twice: %v", box.subcommands())
	}

	// a Sunday scrubs as well, once
	sunday := time.Date(2026, 11, 8, 3, 0, 0, 0, time.UTC)
	run(sunday)
	if got := strings.Join(box.subcommands(), " "); got != "diff sync diff sync scrub" {
		t.Fatalf("ran %q", got)
	}
}

func TestNoScheduleWhenTheHourIsMinusOne(t *testing.T) {
	box := newSnapRAIDBox(t)
	off := -1
	if _, err := SetSnapRAID([]string{"/mnt/d1"}, []string{"/mnt/p1"}, nil, &off); err != nil {
		t.Fatal(err)
	}
	for h := 0; h < 24; h++ {
		RunSnapRAIDSchedule(time.Date(2026, 11, 3, h, 0, 0, 0, time.UTC))
	}
	if len(box.ran) != 0 {
		t.Fatalf("ran %v", box.ran)
	}
}

func TestAScheduledSyncThatCannotStartLeavesItsReason(t *testing.T) {
	box := newSnapRAIDBox(t)
	setUpSnapRAID(t)
	delete(box.mounts, "/mnt/p1")
	box.now = time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC)
	RunSnapRAIDSchedule(box.now)
	last := SnapRAIDStatus().Last["sync"]
	if last.OK || !strings.Contains(last.Message, "not mounted") || len(box.ran) != 0 {
		t.Fatalf("%+v ran %v", last, box.ran)
	}
}

func TestClearingForgetsTheSetupAndNothingElse(t *testing.T) {
	newSnapRAIDBox(t)
	setUpSnapRAID(t)
	if err := ClearSnapRAID(); err != nil {
		t.Fatal(err)
	}
	if state := SnapRAIDStatus(); state.Configured || state.Config != nil {
		t.Fatalf("%+v", state)
	}
	if _, err := StartSnapRAID("sync", SnapRAIDOptions{}); !errors.Is(err, ErrSnapRAIDNotSet) {
		t.Fatalf("%v", err)
	}
	if err := ClearSnapRAID(); err != nil {
		t.Fatalf("clearing twice: %v", err)
	}
}

// The real binary, on four tmpfs mounts (so four devices): a sync, a disk that loses a file and gets it back, and the guard. Needs root and snapraid.
func TestTheRealSnapRAIDProtectsAndRestores(t *testing.T) {
	if _, err := exec.LookPath("snapraid"); err != nil || os.Geteuid() != 0 {
		t.Skip("needs snapraid and root (to mount tmpfs)")
	}
	root := t.TempDir()
	mount := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=40m", "tmpfs", dir).CombinedOutput(); err != nil {
			t.Skipf("no tmpfs: %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("umount", dir).Run() })
		return dir
	}
	d1, d2, p1 := mount("d1"), mount("d2"), mount("p1")
	dir := t.TempDir()
	savedDir, savedNotify := snapraidDir, snapraidNotify
	snapraidDir = func() string { return dir }
	snapraidNotify = func(string, SnapRAIDResult) {}
	t.Cleanup(func() { snapraidDir, snapraidNotify = savedDir, savedNotify })

	body := strings.Repeat("the data of the first disk ", 40000)
	if err := os.WriteFile(filepath.Join(d1, "a.txt"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d1, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d2, "c.txt"), []byte("the second disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	none := 0
	if _, err := SetSnapRAID([]string{d1, d2}, []string{p1}, &none, nil); err != nil {
		t.Fatal(err)
	}

	result, err := runSnapRAIDNow("diff", SnapRAIDOptions{})
	if err != nil || !result.OK || result.Diff.Added != 3 {
		t.Fatalf("diff: %+v %v", result, err)
	}
	if result, err = runSnapRAIDNow("sync", SnapRAIDOptions{}); err != nil || !result.OK {
		t.Fatalf("sync: %+v %v", result, err)
	}

	// two files removed, none allowed: held back
	if err := os.Remove(filepath.Join(d1, "b.txt")); err != nil {
		t.Fatal(err)
	}
	if result, _ = runSnapRAIDNow("sync", SnapRAIDOptions{}); !result.Blocked || result.Diff.Removed != 1 {
		t.Fatalf("guard: %+v", result)
	}
	if result, _ = runSnapRAIDNow("sync", SnapRAIDOptions{Force: true}); !result.OK {
		t.Fatalf("forced sync: %+v", result)
	}

	// a.txt is lost with its disk's content: fix puts it back from the parity
	if err := os.Remove(filepath.Join(d1, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if result, err = runSnapRAIDNow("fix", SnapRAIDOptions{Disk: "d1", Confirm: "d1"}); err != nil || !result.OK {
		t.Fatalf("fix: %+v %v", result, err)
	}
	got, err := os.ReadFile(filepath.Join(d1, "a.txt"))
	if err != nil || string(got) != body {
		t.Fatalf("a.txt came back as %d bytes, %v", len(got), err)
	}
	if result, err = runSnapRAIDNow("scrub", SnapRAIDOptions{Full: true}); err != nil || !result.OK {
		t.Fatalf("scrub: %+v %v", result, err)
	}
}

// A disk added to a synced array with the real snapraid: d1 keeps its name and parity, the sync takes d2, and a file of d2 comes back from the parity (CasaOS#329).
func TestTheRealSnapRAIDTakesADiskAddedLater(t *testing.T) {
	if _, err := exec.LookPath("snapraid"); err != nil || os.Geteuid() != 0 {
		t.Skip("needs snapraid and root (to mount tmpfs)")
	}
	root := t.TempDir()
	mount := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=40m", "tmpfs", dir).CombinedOutput(); err != nil {
			t.Skipf("no tmpfs: %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("umount", dir).Run() })
		return dir
	}
	d1, d2, p1 := mount("d1"), mount("d2"), mount("p1")
	dir := t.TempDir()
	savedDir, savedNotify, savedPools := snapraidDir, snapraidNotify, snapraidPools
	snapraidDir = func() string { return dir }
	snapraidNotify = func(string, SnapRAIDResult) {}
	snapraidPools = func() [][]string { return [][]string{{d1, d2}} }
	t.Cleanup(func() { snapraidDir, snapraidNotify, snapraidPools = savedDir, savedNotify, savedPools })

	first := strings.Repeat("the data of the first disk ", 40000)
	if err := os.WriteFile(filepath.Join(d1, "a.txt"), []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSnapRAID([]string{d1}, []string{p1}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if result, err := runSnapRAIDNow("sync", SnapRAIDOptions{}); err != nil || !result.OK {
		t.Fatalf("first sync: %+v %v", result, err)
	}
	second := strings.Repeat("written on the new disk ", 30000)
	if err := os.WriteFile(filepath.Join(d2, "c.txt"), []byte(second), 0o644); err != nil {
		t.Fatal(err)
	}
	if state := SnapRAIDStatus(); !reflect.DeepEqual(state.Unprotected, []string{d2}) {
		t.Fatalf("d2 not told as unprotected: %+v", state)
	}

	cfg, err := SetSnapRAID([]string{d1, d2}, []string{p1}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []SnapRAIDDisk{{"d1", d1}, {"d2", d2}}; !reflect.DeepEqual(cfg.Data, want) {
		t.Fatalf("names: %+v", cfg.Data)
	}
	if state := SnapRAIDStatus(); len(state.Unprotected) != 0 || !state.SyncNeeded {
		t.Fatalf("after extending: %+v", state)
	}
	result, err := runSnapRAIDNow("diff", SnapRAIDOptions{})
	if err != nil || !result.OK || result.Diff.Equal != 1 || result.Diff.Added != 1 || result.Diff.Removed != 0 {
		t.Fatalf("diff after extending (a.txt equal, c.txt added): %+v %v", result.Diff, err)
	}
	if result, err = runSnapRAIDNow("sync", SnapRAIDOptions{}); err != nil || !result.OK {
		t.Fatalf("sync after extending: %+v %v", result, err)
	}
	if SnapRAIDStatus().SyncNeeded {
		t.Fatal("still asks for a sync")
	}

	if err := os.Remove(filepath.Join(d2, "c.txt")); err != nil {
		t.Fatal(err)
	}
	if result, err = runSnapRAIDNow("fix", SnapRAIDOptions{Disk: "d2", Confirm: "d2"}); err != nil || !result.OK {
		t.Fatalf("fix: %+v %v", result, err)
	}
	if got, err := os.ReadFile(filepath.Join(d2, "c.txt")); err != nil || string(got) != second {
		t.Fatalf("c.txt came back as %d bytes, %v", len(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(d1, "a.txt")); err != nil || string(got) != first {
		t.Fatalf("a.txt changed: %d bytes, %v", len(got), err)
	}
}

// The real snapraid's refusal of a disk whose files are all gone is recognised, and the sync past it goes through (CasaOS#212).
func TestTheRealSnapRAIDRefusesAnEmptiedDiskUntilForceEmpty(t *testing.T) {
	if _, err := exec.LookPath("snapraid"); err != nil || os.Geteuid() != 0 {
		t.Skip("needs snapraid and root (to mount tmpfs)")
	}
	root := t.TempDir()
	mount := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=40m", "tmpfs", dir).CombinedOutput(); err != nil {
			t.Skipf("no tmpfs: %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("umount", dir).Run() })
		return dir
	}
	d1, d2, p1 := mount("d1"), mount("d2"), mount("p1")
	dir := t.TempDir()
	savedDir, savedNotify := snapraidDir, snapraidNotify
	snapraidDir = func() string { return dir }
	snapraidNotify = func(string, SnapRAIDResult) {}
	t.Cleanup(func() { snapraidDir, snapraidNotify = savedDir, savedNotify })

	for _, f := range []string{filepath.Join(d1, "a.txt"), filepath.Join(d1, "b.txt"), filepath.Join(d2, "c.txt")} {
		if err := os.WriteFile(f, []byte(strings.Repeat(f, 2000)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SetSnapRAID([]string{d1, d2}, []string{p1}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if result, err := runSnapRAIDNow("sync", SnapRAIDOptions{}); err != nil || !result.OK {
		t.Fatalf("first sync: %+v %v", result, err)
	}
	for _, f := range []string{"a.txt", "b.txt"} {
		if err := os.Remove(filepath.Join(d1, f)); err != nil {
			t.Fatal(err)
		}
	}

	result, err := runSnapRAIDNow("sync", SnapRAIDOptions{Force: true})
	if err != nil || result.OK || strings.Join(result.Empty, ",") != "d1" {
		t.Fatalf("the refusal was not recognised: %+v %v", result, err)
	}
	result, err = runSnapRAIDNow("sync", SnapRAIDOptions{ForceEmpty: true, Confirm: "d1"})
	if err != nil || !result.OK {
		t.Fatalf("force empty: %+v %v", result, err)
	}
}

func TestTheStoragesSnapRAIDHoldsAreKnown(t *testing.T) {
	newSnapRAIDBox(t)
	if SnapRAIDUses("/mnt/d1") {
		t.Fatal("nothing is set up yet")
	}
	setUpSnapRAID(t)
	for mount, want := range map[string]bool{"/mnt/d1": true, "/mnt/d2/": true, "/mnt/p1": true, "/mnt/p2": false, "/mnt/other": false, "": false} {
		if got := SnapRAIDUses(mount); got != want {
			t.Errorf("%q: %v", mount, got)
		}
	}
}

// A disk merged into the pool after SnapRAID was set up is told as unprotected, on a box already in that state, and nothing is rewritten for it (CasaOS#329).
func TestADiskMergedAfterTheSetupIsNotProtected(t *testing.T) {
	box := newSnapRAIDBox(t)
	cfg, err := SetSnapRAID([]string{"/mnt/d1"}, []string{"/mnt/p1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	markSnapRAIDSynced(cfg.Data)
	before, _ := os.ReadFile(snapraidConfPath())
	box.pools = [][]string{{"/mnt/d1", "/mnt/d2/", "/mnt/p1"}, {"/mnt/other"}}

	state := SnapRAIDStatus()
	if !reflect.DeepEqual(state.Unprotected, []string{"/mnt/d2", "/mnt/p1"}) || state.SyncNeeded {
		t.Fatalf("state: unprotected %v, sync needed %v", state.Unprotected, state.SyncNeeded)
	}
	if after, _ := os.ReadFile(snapraidConfPath()); string(after) != string(before) {
		t.Fatalf("snapraid.conf was rewritten:\n%s", after)
	}
}

// Adding the disk keeps the names, the parity, the schedule and the guard, and the state asks for a sync until one goes well.
func TestExtendingTheProtectionKeepsItsSetupAndNeedsASync(t *testing.T) {
	box := newSnapRAIDBox(t)
	hour, guard := 5, 7
	if _, err := SetSnapRAID([]string{"/mnt/d1"}, []string{"/mnt/p1"}, &guard, &hour); err != nil {
		t.Fatal(err)
	}
	recordSnapRAID("sync", SnapRAIDResult{At: box.now, OK: true})
	box.pools = [][]string{{"/mnt/d1", "/mnt/d2"}}

	box.now = box.now.Add(time.Hour)
	cfg, err := SetSnapRAID([]string{"/mnt/d1", "/mnt/d2"}, []string{"/mnt/p1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []SnapRAIDDisk{{"d1", "/mnt/d1"}, {"d2", "/mnt/d2"}}; !reflect.DeepEqual(cfg.Data, want) || cfg.Hour != 5 || cfg.MaxRemoved != 7 {
		t.Fatalf("config: %+v", cfg)
	}
	if state := SnapRAIDStatus(); len(state.Unprotected) != 0 || !state.SyncNeeded {
		t.Fatalf("after extending: %+v", state)
	}
	// a sync that ran with the disks of before (it started while the setup changed) does not cover d2
	markSnapRAIDSynced([]SnapRAIDDisk{{"d1", "/mnt/d1"}})
	if !SnapRAIDStatus().SyncNeeded {
		t.Fatal("a sync without d2 ended the need for one")
	}
	box.outputs["diff"], box.codes["diff"] = strings.Replace(snapraidDiffOutput, "%d", "0", 1), 2
	if result, _ := runSnapRAIDNow("sync", SnapRAIDOptions{}); !result.OK || SnapRAIDStatus().SyncNeeded {
		t.Fatalf("a sync went well and one is still needed: %+v", result)
	}
	// a later sync that fails does not undo the one that went well
	box.codes["sync"] = 1
	if result, _ := runSnapRAIDNow("sync", SnapRAIDOptions{}); result.OK || SnapRAIDStatus().SyncNeeded {
		t.Fatalf("a failed sync asks for a sync again: %+v", result)
	}
	box.codes["sync"] = 0
	// the same disks again change nothing
	if _, err := SetSnapRAID([]string{"/mnt/d1", "/mnt/d2"}, []string{"/mnt/p1"}, nil, nil); err != nil || SnapRAIDStatus().SyncNeeded {
		t.Fatalf("same disks: %v", err)
	}
}

// The parity file already on the parity disk is rewritten in place: the room it holds counts, or a full array could never take another disk. A sparse file holds
// nothing.
func TestTheParityFileAlreadyThereCountsAsRoom(t *testing.T) {
	box := newSnapRAIDBox(t)
	parity := t.TempDir()
	box.mounts[parity] = "8:65"
	snapraidUsage = func(path string) (uint64, uint64, uint64, error) {
		if path == parity {
			return 100, 20, 80, nil // a parity file of 60 and a bit more
		}
		return 100, 50, 50, nil
	}
	if err := CheckSnapRAIDDisks([]string{"/mnt/d1", "/mnt/d2"}, []string{parity}); !errors.Is(err, ErrSnapRAIDParitySize) {
		t.Fatalf("no parity file yet: %v", err)
	}
	f, err := os.Create(filepath.Join(parity, "snapraid.parity"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	if err := CheckSnapRAIDDisks([]string{"/mnt/d1", "/mnt/d2"}, []string{parity}); !errors.Is(err, ErrSnapRAIDParitySize) {
		t.Fatalf("a sparse parity file counted: %v", err)
	}
	if _, err := f.WriteAt(make([]byte, 60), 0); err != nil { // one block on disk, more than the 30 missing
		t.Fatal(err)
	}
	f.Close()
	if err := CheckSnapRAIDDisks([]string{"/mnt/d1", "/mnt/d2"}, []string{parity}); err != nil {
		t.Fatalf("with its parity file: %v", err)
	}
}
