package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

func mirrorMember(disk, part, uuid, mount string) model.LSBLKModel {
	return model.LSBLKModel{Name: disk, Path: "/dev/" + disk, Type: "disk",
		Children: []model.LSBLKModel{{Name: part, Path: "/dev/" + part, Type: "part", FsType: "btrfs", UUID: uuid, MountPoint: mount}}}
}

func ourState() map[string]btrfsMirror { return map[string]btrfsMirror{testUUID: *ours()} }

func TestAMirrorMissingAMemberIsWaitedFor(t *testing.T) {
	one := []model.LSBLKModel{mirrorMember("sdb", "sdb1", testUUID, "")}
	both := append(one, mirrorMember("sdc", "sdc1", testUUID, ""))
	assert.Assert(t, btrfsMissingMembers(one, ourState()))
	assert.Assert(t, !btrfsMissingMembers(both, ourState()))
	// a mirror made by hand is nobody's to wait for
	assert.Assert(t, !btrfsMissingMembers(one, map[string]btrfsMirror{}))
}

func TestTheBootWaitsForALateMirrorDisk(t *testing.T) {
	one := []model.LSBLKModel{mirrorMember("sdb", "sdb1", testUUID, "")}
	both := append(append([]model.LSBLKModel{}, one...), mirrorMember("sdc", "sdc1", testUUID, ""))
	reads := 0
	got := awaitBtrfsMirrors(one, ourState(), func() []model.LSBLKModel {
		reads++
		if reads >= 3 {
			return both
		}
		return one
	}, func() {}, 10)
	assert.Equal(t, 3, reads)
	assert.Assert(t, is.Len(got, 2))
}

func TestTheBootStopsWaitingAfterTheTries(t *testing.T) {
	one := []model.LSBLKModel{mirrorMember("sdb", "sdb1", testUUID, "")}
	reads := 0
	got := awaitBtrfsMirrors(one, ourState(), func() []model.LSBLKModel { reads++; return one }, func() {}, 4)
	assert.Equal(t, 4, reads)
	assert.Assert(t, is.Len(got, 1))
}

// mountFake records the mounts: plain ones through plain, degraded ones through btrfsDegradedMount.
func mountFake(t *testing.T, plainErr error, show string) (*[]string, func(string, string) error) {
	t.Helper()
	logger.LogInitConsoleOnly()
	var mounts []string
	savedDeg, savedOut := btrfsDegradedMount, btrfsOutput
	btrfsDegradedMount = func(path, mountPoint string) error {
		mounts = append(mounts, "degraded "+path+" "+mountPoint)
		return nil
	}
	btrfsOutput = func(name string, args ...string) (string, error) {
		mounts = append(mounts, strings.Join(append([]string{name}, args...), " "))
		return show, nil
	}
	t.Cleanup(func() { btrfsDegradedMount, btrfsOutput = savedDeg, savedOut })
	plain := func(path, mountPoint string) error {
		mounts = append(mounts, "plain "+path+" "+mountPoint)
		return plainErr
	}
	return &mounts, plain
}

func TestAMirrorMissingADiskMountsDegradedOnce(t *testing.T) {
	mounts, plain := mountFake(t, errors.New("mount: /DATA/Data: fsconfig() failed: No such file or directory."), btrfsOut(t, "6.14", "show-degraded.txt"))
	degraded, err := mountBtrfs("/dev/sdb1", "/DATA/Data", plain)
	assert.NilError(t, err)
	assert.Assert(t, degraded)
	assert.DeepEqual(t, []string{"plain /dev/sdb1 /DATA/Data", "btrfs filesystem show --raw /dev/sdb1", "degraded /dev/sdb1 /DATA/Data"}, *mounts)
}

func TestAnotherMountFailureIsNotRetriedDegraded(t *testing.T) {
	mounts, plain := mountFake(t, errors.New("mount: wrong fs type"), btrfsOut(t, "6.14", "show-healthy.txt"))
	degraded, err := mountBtrfs("/dev/sdb1", "/DATA/Data", plain)
	assert.ErrorContains(t, err, "wrong fs type")
	assert.Assert(t, !degraded)
	for _, line := range *mounts {
		assert.Assert(t, !strings.HasPrefix(line, "degraded"), line)
	}
}

func TestAWholeMirrorMountsAsUsual(t *testing.T) {
	mounts, plain := mountFake(t, nil, "")
	degraded, err := mountBtrfs("/dev/sdb1", "/DATA/Data", plain)
	assert.NilError(t, err)
	assert.Assert(t, !degraded)
	assert.DeepEqual(t, []string{"plain /dev/sdb1 /DATA/Data"}, *mounts)
}

