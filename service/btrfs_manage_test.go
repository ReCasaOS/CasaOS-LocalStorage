package service

import (
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

var mirrorDiskD = model.LSBLKModel{Name: "sdd", Path: "/dev/sdd", Type: "disk", Tran: "sata", Size: 4000787030016, Model: "WDC WD40EFRX", Serial: "WD-9"}

// manageFake records every command and answers the status commands with what is given.
func manageFake(t *testing.T, outputs map[string]string) *[]string {
	t.Helper()
	return manageFakeKeep(t, recordRuns(t, false, ""), outputs)
}

// manageFakeKeep is manageFake on the recorder ran (recordRuns, which may refuse some commands).
func manageFakeKeep(t *testing.T, ran *[]string, outputs map[string]string) *[]string {
	t.Helper()
	logger.LogInitConsoleOnly()
	savedHas, savedOut, savedWait := hasBtrfs, btrfsOutput, btrfsPollWait
	hasBtrfs = func() bool { return true }
	btrfsPollWait = func() {}
	btrfsOutput = func(name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		*ran = append(*ran, line)
		for prefix, out := range outputs {
			if strings.HasPrefix(line, prefix) {
				return out, nil
			}
		}
		return "", nil
	}
	t.Cleanup(func() { hasBtrfs, btrfsOutput, btrfsPollWait = savedHas, savedOut, savedWait })
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(map[string]btrfsMirror{testUUID: *ours()}))
	return ran
}

func ourArray(t *testing.T, show string) RAIDArray {
	fs := parseBtrfsShow(btrfsOut(t, "6.14", show))[0]
	_, r := healthyReading(t)
	return btrfsArray(fs, r, ours())
}

func writes(ran []string) []string {
	var out []string
	for _, line := range ran {
		if !strings.Contains(line, " status") && !strings.HasPrefix(line, "btrfs filesystem show") && !strings.HasPrefix(line, "btrfs device stats") && !strings.HasPrefix(line, "btrfs filesystem df") {
			out = append(out, line)
		}
	}
	return out
}

func TestADiskJoinsAHealthyMirrorWithoutABalance(t *testing.T) {
	ran := manageFake(t, map[string]string{"btrfs filesystem show": btrfsOut(t, "5.10.1", "show-three.txt")})
	assert.NilError(t, AddBtrfsDisk(ourArray(t, "show-healthy.txt"), mirrorDiskD))
	got := writes(*ran)
	assert.Equal(t, "btrfs device add -f /dev/sdd1 /DATA/Data", got[len(got)-1])
	for _, line := range got {
		assert.Assert(t, !strings.Contains(line, "balance"), line)
	}
	state, _ := loadBtrfsState()
	assert.Equal(t, "sdd", state[testUUID].Devices[3].Disk)
	assert.Equal(t, "WD-9", state[testUUID].Devices[3].Serial)
}

func TestADiskReplacesTheMissingOne(t *testing.T) {
	ran := manageFake(t, map[string]string{"btrfs replace status": btrfsOut(t, "6.14", "replace-done.txt")})
	assert.NilError(t, AddBtrfsDisk(ourArray(t, "show-degraded.txt"), mirrorDiskD))
	waitBtrfsJobs()
	got := writes(*ran)
	assert.Assert(t, is.Contains(got, "btrfs replace start 2 /dev/sdd1 /DATA/Data"))
	state, _ := loadBtrfsState()
	assert.Equal(t, "sdd", state[testUUID].Devices[2].Disk)
}

func TestTheReplaceEndsWithAConvertBalance(t *testing.T) {
	ran := manageFake(t, map[string]string{"btrfs replace status": btrfsOut(t, "6.14", "replace-done.txt")})
	followBtrfsReplace(testUUID, "/DATA/Data", 2)
	assert.Assert(t, is.Contains(writes(*ran), "btrfs balance start --bg -dconvert=raid1,soft -mconvert=raid1,soft /DATA/Data"))
	state, _ := loadBtrfsState()
	assert.Equal(t, int64(0), state[testUUID].Baseline[2])
}

func TestAReplaceThatFailsIsNotFollowedByABalance(t *testing.T) {
	ran := manageFake(t, map[string]string{"btrfs replace status": "Started on  2.Dec 21:44:42, canceled on  2.Dec 21:44:46 at 12.0%, 0 write errs, 0 uncorr. read errs"})
	followBtrfsReplace(testUUID, "/DATA/Data", 2)
	for _, line := range writes(*ran) {
		assert.Assert(t, !strings.Contains(line, "balance"), line)
	}
}

