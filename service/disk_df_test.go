package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"

	"gotest.tools/v3/assert"
)

// A df that exits 1 over one unreadable mount, as df does, still gives the system line;
// this was log.Fatal, which stopped the service.
func TestGetSystemDfReadsTheOutputOfADfThatExitsOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script named df")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"echo 'Filesystem Type 1024-blocks Used Available Capacity Mounted on'\n" +
		"echo '/dev/sda2 ext4 1000 400 600 40% /'\n" +
		"echo 'df: /mnt/dead: Transport endpoint is not connected' >&2\n" +
		"exit 1\n"
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "df"), []byte(script), 0o755))
	t.Setenv("PATH", dir)

	df, err := (&diskService{}).GetSystemDf()

	assert.NilError(t, err)
	assert.Equal(t, df.FileSystem, "/dev/sda2")
	assert.Equal(t, df.Used, "409600")
}

func TestGetSystemDfIsAnErrorWhenDfGivesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script named df")
	}
	dir := t.TempDir()
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "df"), []byte("#!/bin/sh\nexit 1\n"), 0o755))
	t.Setenv("PATH", dir)

	_, err := (&diskService{}).GetSystemDf()

	assert.Assert(t, err != nil)
}

// A hard NFS mount whose server is gone hangs df for good: GET /v1/storage never answered and each
// call left one more df behind. The df is cut off and killed, even with a child still holding its output.
func TestGetSystemDfCutsOffAHungDf(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script named df")
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	script := "#!/bin/sh\n" +
		"echo $$ > '" + pidFile + "'\n" +
		"/bin/sleep 10\n" + // a child, so the pipe stays held after df itself is killed
		"echo never\n"
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "df"), []byte(script), 0o755))
	t.Setenv("PATH", dir)
	saved := dfTimeout
	t.Cleanup(func() { dfTimeout = saved })
	dfTimeout = 300 * time.Millisecond

	start := time.Now()
	_, err := (&diskService{}).GetSystemDf()
	elapsed := time.Since(start)

	assert.Assert(t, errors.Is(err, context.DeadlineExceeded), "err: %v", err)
	assert.Assert(t, elapsed >= dfTimeout && elapsed < 6*time.Second, "took %s", elapsed)
	pid, readErr := os.ReadFile(pidFile)
	assert.NilError(t, readErr)
	_, statErr := os.Stat("/proc/" + strings.TrimSpace(string(pid)))
	assert.Assert(t, os.IsNotExist(statErr), "df %s still runs", strings.TrimSpace(string(pid)))
}

// The dashboard falls back to df when lsblk shows no mount point (overlay root).
func TestDfStatsReadsTheBytesOfTheSystemLine(t *testing.T) {
	got, ok := DfStats(model.DFDiskSpace{Blocks: "1024000", Used: "409600", Available: "614400"})
	assert.Assert(t, ok)
	assert.Equal(t, got, FilesystemStats{Size: 1024000, Avail: 614400, Used: 409600, MountCount: 1})

	_, ok = DfStats(model.DFDiskSpace{})
	assert.Assert(t, !ok)
}
