package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/cache"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/sqlite"
	model2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
)

func TestHoldsMountableFilesystem(t *testing.T) {
	cases := map[string]struct {
		disk model.LSBLKModel
		want bool
	}{
		"blank":                          {model.LSBLKModel{}, false},
		"a partition with nothing":       {model.LSBLKModel{Children: []model.LSBLKModel{{}}}, false},
		"swap only":                      {model.LSBLKModel{Children: []model.LSBLKModel{{FsType: "swap"}}}, false},
		"xfs on the disk itself":         {model.LSBLKModel{FsType: "xfs"}, true},
		"partitioned since it was btrfs": {model.LSBLKModel{FsType: "btrfs", Children: []model.LSBLKModel{{}}}, false},
		"btrfs":                          {model.LSBLKModel{Children: []model.LSBLKModel{{FsType: "btrfs"}}}, true},
		"a Windows disk, as lsblk says":  {model.LSBLKModel{Children: []model.LSBLKModel{{}, {FsType: "ntfs"}}}, true},
	}
	for name, c := range cases {
		if got := HoldsMountableFilesystem(c.disk); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// What IsFormatSupported promises, the helper that ships must mount.
func TestTheHelperMountsWhatIsCalledMountable(t *testing.T) {
	logger.LogInitConsoleOnly()
	shell, err := filepath.Abs("../build/sysroot/usr/share/casaos/shell")
	if err != nil {
		t.Fatal(err)
	}
	previous := config.AppInfo.ShellPath
	config.AppInfo.ShellPath = shell
	t.Cleanup(func() { config.AppInfo.ShellPath = previous })

	for _, fsType := range []string{"vfat", "ext2", "ext3", "ext4", "exfat", "ntfs", "iso9660", "xfs", "btrfs"} {
		t.Run(fsType, func(t *testing.T) {
			if !IsFormatSupported(model.LSBLKModel{FsType: fsType}) {
				t.Error("not called mountable")
			}
			bin, work := t.TempDir(), t.TempDir()
			mounted := filepath.Join(work, "mounted")
			fakeTool(t, bin, "lsblk", "exit 0")
			fakeTool(t, bin, "blkid", "echo "+fsType)
			fakeTool(t, bin, "mount", `echo "$@" > "`+mounted+`"`)
			fakeTool(t, bin, "ntfs-3g", `echo "$@" > "`+mounted+`"`)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			if out, err := (&diskService{}).MountDisk("/dev/sdz1", filepath.Join(work, "Storage")); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if _, err := os.Stat(mounted); err != nil {
				t.Error("nothing was mounted")
			}
		})
	}
}

// The real thing, for a machine that can mount: RECASAOS_MOUNT_REAL=1, as root, with e2fsprogs, xfsprogs and btrfs-progs. A disk that comes from another machine
// is mounted by the helper that ships, its files unchanged; a mirror of two disks too, from one of them.
func TestKeptDataOnRealFilesystems(t *testing.T) {
	if os.Getenv("RECASAOS_MOUNT_REAL") == "" {
		t.Skip("RECASAOS_MOUNT_REAL is not set")
	}
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	logger.LogInitConsoleOnly()
	shell, err := filepath.Abs("../build/sysroot/usr/share/casaos/shell")
	if err != nil {
		t.Fatal(err)
	}
	previous := config.AppInfo.ShellPath
	config.AppInfo.ShellPath = shell
	t.Cleanup(func() { config.AppInfo.ShellPath = previous })

	for name, c := range map[string]struct {
		disks int
		mkfs  []string
	}{
		"ext4":         {1, []string{"mkfs.ext4", "-q"}},
		"xfs":          {1, []string{"mkfs.xfs", "-q"}},
		"btrfs":        {1, []string{"mkfs.btrfs", "-q"}},
		"btrfs mirror": {2, []string{"mkfs.btrfs", "-q", "-d", "raid1", "-m", "raid1"}},
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			var loops []string
			for i := 0; i < c.disks; i++ {
				image := filepath.Join(work, "disk"+string(rune('a'+i))+".img")
				run("truncate", "-s", "512M", image)
				loop := run("losetup", "-f", "--show", image)
				t.Cleanup(func() { _ = exec.Command("losetup", "-d", loop).Run() })
				loops = append(loops, loop)
			}
			run(c.mkfs[0], append(c.mkfs[1:], loops...)...)
			point := filepath.Join(work, "My Disk")
			if err := os.Mkdir(point, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = exec.Command("umount", point).Run() })
			run("mount", loops[0], point) // the machine it comes from
			if err := os.WriteFile(filepath.Join(point, "witness"), []byte("kept"), 0o600); err != nil {
				t.Fatal(err)
			}
			run("umount", point)

			if out, err := (&diskService{}).MountDisk(loops[0], point); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got, err := os.ReadFile(filepath.Join(point, "witness")); err != nil || string(got) != "kept" {
				t.Errorf("the file reads %q, %v", got, err)
			}
			for _, loop := range loops {
				// DeviceBusy is replaced in the tests: what it asks the kernel, asked here
				f, err := os.OpenFile(loop, os.O_RDONLY|syscall.O_EXCL, 0)
				if err == nil {
					_ = f.Close()
				}
				if !errors.Is(err, syscall.EBUSY) {
					t.Errorf("%s is mounted and would be offered as a free disk: %v", loop, err)
				}
			}
		})
	}
}

