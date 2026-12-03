package service

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

// the outputs of btrfs-progs 5.10 (Debian 11, the oldest supported) and 6.14 (Debian 13), captured on loop devices
var btrfsVersions = []string{"5.10.1", "6.14"}

func btrfsOut(t *testing.T, version, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "btrfs", version, name))
	assert.NilError(t, err)
	return string(b)
}

func TestAHealthyMirrorIsReadWithItsDevices(t *testing.T) {
	for _, v := range btrfsVersions {
		fs := parseBtrfsShow(btrfsOut(t, v, "show-healthy.txt"))
		assert.Assert(t, is.Len(fs, 1), v)
		assert.Equal(t, "Data", fs[0].Label, v)
		assert.Assert(t, is.Len(fs[0].UUID, 36), v)
		assert.Equal(t, 0, fs[0].Missing, v)
		assert.Assert(t, is.Len(fs[0].Devices, 2), v)
		assert.Equal(t, 1, fs[0].Devices[0].DevID, v)
		assert.Equal(t, int64(1153433600), fs[0].Devices[0].Size, v)
		assert.Equal(t, 2, fs[0].Devices[1].DevID, v)
		assert.Assert(t, !fs[0].Devices[1].Missing, v)
	}
}

func TestAMissingDeviceIsSeen(t *testing.T) {
	for _, v := range btrfsVersions {
		fs := parseBtrfsShow(btrfsOut(t, v, "show-degraded.txt"))
		assert.Assert(t, is.Len(fs, 1), v)
		assert.Equal(t, 1, fs[0].Missing, v)
		// 5.10 leaves the missing device out, 6.14 lists it as MISSING: either way it is devid 2, missing, with no path
		assert.Assert(t, is.Len(fs[0].Devices, 2), v)
		assert.Equal(t, 2, fs[0].Devices[1].DevID, v)
		assert.Assert(t, fs[0].Devices[1].Missing, v)
		assert.Equal(t, "", fs[0].Devices[1].Path, v)
		assert.Assert(t, !fs[0].Devices[0].Missing, v)
	}
}

func TestSeveralFilesystemsAreReadApart(t *testing.T) {
	out := btrfsOut(t, "6.14", "show-healthy.txt") + "\n" + btrfsOut(t, "5.10.1", "show-three.txt")
	fs := parseBtrfsShow(out)
	assert.Assert(t, is.Len(fs, 2))
	assert.Assert(t, is.Len(fs[0].Devices, 2))
	assert.Assert(t, is.Len(fs[1].Devices, 3))
	assert.Equal(t, "/dev/loop9", fs[1].Devices[2].Path)
}

func TestTheErrorsOfEachDeviceAreSummed(t *testing.T) {
	for _, v := range btrfsVersions {
		fs := parseBtrfsShow(btrfsOut(t, v, "show-healthy.txt"))[0]
		errs := parseBtrfsStats(btrfsOut(t, v, "stats-errors.txt"), fs.Devices)
		assert.Equal(t, int64(0), errs[1], v)
		assert.Equal(t, int64(12800), errs[2], v)
	}
}

func TestTheErrorsOfAMissingDeviceAreReadByItsDevid(t *testing.T) {
	for _, v := range btrfsVersions {
		fs := parseBtrfsShow(btrfsOut(t, v, "show-degraded.txt"))[0]
		errs := parseBtrfsStats(btrfsOut(t, v, "stats-degraded.txt"), fs.Devices)
		_, ok := errs[2]
		assert.Assert(t, ok, v)
		_, ok = errs[1]
		assert.Assert(t, ok, v)
	}
}

func TestAHealthyMirrorIsRAID1Only(t *testing.T) {
	for _, v := range btrfsVersions {
		data, meta := parseBtrfsProfiles(btrfsOut(t, v, "df-healthy.txt"))
		assert.DeepEqual(t, []string{"raid1"}, data)
		assert.DeepEqual(t, []string{"raid1"}, meta)
	}
}

