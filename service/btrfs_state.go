package service

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
)

// What LocalStorage keeps of each Btrfs mirror it made (btrfs.json beside snapraid.json): the disk each devid was, for the day it is gone and Btrfs only gives
// its number; the error counters held as normal, so that one old error does not mark a disk forever; and the monthly scrub. A Btrfs that is not in it was made
// by hand: it is read, never changed.

type btrfsDeviceInfo struct {
	Disk   string `json:"disk"`
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Size   int64  `json:"size"`
}

type btrfsMirror struct {
	UUID    string                  `json:"uuid"`
	Profile string                  `json:"profile"`
	Devices map[int]btrfsDeviceInfo `json:"devices"`
	// Baseline is, by devid, the sum of the counters of btrfs device stats held as normal: taken when the disk joins and after a scrub that left no error.
	Baseline  map[int]int64 `json:"baseline"`
	ScrubHour int           `json:"scrub_hour"`
	LastScrub time.Time     `json:"last_scrub"`
	// Degraded says the mirror ran without one of its disks (mounted degraded, or seen missing a disk): until a resync, a replace or the removal of
	// the missing disk, a disk that is there again may be behind, and data written meanwhile may have one copy.
	Degraded bool `json:"degraded"`
	// LastError is why the last job left running after an answer (a replace, a removal, a resync) did not end well; empty once one ends well.
	LastError string `json:"last_error,omitempty"`
	// ScrubErrors and ScrubUncorrectable are what the last scrub found: errors repaired from the other copy, errors it could not repair.
	ScrubErrors        int64 `json:"scrub_errors"`
	ScrubUncorrectable int64 `json:"scrub_uncorrectable"`
}

// Seams for the tests.
var btrfsDir = func() string { return config.AppInfo.DBPath }

// btrfsStateMu is held by whoever reads btrfs.json to write it back.
var btrfsStateMu sync.Mutex

func btrfsStatePath() string { return filepath.Join(btrfsDir(), "btrfs.json") }

// loadBtrfsState reads the mirrors by UUID; no file is no mirror. A file that cannot be read is an error, and is left as it is.
func loadBtrfsState() (map[string]btrfsMirror, error) {
	state := map[string]btrfsMirror{}
	data, err := os.ReadFile(btrfsStatePath())
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, err
	}
	return state, nil
}

// saveBtrfsState writes the whole file at once: a temporary file renamed over it, so that a power cut leaves the old one or the new one.
func saveBtrfsState(state map[string]btrfsMirror) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(btrfsDir(), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(btrfsDir(), "btrfs.json.tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), btrfsStatePath())
}
