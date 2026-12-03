package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

// The fixes of the whole-branch review.

// C1: after a reboot the kernel may give the disks other names; a present member is named by the partition it is on now, the json name is for a missing one.
func TestAPresentDiskIsNamedByItsPartitionNotByWhatWasKept(t *testing.T) {
	renamed := "Label: 'Data'  uuid: " + testUUID + "\n\tTotal devices 2 FS bytes used 1\n\tdevid    2 size 4000787030016 used 1 path /dev/sdb1\n\t*** Some devices missing\n"
	fs := parseBtrfsShow(renamed)[0]
	_, r := healthyReading(t)
	a := btrfsArray(fs, r, ours()) // kept: devid 1 = sdb, devid 2 = sdc
	assert.Equal(t, "missing", a.Members[0].State)
	assert.Equal(t, "sdb", a.Members[0].Disk) // the name it had
	assert.Equal(t, "WDC", a.Members[0].Model)
	assert.Equal(t, "W1", a.Members[0].Serial)
	assert.Equal(t, "sdb1", a.Members[1].Name)
	assert.Equal(t, "sdb", a.Members[1].Disk) // the name it has now, not "sdc"
}

// C2: a mirror mounted degraded is remembered as such; whole again after a reboot, it still needs a resync.
func TestADegradedMountIsRemembered(t *testing.T) {
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(ourState()))
	_, plain := mountFake(t, errors.New("mount: fsconfig() failed"), btrfsOut(t, "6.14", "show-degraded.txt"))
	degraded, err := mountBtrfs("/dev/sdb1", "/DATA/Data", plain)
	assert.NilError(t, err)
	assert.Assert(t, degraded)
	state, _ := loadBtrfsState()
	assert.Assert(t, state[testUUID].Degraded)
}

func TestAMirrorWholeAgainAfterADegradedStartNeedsAResync(t *testing.T) {
	fs, r := healthyReading(t)
	st := ours()
	st.Degraded = true
	a := btrfsArray(fs, r, st)
	assert.Equal(t, "degraded", a.State)
	assert.Assert(t, strings.Contains(a.Reason, "resync"), a.Reason)
}

func TestSeeingOurMirrorMissAdiskIsRemembered(t *testing.T) {
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(ourState()))
	btrfsFake(t, btrfsOut(t, "6.14", "show-degraded.txt"), map[string]string{testUUID: "/DATA/Data"})
	_ = BtrfsArrays()
	state, _ := loadBtrfsState()
	assert.Assert(t, state[testUUID].Degraded)
}

// I1: the repair paths end the flag.
func TestAFinishedReplaceEndsTheDegradedFlag(t *testing.T) {
	manageFake(t, map[string]string{"btrfs replace status": btrfsOut(t, "6.14", "replace-done.txt")})
	assert.NilError(t, updateBtrfsState(testUUID, func(m *btrfsMirror) { m.Degraded = true }))
	followBtrfsReplace(testUUID, "/DATA/Data", 2)
	state, _ := loadBtrfsState()
	assert.Assert(t, !state[testUUID].Degraded)
}

func TestRemovingTheMissingDiskEndsTheDegradedFlag(t *testing.T) {
	manageFake(t, nil)
	assert.NilError(t, updateBtrfsState(testUUID, func(m *btrfsMirror) { m.Degraded = true }))
	three := "Label: 'Data'  uuid: " + testUUID + "\n\tTotal devices 3 FS bytes used 1\n\tdevid    1 size 1153433600 used 1 path /dev/loop2\n\tdevid    3 size 1153433600 used 1 path /dev/loop4\n\t*** Some devices missing\n"
	_, r := healthyReading(t)
	assert.NilError(t, RemoveBtrfsDisk(btrfsArray(parseBtrfsShow(three)[0], r, ours()), "missing"))
	waitBtrfsJobs()
	state, _ := loadBtrfsState()
	assert.Assert(t, !state[testUUID].Degraded)
}

