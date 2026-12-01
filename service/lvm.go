package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
)

// The room a volume group has left, and a logical volume taking it.
//
// Ubuntu Server installs on LVM and gives the root volume a part of the disk only: the rest is free in the volume group, where no storage list shows it. This
// reads the groups and the volumes (vgs, lvs, in JSON), says how much a mounted volume would gain, and extends it: lvextend, then resize2fs, as two steps of
// its own. Nothing here creates, removes or shrinks anything.

const lvmReadTimeout = 10 * time.Second

// Why a volume is not extended, as the dashboard is told.
const (
	LVMNothingToUse  = "nothing_to_use"  // no room in the group, and the filesystem already fills the volume
	LVMNotPlain      = "not_plain"       // striped, thin, cached, mirrored, a snapshot or the origin of one
	LVMGroupNotReady = "group_not_ready" // the group is partial, exported, read-only or shared
	LVMNotMounted    = "not_mounted"
	LVMFilesystem    = "filesystem" // not ext2, ext3 or ext4
	LVMUnreadable    = "unreadable" // an ext filesystem whose size on the volume could not be read
	LVMBusy          = "busy"       // an extension is running
)

var (
	// ErrLVMNoVolume: the path is not that of a logical volume lvs lists.
	ErrLVMNoVolume = errors.New("not a logical volume of this box")
	// ErrLVMRefused: the volume is not extended; LVMRefusal says why.
	ErrLVMRefused = errors.New("the volume cannot be extended")
)

// LVMRefusal is ErrLVMRefused with its reason, one of the LVM* words.
type LVMRefusal string

func (r LVMRefusal) Error() string { return ErrLVMRefused.Error() + ": " + string(r) }
func (r LVMRefusal) Unwrap() error { return ErrLVMRefused }

// LVMVolume is a logical volume and the room its group has for it.
type LVMVolume struct {
	// Path is the device as lsblk names it when it lists it, which is how a storage names its volume; as lvs names it otherwise.
	Path  string `json:"path"`
	Name  string `json:"name"`
	Group string `json:"group"`
	Size  uint64 `json:"size"`
	// GroupFree is what the group has not allocated; every volume of the group shows the same.
	GroupFree uint64 `json:"group_free"`
	// Room is what the volume would gain: GroupFree, and what its filesystem does not cover of it yet (an extension that stopped halfway).
	Room       uint64 `json:"room"`
	Extendable bool   `json:"extendable"`
	// Refusal says why not, when Extendable is false.
	Refusal string `json:"refusal,omitempty"`

	// device is the volume as lvs names it (lv_dm_path): what is run is named from it, never from a request.
	device string
}

// LVMState is what GET /v1/disks/lvm answers. Reason is tools_missing or failed when Available is false.
type LVMState struct {
	Available bool        `json:"available"`
	Reason    string      `json:"reason,omitempty"`
	Volumes   []LVMVolume `json:"volumes"`
}

// lvmHas says whether the tools are installed, a var for the tests.
var lvmHas = func() bool {
	for _, tool := range []string{"lvs", "vgs"} {
		if _, err := exec.LookPath(tool); err != nil {
			return false
		}
	}
	return true
}

// lvmExec runs a command without a shell, in English, and answers its output. A var for the tests.
var lvmExec = zfsExec

// lvmResolve follows the links of a device's name, a var for the tests.
var lvmResolve = filepath.EvalSymlinks

// lvmExtending lets one extension run at a time on the box.
var lvmExtending sync.Mutex

func lvmRun(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return lvmExec(ctx, name, args...)
}

// lvmReport is the JSON of vgs and lvs: numbers are strings, and newer versions add a "log" beside "report".
type lvmReport struct {
	Report []struct {
		VG []struct {
			Name string `json:"vg_name"`
			Free string `json:"vg_free"`
			Attr string `json:"vg_attr"`
		} `json:"vg"`
		LV []struct {
			Name   string `json:"lv_name"`
			Group  string `json:"vg_name"`
			Path   string `json:"lv_dm_path"`
			Size   string `json:"lv_size"`
			Layout string `json:"lv_layout"`
			Role   string `json:"lv_role"`
		} `json:"lv"`
	} `json:"report"`
}

