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

// Only a mirror that is whole and not mounted keeps its disks from being erased: it just has to be mounted.
func TestTheDisksOfAnUnmountedMirrorAreKeptWhileItIsWhole(t *testing.T) {
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(ourState()))
	b, c := mirrorMember("sdb", "sdb1", testUUID, ""), mirrorMember("sdc", "sdc1", testUUID, "")
	assert.Assert(t, InUnmountedBtrfsMirror(b, []model.LSBLKModel{b, c}))
	assert.Assert(t, !InUnmountedBtrfsMirror(b, []model.LSBLKModel{b}), "its other disk is gone")
	mounted := mirrorMember("sdc", "sdc1", testUUID, "/media/Data")
	assert.Assert(t, !InUnmountedBtrfsMirror(b, []model.LSBLKModel{b, mounted}), "it left the mirror")
	assert.Assert(t, !InUnmountedBtrfsMirror(mirrorMember("sdd", "sdd1", "another", ""), []model.LSBLKModel{b, c}))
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
	savedDeg, savedOut, savedWait := btrfsDegradedMount, btrfsOutput, btrfsWait
	btrfsWait = func() { mounts = append(mounts, "wait") }
	btrfsDegradedMount = func(path, mountPoint, options string) error {
		mounts = append(mounts, options+" "+path+" "+mountPoint)
		return nil
	}
	btrfsOutput = func(name string, args ...string) (string, error) {
		mounts = append(mounts, strings.Join(append([]string{name}, args...), " "))
		return show, nil
	}
	t.Cleanup(func() { btrfsDegradedMount, btrfsOutput, btrfsWait = savedDeg, savedOut, savedWait })
	plain := func(path, mountPoint string) error {
		mounts = append(mounts, "plain "+path+" "+mountPoint)
		return plainErr
	}
	return &mounts, plain
}

func TestAMirrorMissingADiskMountsDegradedOnce(t *testing.T) {
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(ourState()))
	mounts, plain := mountFake(t, errors.New("mount: /DATA/Data: fsconfig() failed: No such file or directory."), btrfsOut(t, "6.14", "show-degraded.txt"))
	degraded, err := mountBtrfs("/dev/sdb1", "/DATA/Data", plain)
	assert.NilError(t, err)
	assert.Assert(t, degraded)
	assert.DeepEqual(t, []string{"plain /dev/sdb1 /DATA/Data", "btrfs filesystem show --raw /dev/sdb1", "degraded /dev/sdb1 /DATA/Data"}, *mounts)
}

// Nobody resyncs a mirror made outside ReCasaOS: what would be written with a disk missing is not written.
func TestAMirrorMadeElsewhereIsWaitedForThenReadOnly(t *testing.T) {
	btrfsStateIn(t)
	mounts, plain := mountFake(t, errors.New("mount: fsconfig() failed"), btrfsOut(t, "6.14", "show-degraded.txt"))
	degraded, err := mountBtrfs("/dev/sdb1", "/DATA/Data", plain)
	assert.NilError(t, err)
	assert.Assert(t, degraded)
	assert.Equal(t, "degraded,ro /dev/sdb1 /DATA/Data", (*mounts)[len(*mounts)-1])
	assert.Equal(t, raidAssemblyTries, strings.Count(strings.Join(*mounts, "\n"), "wait"))

	tries := 0
	mounts, _ = mountFake(t, nil, btrfsOut(t, "6.14", "show-degraded.txt"))
	degraded, err = mountBtrfs("/dev/sdb1", "/DATA/Data", func(_, _ string) error {
		if tries++; tries < 3 {
			return errors.New("mount: fsconfig() failed")
		}
		return nil
	})
	assert.NilError(t, err)
	assert.Assert(t, !degraded, "its disk came late")
	assert.Assert(t, !strings.Contains(strings.Join(*mounts, "\n"), "degraded"))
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

func TestResyncScrubsThenConverts(t *testing.T) {
	ran := manageFake(t, map[string]string{"btrfs scrub status": btrfsOut(t, "6.14", "scrub-done-clean.txt")})
	assert.NilError(t, updateBtrfsState(testUUID, func(m *btrfsMirror) { m.Degraded = true }))
	st := ours()
	st.Degraded = true
	fs, r := healthyReading(t)
	assert.NilError(t, ResyncBtrfsMirror(btrfsArray(fs, r, st)))
	waitBtrfsJobs()
	assert.DeepEqual(t, []string{"btrfs scrub start -B /DATA/Data", "btrfs balance start -dconvert=raid1,soft -mconvert=raid1,soft /DATA/Data"}, writes(*ran))
	state, _ := loadBtrfsState()
	assert.Assert(t, !state[testUUID].Degraded)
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
	savedMounts := btrfsMounts
	btrfsMounts = func() []string { return []string{"/DATA/Data"} }
	t.Cleanup(func() { btrfsMounts = savedMounts })
	ResyncBtrfsMirrorsThatNeedIt()
	waitBtrfsJobs()
	assert.Assert(t, is.Contains(writes(*ran), "btrfs balance start -dconvert=raid1,soft -mconvert=raid1,soft /DATA/Data"))
}