// I2: a resync never runs twice, and a scrub that failed keeps the flag.
func TestAResyncIsRefusedWhileTheMirrorIsBusy(t *testing.T) {
	ran := manageFake(t, nil)
	fs, r := healthyReading(t)
	r.Scrub = parseScrubStatus(btrfsOut(t, "6.14", "scrub-running.txt"))
	st := ours()
	st.Degraded = true
	a := btrfsArray(fs, r, st)
	a.State = "degraded" // what the person saw when they asked
	assert.ErrorIs(t, ResyncBtrfsMirror(a), ErrRAIDNotSettled)
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestAScrubThatFailsKeepsTheFlagAndSkipsTheBalance(t *testing.T) {
	ran := recordRuns(t, false, "btrfs scrub start")
	manageFakeKeep(t, ran, nil)
	assert.NilError(t, updateBtrfsState(testUUID, func(m *btrfsMirror) { m.Degraded = true }))
	st := ours()
	st.Degraded = true
	fs, r := healthyReading(t)
	assert.NilError(t, ResyncBtrfsMirror(btrfsArray(fs, r, st)))
	waitBtrfsJobs()
	for _, line := range writes(*ran) {
		assert.Assert(t, !strings.Contains(line, "balance"), line)
	}
	state, _ := loadBtrfsState()
	assert.Assert(t, state[testUUID].Degraded)
	assert.Assert(t, state[testUUID].LastError != "")
}

func TestAScrubWithUncorrectableErrorsKeepsTheFlag(t *testing.T) {
	bad := "UUID: " + testUUID + "\nScrub started: x\nStatus:           finished\nError summary:    csum=10\n  Corrected:      4\n  Uncorrectable:  6\n"
	manageFake(t, map[string]string{"btrfs scrub status": bad})
	assert.NilError(t, updateBtrfsState(testUUID, func(m *btrfsMirror) { m.Degraded = true }))
	st := ours()
	st.Degraded = true
	fs, r := healthyReading(t)
	assert.NilError(t, ResyncBtrfsMirror(btrfsArray(fs, r, st)))
	waitBtrfsJobs()
	state, _ := loadBtrfsState()
	assert.Assert(t, state[testUUID].Degraded)
	assert.Equal(t, int64(6), state[testUUID].ScrubUncorrectable)
}

// I3: listing asks the kernel of what is mounted, never the disks: no `btrfs filesystem show` without a mount point.
func TestListingAsksOnlyTheMountedFilesystems(t *testing.T) {
	btrfsStateIn(t)
	ran := btrfsFake(t, btrfsOut(t, "6.14", "show-healthy.txt"), map[string]string{testUUID: "/DATA/Data"})
	arrays := BtrfsArrays()
	assert.Assert(t, is.Len(arrays, 1))
	assert.Assert(t, is.Contains(*ran, "btrfs filesystem show --raw /DATA/Data"))
	assert.Assert(t, !is.Contains(*ran, "btrfs filesystem show --raw")().Success())
}

func TestOurMirrorUnmountedIsListedFromWhatWasKept(t *testing.T) {
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(ourState()))
	ran := btrfsFake(t, "", map[string]string{})
	arrays := BtrfsArrays()
	assert.Assert(t, is.Len(arrays, 1))
	assert.Equal(t, "inactive", arrays[0].State)
	assert.Equal(t, "btrfs-f7820445", arrays[0].Name)
	assert.Equal(t, "sdb", arrays[0].Members[0].Disk)
	assert.Assert(t, is.Len(*ran, 0))
}

// I6: what the last scrub found is kept and said.
func TestTheLastScrubIsKeptAndSaid(t *testing.T) {
	scheduleFake(t, btrfsOut(t, "6.14", "scrub-done-errors.txt"), time.Time{})
	NoteBtrfsScrubEnd(testUUID, "/DATA/Data", night)
	state, _ := loadBtrfsState()
	assert.Equal(t, int64(12800), state[testUUID].ScrubErrors)
	assert.Equal(t, int64(0), state[testUUID].ScrubUncorrectable)
	st := state[testUUID]
	fs, r := healthyReading(t)
	a := btrfsArray(fs, r, &st)
	assert.Equal(t, int64(12800), *a.ScrubErrors)
}

// I5: a disk is not taken out when the others cannot hold two copies of what is there.
func TestADiskIsNotTakenOutWhenTheOthersCannotHoldTwoCopies(t *testing.T) {
	ran := manageFake(t, nil)
	full := "Label: 'Data'  uuid: " + testUUID + "\n\tTotal devices 3 FS bytes used 1100000000\n\tdevid    1 size 1153433600 used 1 path /dev/loop2\n\tdevid    2 size 1153433600 used 1 path /dev/loop3\n\tdevid    3 size 1153433600 used 1 path /dev/loop4\n"
	_, r := healthyReading(t)
	err := RemoveBtrfsDisk(btrfsArray(parseBtrfsShow(full)[0], r, ours()), "loop4")
	assert.ErrorIs(t, err, ErrRAIDNoRoom)
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestAFailedRemoveIsKeptAsTheReason(t *testing.T) {
	ran := recordRuns(t, false, "btrfs device remove")
	manageFakeKeep(t, ran, nil)
	three := strings.Replace(btrfsOut(t, "5.10.1", "show-three.txt"), "8f8e9c00-6548-44f2-914d-7be1cf98c86d", testUUID, 1)
	_, r := healthyReading(t)
	assert.NilError(t, RemoveBtrfsDisk(btrfsArray(parseBtrfsShow(three)[0], r, ours()), "loop9"))
	waitBtrfsJobs()
	state, _ := loadBtrfsState()
	assert.Assert(t, strings.Contains(state[testUUID].LastError, "loop9"), state[testUUID].LastError)
	st := state[testUUID]
	a := btrfsArray(parseBtrfsShow(three)[0], r, &st)
	assert.Assert(t, strings.Contains(a.Reason, "loop9"), a.Reason)
}

// I4: a member of a mirror ReCasaOS made is known by its UUID, so that it is not formatted alone.
func TestAMemberOfOurMirrorIsKnown(t *testing.T) {
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(ourState()))
	assert.Assert(t, InBtrfsMirror(testUUID))
	assert.Assert(t, !InBtrfsMirror("11111111-2222-3333-4444-555555555555"))
	assert.Assert(t, !InBtrfsMirror(""))
}