func TestTheSecondMemberOfAMountedMirrorIsNotMountedAgain(t *testing.T) {
	list := []model.LSBLKModel{mirrorMember("sdb", "sdb1", testUUID, "/DATA/Data"), mirrorMember("sdc", "sdc1", testUUID, "")}
	skip := btrfsMountedUUIDs(list, map[string]string{testUUID: "/DATA/Data"})
	assert.Assert(t, skip[testUUID])
	// none mounted yet: nothing to skip, the first member will mount it and the loop marks it then
	list[0].Children[0].MountPoint = ""
	assert.Assert(t, !btrfsMountedUUIDs(list, map[string]string{testUUID: "/DATA/Data"})[testUUID])
}

// returnFake answers a mounted mirror whose disk came back.
func returnFake(t *testing.T, mountsLine string, show string) *[]string {
	t.Helper()
	ran := recordRuns(t, false, "")
	savedOut, savedHas, savedMount, savedOpts := btrfsOutput, hasBtrfs, btrfsMountOf, btrfsMountOptions
	hasBtrfs = func() bool { return true }
	btrfsMountOf = func(fs btrfsFS) string { return "/DATA/Data" }
	btrfsMountOptions = func(mount string) string { return mountsLine }
	btrfsOutput = func(name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		*ran = append(*ran, line)
		if strings.HasPrefix(line, "btrfs filesystem show") {
			return show, nil
		}
		return "", nil
	}
	t.Cleanup(func() {
		btrfsOutput, hasBtrfs, btrfsMountOf, btrfsMountOptions = savedOut, savedHas, savedMount, savedOpts
	})
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(ourState()))
	return ran
}

func TestAReturningDiskIsNotedNotMounted(t *testing.T) {
	show := strings.Replace(btrfsOut(t, "6.14", "show-returned-mount.txt"), "49b8d761-3195-4799-b2be-d0dd54df6135", testUUID, 1)
	ran := returnFake(t, "rw,relatime,degraded,ssd", show)
	NoteReturnedBtrfsDisks()
	state, _ := loadBtrfsState()
	assert.Assert(t, state[testUUID].Returned)
	for _, line := range *ran {
		assert.Assert(t, !strings.Contains(line, "mount"), line)
	}
}

func TestAMirrorStillMissingItsDiskIsNotReturned(t *testing.T) {
	ran := returnFake(t, "rw,relatime,degraded,ssd", btrfsOut(t, "6.14", "show-degraded.txt"))
	_ = ran
	NoteReturnedBtrfsDisks()
	state, _ := loadBtrfsState()
	assert.Assert(t, !state[testUUID].Returned)
}

func TestAMirrorMountedWholeIsNotReturned(t *testing.T) {
	returnFake(t, "rw,relatime,ssd", btrfsOut(t, "6.14", "show-healthy.txt"))
	NoteReturnedBtrfsDisks()
	state, _ := loadBtrfsState()
	assert.Assert(t, !state[testUUID].Returned)
}

func TestResyncScrubsThenConverts(t *testing.T) {
	ran := manageFake(t, map[string]string{"btrfs scrub status": btrfsOut(t, "6.14", "scrub-done-clean.txt")})
	assert.NilError(t, updateBtrfsState(testUUID, func(m *btrfsMirror) { m.Returned = true }))
	st := ours()
	st.Returned = true
	fs, r := healthyReading(t)
	assert.NilError(t, ResyncBtrfsMirror(btrfsArray(fs, r, st)))
	waitBtrfsJobs()
	assert.DeepEqual(t, []string{"btrfs scrub start -B /DATA/Data", "btrfs balance start -dconvert=raid1,soft -mconvert=raid1,soft /DATA/Data"}, writes(*ran))
	state, _ := loadBtrfsState()
	assert.Assert(t, !state[testUUID].Returned)
}

func TestAWholeMirrorNeedsNoResync(t *testing.T) {
	manageFake(t, nil)
	fs, r := healthyReading(t)
	assert.ErrorIs(t, ResyncBtrfsMirror(btrfsArray(fs, r, ours())), ErrRAIDWhole)
}

func TestAMirrorWithSingleChunksResyncsItselfAtBoot(t *testing.T) {
	ran := manageFake(t, map[string]string{
		"btrfs filesystem show": btrfsOut(t, "6.14", "show-healthy.txt"),
		"btrfs filesystem df":   btrfsOut(t, "6.14", "df-after-degraded.txt"),
		"btrfs scrub status":    btrfsOut(t, "6.14", "scrub-done-clean.txt"),
	})
	savedMount := btrfsMountOf
	btrfsMountOf = func(fs btrfsFS) string { return "/DATA/Data" }
	t.Cleanup(func() { btrfsMountOf = savedMount })
	ResyncBtrfsMirrorsThatNeedIt()
	waitBtrfsJobs()
	assert.Assert(t, is.Contains(writes(*ran), "btrfs balance start -dconvert=raid1,soft -mconvert=raid1,soft /DATA/Data"))
}