// What the box does at the next boots, for real: the storages come back with their files, on their mount point, whatever the disks are called; one that cannot be
// mounted is told and stays known; one that was removed stays out. lsblk (2.41 or later) is the real one, on the
// loop devices only, which it is made to call disks; a container has no udev to tell it the filesystems.
func TestKeptDataComesBackAtBoot(t *testing.T) {
	if os.Getenv("RECASAOS_MOUNT_REAL") == "" {
		t.Skip("RECASAOS_MOUNT_REAL is not set")
	}
	logger.LogInitConsoleOnly()
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	shell, err := filepath.Abs("../build/sysroot/usr/share/casaos/shell")
	if err != nil {
		t.Fatal(err)
	}
	savedShell, savedDB, savedService, savedCache := config.AppInfo.ShellPath, config.AppInfo.DBPath, MyService, Cache
	config.AppInfo.ShellPath, config.AppInfo.DBPath = shell, t.TempDir()
	t.Cleanup(func() {
		config.AppInfo.ShellPath, config.AppInfo.DBPath, MyService, Cache = savedShell, savedDB, savedService, savedCache
	})
	lsblk, err := exec.LookPath("lsblk")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fakeTool(t, bin, "lsblk", `case "$1" in -*) [ -z "$LIST_FAILS" ] || exit 1; set -- $LOOPS "$@";; esac; "`+lsblk+`" --properties-by blkid "$@" | sed 's/"type": *"loop"/"type":"disk"/'`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	for name, mkfs := range map[string][]string{
		"ext4":         {"mkfs.ext4", "-q"},
		"xfs":          {"mkfs.xfs", "-q"},
		"btrfs mirror": {"mkfs.btrfs", "-q", "-d", "raid1", "-m", "raid1"},
		// the one lsblk shows the mount on comes last in its list
		"btrfs mirror renamed": {"mkfs.btrfs", "-q", "-d", "raid1", "-m", "raid1"},
	} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			var loops []string
			disks := 1
			if strings.HasPrefix(name, "btrfs mirror") {
				disks = 2
			}
			for i := 0; i < disks; i++ {
				image := filepath.Join(work, "disk"+string(rune('a'+i))+".img")
				run("truncate", "-s", "512M", image)
				loop := run("losetup", "-f", "--show", image)
				t.Cleanup(func() { _ = exec.Command("losetup", "-d", loop).Run() })
				loops = append(loops, loop)
			}
			made := slices.Clone(loops)
			if name == "btrfs mirror renamed" {
				slices.Reverse(made)
			}
			run(mkfs[0], append(mkfs[1:], made...)...)
			point := filepath.Join(work, "Kept")
			if err := os.Mkdir(point, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = exec.Command("umount", point).Run() })
			run("mount", loops[0], point)
			if err := os.WriteFile(filepath.Join(point, "witness"), []byte("kept"), 0o600); err != nil {
				t.Fatal(err)
			}
			run("umount", point)

			Cache = cache.Init()
			disk := &diskService{db: sqlite.GetDBByFile(filepath.Join(work, "storage.db"))}
			MyService = &store{disk: disk}
			uuid := disk.GetDiskInfo(loops[0]).UUID
			if err := disk.SaveMountPointToDB(model2.Volume{UUID: uuid, MountPoint: point}); err != nil {
				t.Fatal(err)
			}
			known := func() string {
				t.Helper()
				volumes, err := disk.GetSerialAllFromDB()
				if err != nil || len(volumes) != 1 {
					t.Fatalf("the storages known: %v, %v", volumes, err)
				}
				return volumes[0].MountPoint
			}
			t.Setenv("LOOPS", strings.Join(loops, " "))
			for range 2 {
				if failed := disk.CheckSerialDiskMount(); len(failed) != 0 {
					t.Fatalf("not restored: %v", failed)
				}
				if got, err := os.ReadFile(filepath.Join(point, "witness")); err != nil || string(got) != "kept" {
					t.Fatalf("the file reads %q, %v", got, err)
				}
				if got := known(); got != point {
					t.Fatalf("recorded on %q, want %q", got, point)
				}
				run("umount", point)
			}

			config.AppInfo.ShellPath = t.TempDir() // no helper: nothing mounts
			failed := disk.CheckSerialDiskMount()
			config.AppInfo.ShellPath = shell
			if len(failed) == 0 {
				t.Error("a storage that did not mount is not told")
			}
			if got := known(); got != point {
				t.Errorf("after a boot that failed it is recorded on %q, want %q", got, point)
			}

			if disks == 2 { // its other disk, which lsblk shows unmounted, is removed while the filesystem stays mounted
				run("mount", loops[0], point)
				disk.RemoveLSBLKCache()
				other := loops[1] // the disk lsblk shows unmounted
				if disk.GetDiskInfo(other).MountPoint != "" {
					other = loops[0]
				}
				if err := disk.DeleteMountPointFromDB(other, ""); err != nil {
					t.Fatal(err)
				}
				if err := disk.DeleteMountPointFromDB(other, point); err != nil { // the storage named, through that disk
					t.Fatal(err)
				}
				if got := known(); got != point {
					t.Errorf("a mounted Btrfs forgotten through its other disk: %q", got)
				}
				t.Setenv("LIST_FAILS", "1")
				if err := disk.DeleteMountPointFromDB(other, point); err == nil {
					t.Error("the disks could not be listed: its storage said to be forgotten")
				}
				t.Setenv("LIST_FAILS", "")
				if got := known(); got != point {
					t.Errorf("a mounted Btrfs forgotten while the disks could not be listed: %q", got)
				}
				run("umount", point)
			}

			if err := disk.SaveMountPointToDB(model2.Volume{UUID: "another", MountPoint: "/media/Another"}); err != nil {
				t.Fatal(err)
			}
			if err := disk.DeleteMountPointFromDB(loops[0], point); err != nil {
				t.Fatal(err)
			}
			if err := disk.DeleteMountPointFromDB("/dev/not-there", "/media/Another"); err == nil {
				t.Error("a device that cannot be read: its storage said to be forgotten")
			}
			blank := filepath.Join(work, "blank.img") // read, but with no filesystem: no UUID to match
			run("truncate", "-s", "64M", blank)
			blankLoop := run("losetup", "-f", "--show", blank)
			t.Cleanup(func() { _ = exec.Command("losetup", "-d", blankLoop).Run() })
			if err := disk.DeleteMountPointFromDB(blankLoop, "/media/Another"); err != nil {
				t.Fatal(err)
			}
			if got := known(); got != "/media/Another" {
				t.Errorf("removing the storage left %q", got)
			}
		})
	}
}
