package service

import (
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/common"
	"go.uber.org/zap"
)

// The monthly scrub of each Btrfs mirror ReCasaOS made: at its hour, when the last one is 30 days old, never while the box does another long job on a mirror
// (a replace, a balance, a scrub), one mirror at a time. A scrub that repaired errors says so; one that could not repair them says it louder. After a scrub
// that left nothing to repair, the error counters of each disk are the new normal.

var ErrBtrfsScrubHour = errors.New("the hour of the scrub is 0 to 23")

const btrfsScrubEvery = 30 * 24 * time.Hour

// btrfsNotify tells the dashboard about a scrub (level warning or danger), a var for the tests.
var btrfsNotify = func(level, text string) {
	message := map[string]interface{}{"data": map[string]interface{}{"level": level, "message": text}}
	if err := MyService.Notify().SendNotify(common.ServiceName+":raid", message); err != nil {
		logger.Error("error when sending notification", zap.Error(err), zap.String("message", text))
	}
}

// btrfsScrubbing is set while a scheduled scrub runs: the next hour does not start another.
var btrfsScrubbing atomic.Bool

// RunBtrfsSchedule is called every hour.
func RunBtrfsSchedule(now time.Time) {
	if !hasBtrfs() || btrfsScrubbing.Load() {
		return
	}
	arrays := BtrfsArrays()
	for _, a := range arrays {
		if a.Action != "idle" {
			return
		}
	}
	for _, a := range arrays {
		if !a.Managed || a.State == "inactive" || a.ScrubHour == nil || *a.ScrubHour != now.Hour() {
			continue
		}
		if a.LastScrub != nil && now.Sub(*a.LastScrub) < btrfsScrubEvery {
			continue
		}
		uuid, _, ok := btrfsStateOf(a)
		if !ok {
			continue
		}
		mount := a.Path
		btrfsScrubbing.Store(true)
		btrfsGo(func() {
			defer btrfsScrubbing.Store(false)
			if err := raidRun("btrfs", "scrub", "start", "-B", mount); err != nil {
				logger.Error("the monthly scrub of a Btrfs mirror failed", zap.Error(err), zap.String("mount", mount))
			}
			NoteBtrfsScrubEnd(uuid, mount, now)
		})
		return
	}
}

// NoteBtrfsScrubEnd reads how the scrub of the mirror ended and keeps it.
func NoteBtrfsScrubEnd(uuid, mount string, now time.Time) {
	out, _ := btrfsOutput("btrfs", "scrub", "status", mount)
	p := parseScrubStatus(out)
	if p.Status != "finished" {
		return
	}
	name := "btrfs-" + uuid[:min(8, len(uuid))]
	switch {
	case p.Uncorrectable > 0:
		btrfsNotify("danger", fmt.Sprintf("The check of the RAID %s found %d errors it could not repair", name, p.Uncorrectable))
	case p.Errors > 0:
		btrfsNotify("warning", fmt.Sprintf("The check of the RAID %s repaired %d errors from the other copy", name, p.Errors))
	}
	var errs map[int]int64
	if p.Uncorrectable == 0 {
		stats, _ := btrfsOutput("btrfs", "device", "stats", mount)
		show, _ := btrfsOutput("btrfs", "filesystem", "show", "--raw", mount)
		var devs []btrfsDevice
		if fs := parseBtrfsShow(show); len(fs) == 1 {
			devs = fs[0].Devices
		}
		errs = parseBtrfsStats(stats, devs)
	}
	if err := updateBtrfsState(uuid, func(m *btrfsMirror) {
		m.LastScrub = now
		for devid, n := range errs {
			m.Baseline[devid] = n
		}
	}); err != nil {
		logger.Error("error when keeping the end of a scrub", zap.Error(err), zap.String("mirror", uuid))
	}
}

// SetBtrfsScrubHour sets the hour of a mirror's monthly scrub.
func SetBtrfsScrubHour(array RAIDArray, hour int) error {
	if hour < 0 || hour > 23 {
		return ErrBtrfsScrubHour
	}
	uuid, _, ok := btrfsStateOf(array)
	if !array.Managed || !ok {
		return ErrRAIDNotManaged
	}
	return updateBtrfsState(uuid, func(m *btrfsMirror) { m.ScrubHour = hour })
}