// LVMOverview is the logical volumes of the box, each with the room it could take. lsblk reads the tree of block devices, which says where a volume is
// mounted and what filesystem it holds; a box without LVM does not read it.
func LVMOverview(lsblk func() []model.LSBLKModel) LVMState {
	if !lvmHas() {
		return LVMState{Reason: "tools_missing", Volumes: []LVMVolume{}}
	}
	volumes, err := lvmVolumes(lsblk)
	if err != nil {
		return LVMState{Reason: "failed", Volumes: []LVMVolume{}}
	}
	return LVMState{Available: true, Volumes: volumes}
}

// lvmVolumes reads the groups and the volumes, and the lsblk tree only when there is a volume: lvm2 is installed on many boxes that have no volume
// group, and they do not pay for a second lsblk (with the health of every disk) each time the storage manager opens.
func lvmVolumes(lsblk func() []model.LSBLKModel) ([]LVMVolume, error) {
	var groups, lvs lvmReport
	out, err := lvmRun(lvmReadTimeout, "vgs", "--reportformat", "json", "--units", "b", "--nosuffix", "-o", "vg_name,vg_free,vg_attr")
	if err == nil {
		err = json.Unmarshal(out, &groups)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the volume groups: %w", err)
	}
	out, err = lvmRun(lvmReadTimeout, "lvs", "--reportformat", "json", "--units", "b", "--nosuffix", "-o", "lv_name,vg_name,lv_dm_path,lv_size,lv_layout,lv_role")
	if err == nil {
		err = json.Unmarshal(out, &lvs)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the logical volumes: %w", err)
	}

	type group struct {
		free  uint64
		ready bool
	}
	byName := map[string]group{}
	for _, report := range groups.Report {
		for _, vg := range report.VG {
			free, _ := strconv.ParseUint(vg.Free, 10, 64)
			// vg_attr: writeable, resizeable, exported, partial, allocation policy, clustered or shared ("wz--n-")
			a := vg.Attr
			byName[vg.Name] = group{free: free, ready: len(a) >= 6 && a[0] == 'w' && a[1] == 'z' && a[2] == '-' && a[3] == '-' && a[5] == '-'}
		}
	}

	volumes := []LVMVolume{}
	var blk []model.LSBLKModel
	for _, report := range lvs.Report {
		if len(report.LV) > 0 {
			blk = lsblk()
			break
		}
	}
	for _, report := range lvs.Report {
		for _, lv := range report.LV {
			if lv.Path == "" {
				continue
			}
			size, _ := strconv.ParseUint(lv.Size, 10, 64)
			g := byName[lv.Group]
			v := LVMVolume{Path: lv.Path, Name: lv.Name, Group: lv.Group, Size: size, GroupFree: g.free, Room: g.free, device: lv.Path}
			node := lvmNode(blk, lv.Path)
			if node != nil {
				v.Path = node.Path
			}
			switch {
			// an allow-list: whatever LVM calls a kind of volume this does not know is not touched. A striped volume is left out too: it takes room
			// on every disk of its stripes at once, so what the group has left is not what it would gain
			case lv.Layout != "linear" || lv.Role != "public":
				v.Refusal = LVMNotPlain
			case !g.ready:
				v.Refusal = LVMGroupNotReady
			case node == nil || node.MountPoint == "" || node.MountPoint == "[SWAP]":
				v.Refusal = LVMNotMounted
			case node.FsType != "ext2" && node.FsType != "ext3" && node.FsType != "ext4":
				v.Refusal = LVMFilesystem
			default:
				covered, err := ext4Covers(lv.Path)
				switch {
				// not read: whether an extension stopped halfway is not known, and saying "nothing to use" would hide it
				case err != nil:
					v.Refusal = LVMUnreadable
				case covered < size:
					v.Room += size - covered
				}
				if v.Refusal == "" && v.Room == 0 {
					v.Refusal = LVMNothingToUse
				}
			}
			v.Extendable = v.Refusal == ""
			volumes = append(volumes, v)
		}
	}
	return volumes, nil
}

