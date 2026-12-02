//go:build btrfsreal

// The cycle of a Btrfs mirror on a real kernel: loop devices, btrfs-progs, parted, run as root in a privileged container (go test -tags btrfsreal ./service
// -run Real). Made, listed, a disk lost, mounted degraded, the disk replaced, the copies made whole again, checked; the data read back the same.
package service

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"gotest.tools/v3/assert"
)

func sh(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	assert.NilError(t, err, "%s %v: %s", name, args, out)
	return strings.TrimSpace(string(out))
}

func loopDisk(t *testing.T, dir, name string) model.LSBLKModel {
	t.Helper()
	img := filepath.Join(dir, name+".img")
	sh(t, "truncate", "-s", "1200M", img)
	dev := sh(t, "losetup", "-P", "-f", "--show", img)
	return model.LSBLKModel{Name: strings.TrimPrefix(dev, "/dev/"), Path: dev, Type: "disk", Size: 1200 << 20, Model: "loop " + name, Serial: name}
}

func fileSum(t *testing.T, path string) string {
	t.Helper()
	sh(t, "sync")
	_ = os.WriteFile("/proc/sys/vm/drop_caches", []byte("3"), 0o200)
	f, err := os.Open(path)
	assert.NilError(t, err)
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	assert.NilError(t, err)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func onlyMirror(t *testing.T) RAIDArray {
	t.Helper()
	arrays := BtrfsArrays()
	assert.Equal(t, 1, len(arrays), "%+v", arrays)
	return arrays[0]
}

func TestRealMirrorCycle(t *testing.T) {
	logger.LogInitConsoleOnly()
	imgs := os.Getenv("BTRFS_IMGS")
	if imgs == "" {
		imgs = t.TempDir()
	}
	btrfsStateIn(t)
	savedRun, savedWait := raidRun, btrfsPollWait
	raidRun = func(name string, args ...string) error {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	btrfsPollWait = func() { time.Sleep(time.Second) }
	t.Cleanup(func() { raidRun, btrfsPollWait = savedRun, savedWait })

	a, b, c := loopDisk(t, imgs, "a"), loopDisk(t, imgs, "b"), loopDisk(t, imgs, "c")
	t.Cleanup(func() {
		_ = exec.Command("umount", "/mnt/proof").Run()
		for _, d := range []model.LSBLKModel{a, b, c} {
			_ = exec.Command("losetup", "-d", d.Path).Run()
		}
	})

	// made, mounted as LocalStorage mounts a storage, listed
	member, err := CreateBtrfsMirror([]model.LSBLKModel{a, b}, "Proof")
	assert.NilError(t, err)
	assert.Equal(t, a.Path+"p1", member)
	sh(t, "mkdir", "-p", "/mnt/proof")
	plain := func(path, mountPoint string) error {
		out, err := exec.Command("mount", path, mountPoint).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	degraded, err := mountBtrfs(member, "/mnt/proof", plain)
	assert.NilError(t, err)
	assert.Assert(t, !degraded)
	m := onlyMirror(t)
	assert.Equal(t, "ok", m.State)
	assert.Equal(t, "raid1", m.Level)
	assert.Assert(t, m.Managed)
	assert.Equal(t, "/mnt/proof", m.Path)
	sh(t, "dd", "if=/dev/urandom", "of=/mnt/proof/proof.bin", "bs=1M", "count=64", "status=none")
	want := fileSum(t, "/mnt/proof/proof.bin")

	// a disk lost: the mirror mounts degraded, says which disk it lost
	sh(t, "umount", "/mnt/proof")
	sh(t, "losetup", "-d", b.Path)
	_ = exec.Command("btrfs", "device", "scan", "--forget").Run()
	degraded, err = mountBtrfs(member, "/mnt/proof", plain)
	assert.NilError(t, err)
	assert.Assert(t, degraded)
	m = onlyMirror(t)
	assert.Equal(t, "degraded", m.State)
	assert.Equal(t, 1, m.Missing)
	var lost RAIDMember
	for _, mem := range m.Members {
		if mem.State == "missing" {
			lost = mem
		}
	}
	assert.Equal(t, b.Name, lost.Disk)
	assert.Equal(t, want, fileSum(t, "/mnt/proof/proof.bin"))
	// written with one disk: chunks of one copy
	sh(t, "dd", "if=/dev/urandom", "of=/mnt/proof/after.bin", "bs=1M", "count=300", "status=none")
	after := fileSum(t, "/mnt/proof/after.bin")

	// the third disk takes the place of the lost one; the replace is followed, then the copies are made whole
	assert.NilError(t, AddBtrfsDisk(m, c))
	waitBtrfsJobs()
	for i := 0; i < 120; i++ {
		out, _ := btrfsOutput("btrfs", "balance", "status", "/mnt/proof")
		if p := parseBalanceStatus(out); !p.Running {
			break
		}
		time.Sleep(time.Second)
	}
	data, meta := parseBtrfsProfiles(sh(t, "btrfs", "filesystem", "df", "/mnt/proof"))
	assert.DeepEqual(t, []string{"raid1"}, data)
	assert.DeepEqual(t, []string{"raid1"}, meta)
	m = onlyMirror(t)
	assert.Equal(t, 0, m.Missing)
	// the degraded start was remembered, and the replace ended it: the mirror is whole and says so
	assert.Equal(t, "ok", m.State, m.Reason)
	state, _ := loadBtrfsState()
	for _, st := range state {
		assert.Equal(t, c.Name, st.Devices[lost.Slot].Disk)
	}

	// checked: a scrub on the real filesystem, nothing to repair
	assert.NilError(t, StartRAIDCheck(m))
	for i := 0; i < 120; i++ {
		if p := parseScrubStatus(sh(t, "btrfs", "scrub", "status", "/mnt/proof")); !p.Running {
			assert.Equal(t, int64(0), p.Uncorrectable)
			break
		}
		time.Sleep(time.Second)
	}
	assert.Equal(t, want, fileSum(t, "/mnt/proof/proof.bin"))
	assert.Equal(t, after, fileSum(t, "/mnt/proof/after.bin"))
	t.Logf("cycle done: %+v", onlyMirror(t))
}