func TestWritesMadeDegradedShowAsSingle(t *testing.T) {
	for _, v := range btrfsVersions {
		data, meta := parseBtrfsProfiles(btrfsOut(t, v, "df-after-degraded.txt"))
		// the global reserve is always single: it is not a profile of the data
		assert.DeepEqual(t, sortedCopy(data), sortedCopy([]string{"single", "raid1"}))
		assert.DeepEqual(t, []string{"raid1"}, meta)
		data, _ = parseBtrfsProfiles(btrfsOut(t, v, "df-after-convert.txt"))
		assert.DeepEqual(t, []string{"raid1"}, data)
	}
}

func TestAScrubNeverRunIsIdle(t *testing.T) {
	for _, v := range btrfsVersions {
		p := parseScrubStatus(btrfsOut(t, v, "scrub-none.txt"))
		assert.Assert(t, !p.Running, v)
		assert.Equal(t, "", p.Action, v)
		assert.Equal(t, float64(-1), p.Percent, v)
	}
}

func TestAFinishedScrubSaysItsErrors(t *testing.T) {
	for _, v := range btrfsVersions {
		p := parseScrubStatus(btrfsOut(t, v, "scrub-done-clean.txt"))
		assert.Assert(t, !p.Running, v)
		assert.Equal(t, "finished", p.Status, v)
		assert.Equal(t, int64(0), p.Errors, v)
		p = parseScrubStatus(btrfsOut(t, v, "scrub-done-errors.txt"))
		assert.Equal(t, int64(12800), p.Errors, v)
		assert.Equal(t, int64(0), p.Uncorrectable, v)
	}
}

func TestAReplaceIsFollowed(t *testing.T) {
	for _, v := range btrfsVersions {
		assert.Assert(t, !parseReplaceStatus(btrfsOut(t, v, "replace-none.txt")).Running, v)
		p := parseReplaceStatus(btrfsOut(t, v, "replace-running.txt"))
		assert.Assert(t, p.Running, v)
		assert.Equal(t, "replace", p.Action, v)
		assert.Equal(t, 44.0, p.Percent, v)
		p = parseReplaceStatus(btrfsOut(t, v, "replace-done.txt"))
		assert.Assert(t, !p.Running, v)
		assert.Equal(t, "finished", p.Status, v)
	}
}

func TestNoBalanceIsIdle(t *testing.T) {
	for _, v := range btrfsVersions {
		p := parseBalanceStatus(btrfsOut(t, v, "balance-none.txt"))
		assert.Assert(t, !p.Running, v)
		assert.Equal(t, float64(-1), p.Percent, v)
	}
}

func TestARunningScrubIsSeen(t *testing.T) {
	p := parseScrubStatus(btrfsOut(t, "6.14", "scrub-running.txt"))
	assert.Assert(t, p.Running)
	assert.Equal(t, "scrub", p.Action)
	assert.Equal(t, 0.0, p.Percent)
	p = parseScrubStatus("UUID: x\nScrub started:    Wed Dec  2 21:44:19 2026\nStatus:           running\nBytes scrubbed:   1.00GiB  (25.50%)\n")
	assert.Assert(t, p.Running)
	assert.Equal(t, 25.5, p.Percent)
}

func TestACancelledScrubIsNotRunning(t *testing.T) {
	p := parseScrubStatus(btrfsOut(t, "6.14", "scrub-cancelled.txt"))
	assert.Assert(t, !p.Running)
	assert.Equal(t, "aborted", p.Status)
}

func TestARunningBalanceSaysHowFarItIs(t *testing.T) {
	p := parseBalanceStatus(btrfsOut(t, "6.14", "balance-running.txt"))
	assert.Assert(t, p.Running)
	assert.Equal(t, "balance", p.Action)
	assert.Equal(t, 0.0, p.Percent)
	p = parseBalanceStatus("Balance on '/mnt/d' is running\n3 out of about 8 chunks balanced (4 considered),  62% left\n")
	assert.Equal(t, 38.0, p.Percent)
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
