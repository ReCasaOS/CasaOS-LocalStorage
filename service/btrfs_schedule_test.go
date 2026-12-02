package service

import (
	"testing"
	"time"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

// scheduleFake is a box with our mirror, mounted, its scrubs answered by scrubStatus; it records the notices.
func scheduleFake(t *testing.T, scrubStatus string, lastScrub time.Time) (*[]string, *[]string) {
	t.Helper()
	ran := manageFake(t, map[string]string{
		"btrfs filesystem show": btrfsOut(t, "6.14", "show-healthy.txt"),
		"btrfs filesystem df":   btrfsOut(t, "6.14", "df-healthy.txt"),
		"btrfs device stats":    btrfsOut(t, "6.14", "stats-errors.txt"),
		"btrfs scrub status":    scrubStatus,
	})
	assert.NilError(t, updateBtrfsState(testUUID, func(m *btrfsMirror) { m.ScrubHour, m.LastScrub = 3, lastScrub }))
	savedMount, savedNotify := btrfsMountOf, btrfsNotify
	btrfsMountOf = func(fs btrfsFS) string { return "/DATA/Data" }
	var notices []string
	btrfsNotify = func(level, text string) { notices = append(notices, level+": "+text) }
	t.Cleanup(func() { btrfsMountOf, btrfsNotify = savedMount, savedNotify })
	return ran, &notices
}

var night = time.Date(2026, 12, 3, 3, 0, 0, 0, time.Local)

func TestAMirrorIsScrubbedMonthlyAtItsHour(t *testing.T) {
	ran, _ := scheduleFake(t, btrfsOut(t, "6.14", "scrub-done-clean.txt"), night.AddDate(0, 0, -31))
	RunBtrfsSchedule(night.Add(-time.Hour))
	waitBtrfsJobs()
	assert.Assert(t, is.Len(writes(*ran), 0), "not at its hour")
	RunBtrfsSchedule(night)
	waitBtrfsJobs()
	assert.DeepEqual(t, []string{"btrfs scrub start -B /DATA/Data"}, writes(*ran))
}

func TestAMirrorScrubbedThisMonthIsLeftAlone(t *testing.T) {
	ran, _ := scheduleFake(t, btrfsOut(t, "6.14", "scrub-done-clean.txt"), night.AddDate(0, 0, -10))
	RunBtrfsSchedule(night)
	waitBtrfsJobs()
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestNoScrubDuringAReplace(t *testing.T) {
	ran, _ := scheduleFake(t, btrfsOut(t, "6.14", "scrub-none.txt"), time.Time{})
	saved := btrfsOutput
	btrfsOutput = func(name string, args ...string) (string, error) {
		if len(args) > 1 && args[0] == "replace" && args[1] == "status" {
			return btrfsOut(t, "6.14", "replace-running.txt"), nil
		}
		return saved(name, args...)
	}
	RunBtrfsSchedule(night)
	waitBtrfsJobs()
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestOneScrubAtATime(t *testing.T) {
	ran, _ := scheduleFake(t, btrfsOut(t, "6.14", "scrub-running.txt"), time.Time{})
	RunBtrfsSchedule(night)
	waitBtrfsJobs()
	assert.Assert(t, is.Len(writes(*ran), 0))
}

func TestACleanScrubMovesTheBaseline(t *testing.T) {
	_, notices := scheduleFake(t, btrfsOut(t, "6.14", "scrub-done-errors.txt"), time.Time{})
	NoteBtrfsScrubEnd(testUUID, "/DATA/Data", night)
	state, _ := loadBtrfsState()
	// the errors it found were corrected: they become the normal
	assert.Equal(t, int64(12800), state[testUUID].Baseline[2])
	assert.Assert(t, night.Equal(state[testUUID].LastScrub))
	assert.DeepEqual(t, []string{"warning: The check of the RAID btrfs-f7820445 repaired 12800 errors from the other copy"}, *notices)
}

func TestUncorrectableErrorsKeepTheBaseline(t *testing.T) {
	bad := "UUID: " + testUUID + "\nScrub started:    Wed Dec  2 21:44:33 2026\nStatus:           finished\nError summary:    csum=10\n  Corrected:      4\n  Uncorrectable:  6\n  Unverified:     0\n"
	_, notices := scheduleFake(t, bad, time.Time{})
	NoteBtrfsScrubEnd(testUUID, "/DATA/Data", night)
	state, _ := loadBtrfsState()
	assert.Equal(t, int64(0), state[testUUID].Baseline[2])
	assert.DeepEqual(t, []string{"danger: The check of the RAID btrfs-f7820445 found 6 errors it could not repair"}, *notices)
}

func TestTheScrubHourIsSet(t *testing.T) {
	manageFake(t, nil)
	fs, r := healthyReading(t)
	array := btrfsArray(fs, r, ours())
	assert.NilError(t, SetBtrfsScrubHour(array, 5))
	state, _ := loadBtrfsState()
	assert.Equal(t, 5, state[testUUID].ScrubHour)
	assert.ErrorIs(t, SetBtrfsScrubHour(array, 24), ErrBtrfsScrubHour)
	assert.ErrorIs(t, SetBtrfsScrubHour(btrfsArray(fs, r, nil), 5), ErrRAIDNotManaged)
}

func TestAMirrorSaysItsScrubHour(t *testing.T) {
	fs, r := healthyReading(t)
	st := ours()
	st.ScrubHour, st.LastScrub = 4, night
	a := btrfsArray(fs, r, st)
	assert.Equal(t, 4, *a.ScrubHour)
	assert.Equal(t, night, *a.LastScrub)
	assert.Assert(t, btrfsArray(fs, r, nil).ScrubHour == nil)
}
