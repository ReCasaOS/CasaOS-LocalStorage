package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
)

func lvmFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "lvm", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// lvmFake answers vgs, lvs and dumpe2fs from out (by command name), records what else is run, and fails the command named fail.
func lvmFake(t *testing.T, out map[string][]byte, fail string) *[]string {
	t.Helper()
	var ran []string
	exec, has := lvmExec, lvmHas
	lvmHas = func() bool { return true }
	lvmExec = func(_ context.Context, name string, args ...string) ([]byte, error) {
		if name == fail {
			ran = append(ran, name+" (fails)")
			return nil, errors.New("refused")
		}
		if answer, ok := out[name]; ok {
			return answer, nil
		}
		ran = append(ran, strings.Join(append([]string{name}, args...), " "))
		return nil, nil
	}
	t.Cleanup(func() { lvmExec, lvmHas = exec, has })
	return &ran
}

// the volume of the captures, mounted, as lsblk shows it under its disk
func lvmMounted(fsType string) []model.LSBLKModel {
	return []model.LSBLKModel{{Path: "/dev/sdb", Type: "disk", Children: []model.LSBLKModel{
		{Path: "/dev/mapper/rcslvm1-data", Type: "lvm", FsType: fsType, MountPoint: "/media/rcslvm1"},
	}}}
}

func lvmCapture(t *testing.T, state string) map[string][]byte {
	return map[string][]byte{
		"vgs":      lvmFixture(t, "real_"+state+"_vgs.json"),
		"lvs":      lvmFixture(t, "real_"+state+"_lvs.json"),
		"dumpe2fs": lvmFixture(t, "real_"+state+"_dumpe2fs.txt"),
	}
}

// The three states of a real extension (Debian 12, lvm2 2.03.16): room in the group; the volume extended and its filesystem not yet; both done.
func TestLVMRoomOnRealCaptures(t *testing.T) {
	for state, want := range map[string]LVMVolume{
		"healthy": {Size: 209715200, GroupFree: 624951296, Room: 624951296, Extendable: true},
		// nothing is left in the group, and the room is still there to take: the filesystem covers 200 MiB of 796
		"halfway":  {Size: 834666496, GroupFree: 0, Room: 834666496 - 209715200, Extendable: true},
		"extended": {Size: 834666496, GroupFree: 0, Room: 0, Refusal: LVMNothingToUse},
	} {
		lvmFake(t, lvmCapture(t, state), "")
		want.Path, want.Name, want.Group = "/dev/mapper/rcslvm1-data", "data", "rcslvm1"
		got := LVMOverview(lvmMounted("ext4"))
		if !got.Available || len(got.Volumes) != 1 || got.Volumes[0] != want {
			t.Errorf("%s: %+v, want %+v", state, got, want)
		}
	}
}

// lvm2 2.03.31 (Debian 13) writes a "log" beside the report.
func TestLVMReadsTheNewerReport(t *testing.T) {
	lvmFake(t, map[string][]byte{"vgs": lvmFixture(t, "real_debian13_vgs.json"), "lvs": lvmFixture(t, "real_debian13_lvs.json"), "dumpe2fs": lvmFixture(t, "real_healthy_dumpe2fs.txt")}, "")
	got := LVMOverview(lvmMounted("ext4"))
	if !got.Available || len(got.Volumes) != 1 || !got.Volumes[0].Extendable || got.Volumes[0].Room != 624951296 {
		t.Errorf("%+v", got)
	}
}

func lvmReportOf(kind, row string) []byte {
	return []byte(`{"report":[{"` + kind + `":[` + row + `]}]}`)
}

// Each reason a volume is left alone. The layouts and roles of the volumes that are not plain, and the attributes of a group that is not ready, are
// written from the lvm2 man pages (lvs(8), vgs(8)), not captured: the kernel of the capture had no snapshot or thin target.
func TestLVMRefusals(t *testing.T) {
	const lv = `{"lv_name":"data","vg_name":"vg","lv_dm_path":"/dev/mapper/vg-data","lv_size":"1000","lv_layout":"%LAYOUT","lv_role":"%ROLE"}`
	mounted := func(fsType, mount string) []model.LSBLKModel {
		return []model.LSBLKModel{{Path: "/dev/mapper/vg-data", FsType: fsType, MountPoint: mount}}
	}
	for name, c := range map[string]struct {
		layout, role, attr string
		blk                []model.LSBLKModel
		want               string
	}{
		"thin":                   {"thin,sparse", "public", "wz--n-", mounted("ext4", "/media/a"), LVMNotPlain},
		"the origin of snapshot": {"linear", "public,origin,thickorigin", "wz--n-", mounted("ext4", "/media/a"), LVMNotPlain},
		"a snapshot":             {"linear", "public,snapshot,thicksnapshot", "wz--n-", mounted("ext4", "/media/a"), LVMNotPlain},
		"a mirror":               {"raid,raid1", "public", "wz--n-", mounted("ext4", "/media/a"), LVMNotPlain},
		"a kind not known":       {"", "", "wz--n-", mounted("ext4", "/media/a"), LVMNotPlain},
		"a partial group":        {"linear", "public", "wz-pn-", mounted("ext4", "/media/a"), LVMGroupNotReady},
		"an exported group":      {"linear", "public", "wzx-n-", mounted("ext4", "/media/a"), LVMGroupNotReady},
		"a read-only group":      {"linear", "public", "rz--n-", mounted("ext4", "/media/a"), LVMGroupNotReady},
		"a group not listed":     {"linear", "public", "", mounted("ext4", "/media/a"), LVMGroupNotReady},
		"not mounted":            {"linear", "public", "wz--n-", mounted("ext4", ""), LVMNotMounted},
		"the swap":               {"linear", "public", "wz--n-", mounted("swap", "[SWAP]"), LVMNotMounted},
		"not in lsblk":           {"linear", "public", "wz--n-", nil, LVMNotMounted},
		"xfs":                    {"linear", "public", "wz--n-", mounted("xfs", "/media/a"), LVMFilesystem},
		"striped is plain":       {"striped", "public", "wz--n-", mounted("ext4", "/media/a"), ""},
	} {
		row := strings.NewReplacer("%LAYOUT", c.layout, "%ROLE", c.role).Replace(lv)
		lvmFake(t, map[string][]byte{
			"vgs":      lvmReportOf("vg", `{"vg_name":"vg","vg_free":"500","vg_attr":"`+c.attr+`"}`),
			"lvs":      lvmReportOf("lv", row),
			"dumpe2fs": []byte("Block count: 1000\nBlock size: 1\n"),
		}, "")
		got := LVMOverview(c.blk).Volumes
		// the room of the group is told even where the box will not take it
		if len(got) != 1 || got[0].Refusal != c.want || got[0].Extendable != (c.want == "") || got[0].Room != 500 {
			t.Errorf("%s: %+v, want refusal %q", name, got, c.want)
		}
	}
}