func TestASmallerDiskCannotReplace(t *testing.T) {
	ran := manageFake(t, nil)
	small := mirrorDiskD
	small.Size = 1000
	err := AddBtrfsDisk(ourArray(t, "show-degraded.txt"), small)
	assert.ErrorIs(t, err, ErrRAIDDiskTooSmall)
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestAMirrorOfTwoKeepsBothDisks(t *testing.T) {
	ran := manageFake(t, nil)
	err := RemoveBtrfsDisk(ourArray(t, "show-healthy.txt"), "loop3")
	assert.ErrorIs(t, err, ErrRAIDTooFewDisks)
	err = RemoveBtrfsDisk(ourArray(t, "show-degraded.txt"), "missing")
	assert.ErrorIs(t, err, ErrRAIDTooFewDisks)
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestADiskOfAMirrorOfThreeIsRemoved(t *testing.T) {
	ran := manageFake(t, nil)
	fs := parseBtrfsShow(strings.Replace(btrfsOut(t, "5.10.1", "show-three.txt"), "8f8e9c00-6548-44f2-914d-7be1cf98c86d", testUUID, 1))[0]
	_, r := healthyReading(t)
	st := ours()
	st.Devices[3] = btrfsDeviceInfo{Disk: "loop9"}
	array := btrfsArray(fs, r, st)
	assert.NilError(t, RemoveBtrfsDisk(array, "loop9"))
	waitBtrfsJobs()
	assert.Assert(t, is.Contains(writes(*ran), "btrfs device remove /dev/loop9 /DATA/Data"))
	state, _ := loadBtrfsState()
	_, still := state[testUUID].Devices[3]
	assert.Assert(t, !still)
}

func TestAMissingDiskIsRemovedByName(t *testing.T) {
	ran := manageFake(t, nil)
	three := "Label: 'Data'  uuid: " + testUUID + "\n\tTotal devices 3 FS bytes used 1\n\tdevid    1 size 1153433600 used 1 path /dev/loop2\n\tdevid    3 size 1153433600 used 1 path /dev/loop4\n\t*** Some devices missing\n"
	fs := parseBtrfsShow(three)[0]
	_, r := healthyReading(t)
	assert.NilError(t, RemoveBtrfsDisk(btrfsArray(fs, r, ours()), "missing"))
	waitBtrfsJobs()
	assert.Assert(t, is.Contains(writes(*ran), "btrfs device remove missing /DATA/Data"))
}

func TestDeletingAMirrorWipesItsDisksAndForgetsIt(t *testing.T) {
	ran := manageFake(t, nil)
	disks := []model.LSBLKModel{
		{Name: "loop2", Path: "/dev/loop2", Type: "disk"},
		{Name: "loop3", Path: "/dev/loop3", Type: "disk"},
	}
	assert.NilError(t, DeleteBtrfsMirror(ourArray(t, "show-healthy.txt"), disks))
	assert.DeepEqual(t, []string{"wipefs --all /dev/loop2", "wipefs --all /dev/loop3"}, writes(*ran))
	state, _ := loadBtrfsState()
	assert.Assert(t, is.Len(state, 0))
}

func TestAHandMadeBtrfsIsNotChanged(t *testing.T) {
	ran := manageFake(t, nil)
	assert.NilError(t, saveBtrfsState(map[string]btrfsMirror{}))
	fs := parseBtrfsShow(btrfsOut(t, "6.14", "show-degraded.txt"))[0]
	_, r := healthyReading(t)
	hand := btrfsArray(fs, r, nil)
	assert.ErrorIs(t, AddBtrfsDisk(hand, mirrorDiskD), ErrRAIDNotManaged)
	assert.ErrorIs(t, RemoveBtrfsDisk(hand, "missing"), ErrRAIDNotManaged)
	assert.ErrorIs(t, DeleteBtrfsMirror(hand, nil), ErrRAIDNotManaged)
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestAScrubCanBeStartedOnAHandMadeBtrfs(t *testing.T) {
	ran := manageFake(t, nil)
	fs, r := healthyReading(t)
	assert.NilError(t, StartRAIDCheck(btrfsArray(fs, r, nil)))
	assert.NilError(t, StopRAIDCheck(btrfsArray(fs, r, nil)))
	assert.DeepEqual(t, []string{"btrfs scrub start /DATA/Data", "btrfs scrub cancel /DATA/Data"}, writes(*ran))
}

func TestAnMDCheckWritesSyncAction(t *testing.T) {
	var wrote []string
	saved := raidSyncAction
	raidSyncAction = func(name, value string) error { wrote = append(wrote, name+"="+value); return nil }
	t.Cleanup(func() { raidSyncAction = saved })
	md := RAIDArray{Engine: "md", Name: "md0", Path: "/dev/md0", State: "ok"}
	assert.NilError(t, StartRAIDCheck(md))
	assert.NilError(t, StopRAIDCheck(md))
	assert.DeepEqual(t, []string{"md0=check", "md0=idle"}, wrote)
}

func TestAnArrayThatIsNotMountedIsNotChecked(t *testing.T) {
	manageFake(t, nil)
	fs, r := healthyReading(t)
	r.Mount = ""
	assert.ErrorIs(t, StartRAIDCheck(btrfsArray(fs, r, ours())), ErrRAIDNotRunning)
}

func TestAReplaceNotStartedYetIsWaitedFor(t *testing.T) {
	ran := manageFake(t, nil)
	answers := []string{"Never started", "Never started", btrfsOut(t, "6.14", "replace-running.txt"), btrfsOut(t, "6.14", "replace-done.txt")}
	saved := btrfsOutput
	btrfsOutput = func(name string, args ...string) (string, error) {
		if len(args) > 1 && args[0] == "replace" && args[1] == "status" {
			out := answers[0]
			if len(answers) > 1 {
				answers = answers[1:]
			}
			return out, nil
		}
		return saved(name, args...)
	}
	followBtrfsReplace(testUUID, "/DATA/Data", 2)
	assert.Assert(t, is.Contains(writes(*ran), "btrfs balance start --bg -dconvert=raid1,soft -mconvert=raid1,soft /DATA/Data"))
}
