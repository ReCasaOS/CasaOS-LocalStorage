package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
)

const ext4TestUUID = "0f3a1c2e-1111-2222-3333-444455556666"

// ext4Fake answers the mounts of each device and records what is run.
func ext4Fake(t *testing.T, mounts map[string][]DeviceMount, fail error) *[]string {
	t.Helper()
	ran := []string{}
	run, read := Ext4Run, Ext4Mounts
	Ext4Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		ran = append(ran, strings.Join(append([]string{name}, args...), " "))
		return nil, fail
	}
	Ext4Mounts = func(path string) ([]DeviceMount, error) {
		if m, ok := mounts[path]; ok {
			return m, nil
		}
		return nil, errors.New("no such device")
	}
	t.Cleanup(func() { Ext4Run, Ext4Mounts = run, read })
	return &ran
}

func ext4Device(disk, path, mount string) StorageDevice {
	return StorageDevice{Disk: model.LSBLKModel{Path: disk}, Volumes: []model.LSBLKModel{{Path: path, MountPoint: mount, FsType: "ext4", UUID: ext4TestUUID}}}
}

func TestExt4ReservedVolumeLeavesAloneWhatIsNoDataDisk(t *testing.T) {
	data := []DeviceMount{{Point: "/media/Data1"}}
	cases := map[string]struct {
		change func(*StorageDevice)
		mounts []DeviceMount
		want   string
	}{
		"a data disk":                        {mounts: data},
		"a data disk also seen elsewhere":    {mounts: []DeviceMount{{Point: "/media/Data1"}, {Point: "/DATA/films"}}},
		"another filesystem":                 {mounts: data, change: func(d *StorageDevice) { d.Volumes[0].FsType = "xfs" }, want: Ext4NotExt},
		"on the system disk":                 {mounts: data, change: func(d *StorageDevice) { d.System = true }, want: Ext4System},
		"the root filesystem":                {mounts: []DeviceMount{{Point: "/"}, {Point: "/media/x"}}, want: Ext4System},
		"docker lives on it":                 {mounts: []DeviceMount{{Point: "/media/x"}, {Point: "/var/lib/docker"}}, want: Ext4System},
		"the writable half of an overlay":    {mounts: []DeviceMount{{Point: "/media/root-rw"}}, want: Ext4System},
		"/home of another disk":              {mounts: []DeviceMount{{Point: "/home"}}, want: Ext4System},
		"a name that only starts like /mnt":  {mounts: []DeviceMount{{Point: "/mnt2/x"}}, want: Ext4NotData},
		"mounted read-only":                  {mounts: []DeviceMount{{Point: "/media/Data1", ReadOnly: true}}, want: Ext4ReadOnly},
		"not mounted any more":               {mounts: []DeviceMount{}, want: Ext4Unreadable},
		"a name that only starts like /boot": {mounts: []DeviceMount{{Point: "/bootleg"}, {Point: "/mnt/a"}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ext4Fake(t, map[string][]DeviceMount{"/dev/sdb1": c.mounts}, nil)
			device := ext4Device("/dev/sdb", "/dev/sdb1", "/media/Data1")
			if c.change != nil {
				c.change(&device)
			}
			volume, disk, err := Ext4ReservedVolume(strings.ToUpper(ext4TestUUID), []StorageDevice{device})
			var refusal Ext4Refusal
			errors.As(err, &refusal)
			if string(refusal) != c.want {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if c.want == "" && (volume != "/dev/sdb1" || disk != "/dev/sdb") {
				t.Fatalf("%s on %s", volume, disk)
			}
			if c.want != "" && volume != "" {
				t.Fatalf("a refused filesystem still gives its device: %s", volume)
			}
		})
	}
}

func TestExt4ReservedVolumeNeedsOneFilesystemOfThatName(t *testing.T) {
	data := []DeviceMount{{Point: "/media/Data1"}}
	ext4Fake(t, map[string][]DeviceMount{"/dev/sdb1": data, "/dev/sdc1": data}, nil)
	b, c := ext4Device("/dev/sdb", "/dev/sdb1", "/media/Data1"), ext4Device("/dev/sdc", "/dev/sdc1", "/media/clone")

	if _, _, err := Ext4ReservedVolume(ext4TestUUID, []StorageDevice{b, c}); !errors.Is(err, Ext4Refusal(Ext4Ambiguous)) {
		t.Errorf("a cloned disk: %v", err)
	}
	for _, uuid := range []string{"", "/dev/sdb1", "-m", "ffffffff-1111-2222-3333-444455556666"} {
		if _, _, err := Ext4ReservedVolume(uuid, []StorageDevice{b}); !errors.Is(err, ErrExt4NoVolume) {
			t.Errorf("%q: %v", uuid, err)
		}
	}
}

// A disk SnapRAID works on is left alone until it is done, also when lsblk names another of its mounts.
func TestExt4ReservedVolumeWaitsForSnapRAID(t *testing.T) {
	dir := snapraidDir
	tmp := t.TempDir()
	snapraidDir = func() string { return tmp }
	t.Cleanup(func() { snapraidDir = dir })
	if err := saveSnapRAID(snapraidFile{Config: SnapRAIDConfig{Data: []SnapRAIDDisk{{Name: "d1", Path: "/media/Data1"}}, Parity: []string{"/media/Parity1"}}}); err != nil {
		t.Fatal(err)
	}
	ext4Fake(t, map[string][]DeviceMount{"/dev/sdb1": {{Point: "/DATA/films"}, {Point: "/media/Parity1"}}}, nil)
	devices := []StorageDevice{ext4Device("/dev/sdb", "/dev/sdb1", "/DATA/films")}

	if _, _, err := beginSnapRAIDJob("sync"); err != nil {
		t.Fatal(err)
	}
	_, _, err := Ext4ReservedVolume(ext4TestUUID, devices)
	endSnapRAIDJob()
	if !errors.Is(err, Ext4Refusal(Ext4SnapRAIDJob)) {
		t.Errorf("during a sync: %v", err)
	}
	if _, _, err := Ext4ReservedVolume(ext4TestUUID, devices); err != nil {
		t.Errorf("after it: %v", err)
	}
}

func TestSetExt4ReservedRunsTune2fsForTheListedValuesOnly(t *testing.T) {
	ran := ext4Fake(t, nil, nil)
	for _, percent := range []int{-1, 3, 50, 100} {
		if err := SetExt4Reserved("/dev/sdb1", percent); !errors.Is(err, ErrExt4Percent) {
			t.Errorf("%d: %v", percent, err)
		}
	}
	for _, percent := range Ext4ReservedPercents {
		if err := SetExt4Reserved("/dev/sdb1", percent); err != nil {
			t.Errorf("%d: %v", percent, err)
		}
	}
	want := []string{"tune2fs -m 0 /dev/sdb1", "tune2fs -m 1 /dev/sdb1", "tune2fs -m 2 /dev/sdb1", "tune2fs -m 5 /dev/sdb1"}
	if !reflect.DeepEqual(*ran, want) {
		t.Errorf("ran %q", *ran)
	}

	ext4Fake(t, nil, errors.New("tune2fs: refused"))
	if err := SetExt4Reserved("/dev/sdb1", 1); err == nil || errors.Is(err, ErrExt4Refused) {
		t.Errorf("a failure of tune2fs: %v", err)
	}
}

func TestParseDeviceMountsFindsEveryMountOfADevice(t *testing.T) {
	text := `36 35 8:17 / /media/My\040Disk rw,relatime shared:1 - ext4 /dev/sdb1 rw
37 35 8:17 /docker /var/lib/docker ro,relatime - ext4 /dev/sdb1 rw
38 35 8:33 / /mnt/broken rw,relatime shared:2 master:1 - ext4 /dev/sdc1 ro,errors=remount-ro
39 35 8:1 / / rw - ext4 /dev/sda1 rw`
	got := parseDeviceMounts(text, "8:17")
	if want := []DeviceMount{{Point: "/media/My Disk"}, {Point: "/var/lib/docker"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if got := parseDeviceMounts(text, "8:33"); len(got) != 1 || !got[0].ReadOnly {
		t.Errorf("a filesystem its errors made read-only: %+v", got)
	}
	if got := parseDeviceMounts(text, "8:3"); got != nil {
		t.Errorf("8:3 is not 8:33: %+v", got)
	}
}

// The real thing, for a machine that can mount: RECASAOS_EXT4_REAL=1, as root, with e2fsprogs. An ext4 image made with 5 %, mounted under /mnt, goes to each
// value while mounted, its files unchanged.
func TestExt4ReservedOnARealFilesystem(t *testing.T) {
	if os.Getenv("RECASAOS_EXT4_REAL") == "" {
		t.Skip("RECASAOS_EXT4_REAL is not set")
	}
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	image := filepath.Join(t.TempDir(), "disk.img")
	run("truncate", "-s", "512M", image)
	run("mkfs.ext4", "-q", "-m", "5", "-U", ext4TestUUID, image)
	loop := run("losetup", "-f", "--show", image)
	t.Cleanup(func() { _ = exec.Command("losetup", "-d", loop).Run() })
	point, err := os.MkdirTemp("/mnt", "ext4-reserved-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(point) })
	run("mount", loop, point)
	t.Cleanup(func() { _ = exec.Command("umount", point).Run() })
	witness := filepath.Join(point, "witness")
	if err := os.WriteFile(witness, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	devices := []StorageDevice{ext4Device(loop, loop, point)}
	reserved := func() (string, string) {
		blocks := strings.Fields(run("stat", "-f", "-c", "%b %f %a", point))
		for _, line := range strings.Split(run("dumpe2fs", "-h", loop), "\n") {
			if value, ok := strings.CutPrefix(line, "Reserved block count:"); ok {
				return strings.TrimSpace(value), strings.Join(blocks[1:], " ")
			}
		}
		t.Fatal("no reserved block count")
		return "", ""
	}
	count, statfs := reserved()
	t.Logf("5 %% at first: reserved blocks %s, free and available %s", count, statfs)
	for _, percent := range []int{0, 1, 2, 5} {
		path, _, err := Ext4ReservedVolume(ext4TestUUID, devices)
		if err != nil {
			t.Fatal(err)
		}
		if err := SetExt4Reserved(path, percent); err != nil {
			t.Fatal(err)
		}
		count, statfs := reserved()
		t.Logf("%d %%: reserved blocks %s, free and available %s", percent, count, statfs)
		if (percent == 0) != (count == "0") {
			t.Errorf("%d %%: %s blocks reserved", percent, count)
		}
		// what people gain is in statfs at once, without mounting again; ext4 keeps up to 4096 blocks more for itself at any percentage
		free, available, _ := strings.Cut(statfs, " ")
		f, _ := strconv.Atoi(free)
		a, _ := strconv.Atoi(available)
		r, _ := strconv.Atoi(count)
		if own := f - a - r; own < 0 || own > 4096 {
			t.Errorf("%d %%: free %d, available %d, reserved %d", percent, f, a, r)
		}
	}
	if kept, err := os.ReadFile(witness); err != nil || string(kept) != "kept" {
		t.Errorf("the file: %q, %v", kept, err)
	}
	run("mount", "-o", "remount,ro", point)
	if _, _, err := Ext4ReservedVolume(ext4TestUUID, devices); !errors.Is(err, Ext4Refusal(Ext4ReadOnly)) {
		t.Errorf("read-only: %v", err)
	}
	run("umount", point)
	run("fsck.ext4", "-fn", loop)
}