func TestLVMKeepsQuietWithoutTheToolsOrWhenTheyFail(t *testing.T) {
	lvmFake(t, nil, "vgs")
	if got := LVMOverview(nil); got.Available || got.Reason != "failed" || got.Volumes == nil {
		t.Errorf("%+v", got)
	}
	lvmHas = func() bool { return false }
	if got := LVMOverview(nil); got.Available || got.Reason != "tools_missing" || got.Volumes == nil {
		t.Errorf("%+v", got)
	}
}

func lsblkOf(blk []model.LSBLKModel) func() []model.LSBLKModel {
	return func() []model.LSBLKModel { return blk }
}

func TestExtendLVMVolume(t *testing.T) {
	// room in the group: both steps, named from the box's own reading
	ran := lvmFake(t, lvmCapture(t, "healthy"), "")
	if _, err := ExtendLVMVolume("/dev/mapper/rcslvm1-data", lsblkOf(lvmMounted("ext4"))); err != nil {
		t.Fatal(err)
	}
	if want := []string{"lvextend -l +100%FREE rcslvm1/data", "resize2fs /dev/mapper/rcslvm1-data"}; !reflect.DeepEqual(*ran, want) {
		t.Errorf("ran %q, want %q", *ran, want)
	}

	// stopped halfway before: lvextend would fail with nothing to allocate (it exits 5), so only the filesystem is grown
	ran = lvmFake(t, lvmCapture(t, "halfway"), "")
	if _, err := ExtendLVMVolume("/dev/mapper/rcslvm1-data", lsblkOf(lvmMounted("ext4"))); err != nil {
		t.Fatal(err)
	}
	if want := []string{"resize2fs /dev/mapper/rcslvm1-data"}; !reflect.DeepEqual(*ran, want) {
		t.Errorf("ran %q, want %q", *ran, want)
	}

	// lvextend fails: the filesystem is not touched
	ran = lvmFake(t, lvmCapture(t, "healthy"), "lvextend")
	if _, err := ExtendLVMVolume("/dev/mapper/rcslvm1-data", lsblkOf(lvmMounted("ext4"))); err == nil || len(*ran) != 1 {
		t.Errorf("%v, ran %q", err, *ran)
	}
}

func TestExtendLVMVolumeRunsNothingItShouldNot(t *testing.T) {
	for name, c := range map[string]struct {
		state, path, fsType string
		want                error
	}{
		"nothing to take":       {"extended", "/dev/mapper/rcslvm1-data", "ext4", ErrLVMRefused},
		"not ext4":              {"healthy", "/dev/mapper/rcslvm1-data", "xfs", ErrLVMRefused},
		"not a volume":          {"healthy", "/dev/sdb", "ext4", ErrLVMNoVolume},
		"no path":               {"healthy", "", "ext4", ErrLVMNoVolume},
		"a path that is a flag": {"healthy", "--help", "ext4", ErrLVMNoVolume},
	} {
		ran := lvmFake(t, lvmCapture(t, c.state), "")
		if _, err := ExtendLVMVolume(c.path, lsblkOf(lvmMounted(c.fsType))); !errors.Is(err, c.want) || len(*ran) != 0 {
			t.Errorf("%s: %v, ran %q", name, err, *ran)
		}
	}

	// one at a time
	ran := lvmFake(t, lvmCapture(t, "healthy"), "")
	lvmExtending.Lock()
	_, err := ExtendLVMVolume("/dev/mapper/rcslvm1-data", lsblkOf(lvmMounted("ext4")))
	lvmExtending.Unlock()
	if refusal := LVMRefusal(""); !errors.As(err, &refusal) || refusal != LVMBusy || len(*ran) != 0 {
		t.Errorf("%v, ran %q", err, *ran)
	}
}
