package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"golang.org/x/sys/unix"
)

// The part of an ext2/3/4 filesystem kept for root (tune2fs -m), changed on a mounted data disk. See ReCasaOS/CasaOS#331.
//
// tune2fs writes one field of the superblock: no file moves and nothing is unmounted. What could go wrong is changing the wrong filesystem, so the caller
// names it by its UUID, the box finds the device itself, and anything the system runs from is refused.

// Why the reserve of a filesystem is not changed, as the dashboard is told.
const (
	Ext4NotExt      = "not_ext"      // not ext2, ext3 or ext4
	Ext4System      = "system"       // the system disk, or a filesystem mounted where the system lives
	Ext4NotData     = "not_data"     // not mounted under /media or /mnt
	Ext4ReadOnly    = "read_only"    // mounted read-only, which is also what an error on the disk does
	Ext4Ambiguous   = "ambiguous"    // two devices carry this UUID (a cloned disk)
	Ext4Unreadable  = "unreadable"   // the mounts of the device could not be read
	Ext4SnapRAIDJob = "snapraid_job" // SnapRAID is working on this disk
	Ext4Busy        = "busy"         // another operation works on this disk
)

var (
	// ErrExt4Percent: only the values of Ext4ReservedPercents are taken.
	ErrExt4Percent = errors.New("the reserved percentage must be 0, 1, 2 or 5")
	// ErrExt4NoVolume: no mounted filesystem of this box has this UUID.
	ErrExt4NoVolume = errors.New("no mounted filesystem has this UUID")
	// ErrExt4Refused: the reserve is not changed; Ext4Refusal says why.
	ErrExt4Refused = errors.New("the reserved space of this filesystem cannot be changed")
)

// Ext4Refusal is ErrExt4Refused with its reason, one of the Ext4* words.
type Ext4Refusal string

func (r Ext4Refusal) Error() string { return ErrExt4Refused.Error() + ": " + string(r) }
func (r Ext4Refusal) Unwrap() error { return ErrExt4Refused }

// Ext4ReservedPercents are the shares that can be asked for.
var Ext4ReservedPercents = []int{0, 1, 2, 5}

var ext4UUID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// ext4SystemDirs is where the system lives: a filesystem mounted on one of them, or below, keeps its reserve. The two of /media are the halves of an overlay
// root (overlayroot).
var ext4SystemDirs = []string{"/media/root-ro", "/media/root-rw", "/boot", "/efi", "/etc", "/home", "/opt", "/root", "/tmp", "/usr", "/var"}

var ext4DataDirs = []string{"/media", "/mnt"}

// Ext4Run runs tune2fs, Ext4Mounts reads the mounts of a device: vars for the tests.
var (
	Ext4Run    = zfsExec
	Ext4Mounts = readDeviceMounts
)

// DeviceMount is one place a device is mounted.
type DeviceMount struct {
	Point    string
	ReadOnly bool
}

// readDeviceMounts is every place the block device at path is mounted: lsblk names only one of them.
func readDeviceMounts(path string) ([]DeviceMount, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode()&os.ModeDevice == 0 {
		return nil, fmt.Errorf("%s is not a block device", path)
	}
	text, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	device := uint64(stat.Rdev)
	return parseDeviceMounts(string(text), fmt.Sprintf("%d:%d", unix.Major(device), unix.Minor(device))), nil
}

// parseDeviceMounts: "36 35 98:0 /root /mnt/point opts ... - fstype source superopts". The filesystem is read-only when its superopts say so, whatever
// the options of one mount.
func parseDeviceMounts(text, device string) []DeviceMount {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var mounts []DeviceMount
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[2] != device {
			continue
		}
		readOnly := slices.Contains(strings.Split(fields[len(fields)-1], ","), "ro")
		mounts = append(mounts, DeviceMount{Point: unescape.Replace(fields[4]), ReadOnly: readOnly})
	}
	return mounts
}

func isExt(fsType string) bool { return fsType == "ext2" || fsType == "ext3" || fsType == "ext4" }

func underAny(point string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(dir string) bool { return point == dir || strings.HasPrefix(point, dir+"/") })
}

// Ext4ReservedRefusal says why the reserve of a volume of device is not changed, or "" when it can be. It reads no disk.
func Ext4ReservedRefusal(device StorageDevice, volume model.LSBLKModel) string {
	if !isExt(volume.FsType) {
		return Ext4NotExt
	}
	if device.System {
		return Ext4System
	}
	if !ext4UUID.MatchString(volume.UUID) {
		return Ext4Unreadable
	}
	mounts, err := Ext4Mounts(volume.Path)
	if err != nil || len(mounts) == 0 {
		return Ext4Unreadable
	}
	data := false
	for _, mount := range mounts {
		if mount.Point == "/" || underAny(mount.Point, ext4SystemDirs) {
			return Ext4System
		}
		data = data || underAny(mount.Point, ext4DataDirs)
	}
	if !data {
		return Ext4NotData
	}
	if slices.ContainsFunc(mounts, func(m DeviceMount) bool { return m.ReadOnly }) {
		return Ext4ReadOnly
	}
	return ""
}

// snapraidWorksOn says whether an action of SnapRAID is at work and the device is one of its disks, wherever else it is mounted.
func snapraidWorksOn(path string) bool {
	if !snapraidRunning() {
		return false
	}
	mounts, err := Ext4Mounts(path)
	return err != nil || slices.ContainsFunc(mounts, func(m DeviceMount) bool { return SnapRAIDUses(m.Point) })
}

// Ext4ReservedVolume finds the mounted filesystem with this UUID among the storages and says whether its reserve can be changed. It answers the device the
// filesystem is on and the disk, or the array, that holds it.
func Ext4ReservedVolume(uuid string, devices []StorageDevice) (volume, disk string, err error) {
	if !ext4UUID.MatchString(uuid) {
		return "", "", ErrExt4NoVolume
	}
	refusal := ""
	for _, device := range devices {
		for _, v := range device.Volumes {
			if !strings.EqualFold(v.UUID, uuid) || v.Path == "" {
				continue
			}
			if volume != "" && volume != v.Path {
				return "", "", Ext4Refusal(Ext4Ambiguous)
			}
			volume, disk = v.Path, device.Disk.Path
			if r := Ext4ReservedRefusal(device, v); r != "" {
				refusal = r
			} else if refusal == "" && snapraidWorksOn(v.Path) {
				refusal = Ext4SnapRAIDJob
			}
		}
	}
	if volume == "" {
		return "", "", ErrExt4NoVolume
	}
	if refusal != "" {
		return "", "", Ext4Refusal(refusal)
	}
	return volume, disk, nil
}

// SetExt4Reserved makes the filesystem on the device at path, as Ext4ReservedVolume answered it, keep percent of its blocks for root. It stays mounted. The caller keeps
// other operations off the disk meanwhile.
func SetExt4Reserved(path string, percent int) error {
	if !slices.Contains(Ext4ReservedPercents, percent) {
		return ErrExt4Percent
	}
	// no time-out, as for the RAID commands: a disk that slept takes seconds to answer, and a write is not cut
	if _, err := Ext4Run(context.Background(), "tune2fs", "-m", strconv.Itoa(percent), path); err != nil {
		return fmt.Errorf("changing the reserved space of %s: %w", path, err)
	}
	return nil
}