// lvmNode is the node of the lsblk tree at path, or nil. A volume on two disks is in the tree twice, the same both times.
func lvmNode(nodes []model.LSBLKModel, path string) *model.LSBLKModel {
	for i := range nodes {
		if nodes[i].Path != "" && sameDevice(nodes[i].Path, path) {
			return &nodes[i]
		}
		if found := lvmNode(nodes[i].Children, path); found != nil {
			return found
		}
	}
	return nil
}

// sameDevice says whether two paths are one device: the same name, or names of the same node (/dev/<group>/<volume> and /dev/mapper/... both lead to /dev/dm-N).
func sameDevice(a, b string) bool {
	if a == b {
		return true
	}
	ra, errA := lvmResolve(a)
	rb, errB := lvmResolve(b)
	return errA == nil && errB == nil && ra == rb
}

// ext4Covers is how many bytes of its device an ext2/3/4 filesystem covers. lsblk's fssize is no measure of it: it leaves out the inode tables and the
// journal, and is always under the size of the device.
func ext4Covers(path string) (uint64, error) {
	out, err := lvmRun(lvmReadTimeout, "dumpe2fs", "-h", path)
	if err != nil {
		return 0, err
	}
	covered := parseDumpe2fsCovers(string(out))
	if covered == 0 {
		return 0, errors.New("dumpe2fs: no block count")
	}
	return covered, nil
}

func parseDumpe2fsCovers(text string) uint64 {
	var count, size uint64
	for _, line := range strings.Split(text, "\n") {
		if value, ok := strings.CutPrefix(line, "Block count:"); ok {
			count, _ = strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		} else if value, ok := strings.CutPrefix(line, "Block size:"); ok {
			size, _ = strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		}
	}
	return count * size
}

// ExtendLVMVolume gives the volume at path all the room its group has left, and makes its filesystem take it; the volume stays mounted. The box reads the
// volumes again itself: path only picks one of them, and what is run is named from that reading. An extension that stopped after lvextend is finished by
// asking again: nothing is left to allocate, and resize2fs runs.
func ExtendLVMVolume(path string, lsblk func() []model.LSBLKModel) (LVMVolume, error) {
	// nothing is looked up, not even a link followed, for what does not name a device
	if !strings.HasPrefix(path, "/dev/") {
		return LVMVolume{}, ErrLVMNoVolume
	}
	if !lvmExtending.TryLock() {
		return LVMVolume{}, LVMRefusal(LVMBusy)
	}
	defer lvmExtending.Unlock()

	find := func() (LVMVolume, error) {
		if !lvmHas() {
			return LVMVolume{}, ErrLVMNoVolume
		}
		volumes, err := lvmVolumes(lsblk)
		if err != nil {
			return LVMVolume{}, err
		}
		for _, v := range volumes {
			if sameDevice(v.device, path) || sameDevice(v.Path, path) {
				return v, nil
			}
		}
		return LVMVolume{}, ErrLVMNoVolume
	}

	v, err := find()
	if err != nil {
		return LVMVolume{}, err
	}
	if !v.Extendable {
		return v, LVMRefusal(v.Refusal)
	}
	// neither has a time-out, as the RAID commands have none: lvextend killed while the device is suspended would leave it so, and growing a large
	// filesystem takes minutes
	if v.GroupFree > 0 {
		if _, err := lvmRun(0, "lvextend", "-l", "+100%FREE", v.Group+"/"+v.Name); err != nil {
			return v, fmt.Errorf("extending %s/%s: %w", v.Group, v.Name, err)
		}
	}
	if _, err := lvmRun(0, "resize2fs", v.device); err != nil {
		return v, fmt.Errorf("the volume %s/%s is extended, but its filesystem could not be grown: %w", v.Group, v.Name, err)
	}
	if after, err := find(); err == nil {
		return after, nil
	}
	return v, nil
}
