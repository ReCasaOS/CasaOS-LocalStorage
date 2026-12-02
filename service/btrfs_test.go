package service

import (
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

const testUUID = "f7820445-47bc-4dfb-84a1-893dabcb1598"

func healthyReading(t *testing.T) (btrfsFS, btrfsReading) {
	fs := parseBtrfsShow(btrfsOut(t, "6.14", "show-healthy.txt"))[0]
	data, meta := parseBtrfsProfiles(btrfsOut(t, "6.14", "df-healthy.txt"))
	return fs, btrfsReading{Mount: "/DATA/Data", Data: data, Meta: meta, Errors: map[int]int64{1: 0, 2: 0},
		Scrub: btrfsProgress{Percent: -1}, Replace: btrfsProgress{Percent: -1}, Balance: btrfsProgress{Percent: -1}}
}

func ours() *btrfsMirror {
	return &btrfsMirror{UUID: testUUID, Profile: "raid1", Baseline: map[int]int64{1: 0, 2: 0},
		Devices: map[int]btrfsDeviceInfo{1: {Disk: "sdb", Model: "WDC", Serial: "W1", Size: 4000787030016}, 2: {Disk: "sdc", Model: "ST", Serial: "S2", Size: 4000787030016}}}
}

func TestAHealthyMirrorIsOK(t *testing.T) {
	fs, r := healthyReading(t)
	a := btrfsArray(fs, r, ours())
	assert.Equal(t, "btrfs", a.Engine)
	assert.Equal(t, "btrfs-f7820445", a.Name)
	assert.Equal(t, "/DATA/Data", a.Path)
	assert.Equal(t, "raid1", a.Level)
	assert.Equal(t, "ok", a.State)
	assert.Assert(t, a.Managed)
	assert.Equal(t, 2, a.Disks)
	assert.Equal(t, 0, a.Missing)
	assert.Equal(t, "idle", a.Action)
	assert.Equal(t, int64(1153433600), a.Size)
	assert.Assert(t, is.Len(a.Members, 2))
	assert.Equal(t, "active", a.Members[0].State)
	assert.Equal(t, 1, a.Members[0].Slot)
}

func TestAMirrorMissingADiskIsDegradedAndNamesIt(t *testing.T) {
	fs := parseBtrfsShow(btrfsOut(t, "6.14", "show-degraded.txt"))[0]
	_, r := healthyReading(t)
	a := btrfsArray(fs, r, ours())
	assert.Equal(t, "degraded", a.State)
	assert.Equal(t, 1, a.Missing)
	assert.Equal(t, "missing", a.Members[1].State)
	assert.Equal(t, "missing", a.Members[1].Name)
	// the disk it was, from what was kept when it joined
	assert.Equal(t, "sdc", a.Members[1].Disk)
}

func TestWritesMadeDegradedKeepOurMirrorDegraded(t *testing.T) {
	fs, r := healthyReading(t)
	r.Data, r.Meta = parseBtrfsProfiles(btrfsOut(t, "6.14", "df-after-degraded.txt"))
	a := btrfsArray(fs, r, ours())
	assert.Equal(t, "degraded", a.State)
	assert.Equal(t, "raid1", a.Level)
	assert.Assert(t, a.Reason != "")
}

func TestAHandMadeBtrfsWithSingleChunksIsNotOurs(t *testing.T) {
	fs, r := healthyReading(t)
	r.Data, r.Meta = parseBtrfsProfiles(btrfsOut(t, "6.14", "df-after-degraded.txt"))
	a := btrfsArray(fs, r, nil)
	assert.Assert(t, !a.Managed)
	assert.Equal(t, "ok", a.State)
	assert.Equal(t, "single,raid1", a.Level)
}

func TestErrorsAboveTheBaselineMakeADiskFaulty(t *testing.T) {
	fs, r := healthyReading(t)
	st := ours()
	st.Baseline[2] = 5
	r.Errors = map[int]int64{1: 0, 2: 5}
	a := btrfsArray(fs, r, st)
	assert.Equal(t, "active", a.Members[1].State)
	assert.Equal(t, int64(5), a.Members[1].Errors)
	r.Errors[2] = 12805
	a = btrfsArray(fs, r, st)
	assert.Equal(t, "faulty", a.Members[1].State)
	assert.Equal(t, "ok", a.State)
	// a hand-made one has no baseline: any error counts
	r.Errors[2] = 1
	assert.Equal(t, "faulty", btrfsArray(fs, r, nil).Members[1].State)
}

func TestWhatTheMirrorDoesIsItsAction(t *testing.T) {
	fs, r := healthyReading(t)
	r.Scrub = parseScrubStatus(btrfsOut(t, "6.14", "scrub-running.txt"))
	a := btrfsArray(fs, r, ours())
	assert.Equal(t, "checking", a.State)
	assert.Equal(t, "scrub", a.Action)
	assert.Equal(t, 0.0, a.Progress)

	fs, r = healthyReading(t)
	r.Replace = parseReplaceStatus(btrfsOut(t, "6.14", "replace-running.txt"))
	a = btrfsArray(fs, r, ours())
	assert.Equal(t, "rebuilding", a.State)
	assert.Equal(t, "replace", a.Action)
	assert.Equal(t, 44.0, a.Progress)

	fs, r = healthyReading(t)
	r.Balance = parseBalanceStatus(btrfsOut(t, "6.14", "balance-running.txt"))
	assert.Equal(t, "reshaping", btrfsArray(fs, r, ours()).State)
}

func TestAMirrorNotMountedIsInactive(t *testing.T) {
	fs, r := healthyReading(t)
	r.Mount = ""
	a := btrfsArray(fs, r, ours())
	assert.Equal(t, "inactive", a.State)
	assert.Equal(t, "UUID="+testUUID, a.Path)
}

func TestADiskThatCameBackKeepsTheMirrorDegraded(t *testing.T) {
	fs, r := healthyReading(t)
	st := ours()
	st.Degraded = true
	a := btrfsArray(fs, r, st)
	assert.Equal(t, "degraded", a.State)
	assert.Assert(t, strings.Contains(a.Reason, "resync"))
}

func TestMDArraysSayTheirEngine(t *testing.T) {
	sys := sysfs(t, merge(partitions, array("0", map[string]string{"level": "raid1", "raid_disks": "2", "degraded": "0", "array_state": "clean"},
		map[string][2]string{"sdb1": {"in_sync", "0"}, "sdc1": {"in_sync", "1"}})), partitionLinks)
	arrays := RAIDArrays(sys)
	assert.Assert(t, is.Len(arrays, 1))
	assert.Equal(t, "md", arrays[0].Engine)
	assert.Assert(t, arrays[0].Managed)
}

// btrfsFake answers the btrfs commands from the captured outputs and records them.
func btrfsFake(t *testing.T, show string, mounted map[string]string) *[]string {
	t.Helper()
	var ran []string
	savedOut, savedHas, savedMounts := btrfsOutput, hasBtrfs, btrfsMounts
	btrfsOutput = func(name string, args ...string) (string, error) {
		line := strings.Join(append([]string{name}, args...), " ")
		ran = append(ran, line)
		switch {
		case strings.HasPrefix(line, "btrfs filesystem show"):
			return show, nil
		case strings.HasPrefix(line, "btrfs device stats"):
			return btrfsOut(t, "6.14", "stats-healthy.txt"), nil
		case strings.HasPrefix(line, "btrfs filesystem df"):
			return btrfsOut(t, "6.14", "df-healthy.txt"), nil
		case strings.HasPrefix(line, "btrfs scrub status"):
			return btrfsOut(t, "6.14", "scrub-none.txt"), nil
		case strings.HasPrefix(line, "btrfs replace status"):
			return btrfsOut(t, "6.14", "replace-none.txt"), nil
		case strings.HasPrefix(line, "btrfs balance status"):
			return btrfsOut(t, "6.14", "balance-none.txt"), nil
		}
		return "", nil
	}
	hasBtrfs = func() bool { return true }
	btrfsMounts = func() []string {
		var mounts []string
		for _, m := range mounted {
			mounts = append(mounts, m)
		}
		return mounts
	}
	t.Cleanup(func() { btrfsOutput, hasBtrfs, btrfsMounts = savedOut, savedHas, savedMounts })
	return &ran
}

func TestListingAMirrorOnlyReads(t *testing.T) {
	btrfsStateIn(t)
	ran := btrfsFake(t, btrfsOut(t, "6.14", "show-healthy.txt"), map[string]string{testUUID: "/DATA/Data"})
	arrays := BtrfsArrays()
	assert.Assert(t, is.Len(arrays, 1))
	for _, line := range *ran {
		ok := false
		for _, read := range []string{"btrfs filesystem show", "btrfs device stats", "btrfs filesystem df", "btrfs scrub status", "btrfs replace status", "btrfs balance status"} {
			ok = ok || strings.HasPrefix(line, read)
		}
		assert.Assert(t, ok, line)
	}
}

func TestAOneDiskBtrfsIsNoRAID(t *testing.T) {
	btrfsStateIn(t)
	one := "Label: 'Solo'  uuid: 11111111-2222-3333-4444-555555555555\n\tTotal devices 1 FS bytes used 1\n\tdevid    1 size 100 used 1 path /dev/sdd1\n"
	btrfsFake(t, one, map[string]string{"11111111-2222-3333-4444-555555555555": "/DATA/Solo"})
	assert.Assert(t, is.Len(BtrfsArrays(), 0))
}

func TestAHandMadeBtrfsThatIsNotMountedIsNotListed(t *testing.T) {
	btrfsStateIn(t)
	btrfsFake(t, btrfsOut(t, "6.14", "show-healthy.txt"), map[string]string{})
	assert.Assert(t, is.Len(BtrfsArrays(), 0))
}

func TestOurMirrorIsListedEvenUnmounted(t *testing.T) {
	btrfsStateIn(t)
	assert.NilError(t, saveBtrfsState(map[string]btrfsMirror{testUUID: *ours()}))
	ran := btrfsFake(t, btrfsOut(t, "6.14", "show-healthy.txt"), map[string]string{})
	arrays := BtrfsArrays()
	assert.Assert(t, is.Len(arrays, 1))
	assert.Equal(t, "inactive", arrays[0].State)
	// nothing is asked of a filesystem that is not mounted
	assert.Assert(t, is.Len(*ran, 0))
}

func TestWithoutBtrfsProgsNothingIsRun(t *testing.T) {
	ran := btrfsFake(t, "", nil)
	hasBtrfs = func() bool { return false }
	assert.Assert(t, is.Len(BtrfsArrays(), 0))
	assert.Assert(t, is.Len(*ran, 0))
}

func TestABtrfsMirrorIsFoundByItsName(t *testing.T) {
	btrfsStateIn(t)
	btrfsFake(t, btrfsOut(t, "6.14", "show-healthy.txt"), map[string]string{testUUID: "/DATA/Data"})
	a, err := RAIDArrayNamed(t.TempDir(), "btrfs-f7820445")
	assert.NilError(t, err)
	assert.Equal(t, "btrfs", a.Engine)
	_, err = RAIDArrayNamed(t.TempDir(), "md7")
	assert.ErrorIs(t, err, ErrNoRAIDArray)
}

// btrfs balance status exits 1 while a balance runs: what it printed is the answer, not an error to drop
func TestWhatACommandPrintsBeforeItFailsIsKept(t *testing.T) {
	out, err := btrfsOutput("sh", "-c", "echo \"Balance on '/mnt' is running\"; exit 1")
	assert.Assert(t, err != nil)
	assert.Assert(t, parseBalanceStatus(out).Running)
}
