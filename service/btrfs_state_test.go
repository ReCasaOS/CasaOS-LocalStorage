package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"
)

func btrfsStateIn(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	saved := btrfsDir
	btrfsDir = func() string { return dir }
	t.Cleanup(func() { btrfsDir = saved })
	return dir
}

func TestAMissingStateFileIsNoMirror(t *testing.T) {
	btrfsStateIn(t)
	state, err := loadBtrfsState()
	assert.NilError(t, err)
	assert.Assert(t, is.Len(state, 0))
}

func TestTheStateIsWrittenWhole(t *testing.T) {
	dir := btrfsStateIn(t)
	when := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	want := map[string]btrfsMirror{
		"f7820445-47bc-4dfb-84a1-893dabcb1598": {
			UUID:    "f7820445-47bc-4dfb-84a1-893dabcb1598",
			Profile: "raid1",
			Devices: map[int]btrfsDeviceInfo{
				1: {Disk: "sdb", Model: "WDC WD40EFRX", Serial: "WD-1", Size: 4000787030016},
				2: {Disk: "sdc", Model: "ST4000VN008", Serial: "ZDH2", Size: 4000787030016},
			},
			Baseline:  map[int]int64{1: 0, 2: 3},
			ScrubHour: 3,
			LastScrub: when,
		},
	}
	assert.NilError(t, saveBtrfsState(want))
	got, err := loadBtrfsState()
	assert.NilError(t, err)
	assert.DeepEqual(t, want, got)
	left, _ := filepath.Glob(filepath.Join(dir, "*.tmp*"))
	assert.Assert(t, is.Len(left, 0))
	raw, err := os.ReadFile(filepath.Join(dir, "btrfs.json"))
	assert.NilError(t, err)
	assert.Assert(t, is.Contains(string(raw), `"scrub_hour"`))
}

func TestABrokenStateFileIsAnError(t *testing.T) {
	dir := btrfsStateIn(t)
	path := filepath.Join(dir, "btrfs.json")
	assert.NilError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	_, err := loadBtrfsState()
	assert.Assert(t, err != nil)
	raw, _ := os.ReadFile(path)
	assert.Equal(t, "{not json", string(raw))
}
