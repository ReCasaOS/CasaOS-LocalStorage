package v2

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	model2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
)

// the drop-in ships with the release and only looks at the unit that mounts the storage
func TestDockerIsHeldByTheStorageUnit(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("..", "..", "build", "sysroot", "usr", "lib", "systemd", "system", "docker.service.d", "10-recasaos-storage.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "[Service]") || !strings.Contains(string(content), "ExecStartPre=/bin/sh -c 'if systemctl is-failed --quiet casaos-local-storage-first.service; then ") {
		t.Errorf("the drop-in does not hold docker.service on the failed storage unit: %s", content)
	}
}

// what closes Docker at boot: a merge that is not back although its disks are (CasaOS#226)
func TestUnmountedMergesWithTheirDisks(t *testing.T) {
	data1, data2 := &model2.Volume{MountPoint: "/media/Data1"}, &model2.Volume{MountPoint: "/media/Data2"}
	pool := model2.Merge{FSType: "fuse.mergerfs", MountPoint: "/media/Pool", SourceVolumes: []*model2.Volume{data1, data2}}

	base := "/var/lib/casaos/files"
	if got := unmountedMergesWithTheirDisks([]model2.Merge{
		{FSType: "fuse.mergerfs", MountPoint: "/media/Emptied"},
		{FSType: "mergerfs", MountPoint: "/media/Pool"},
		{FSType: "fuse.mergerfs", MountPoint: "/DATA", SourceBasePath: &base},
	}, map[string]string{"/media/Pool": "fuse.mergerfs"}); !reflect.DeepEqual(got, []string{"the merge on /DATA"}) {
		t.Errorf("a merge with no source, one stored as mergerfs, one with only a base path: got %v", got)
	}

	for name, test := range map[string]struct {
		fstypes map[string]string
		want    []string
	}{
		"mounted":                        {map[string]string{"/media/Data1": "ext4", "/media/Data2": "ext4", "/media/Pool": "fuse.mergerfs"}, nil},
		"not mounted, its disks are":     {map[string]string{"/media/Data1": "ext4", "/media/Data2": "ext4"}, []string{"the merge on /media/Pool"}},
		"something else on its place":    {map[string]string{"/media/Data1": "ext4", "/media/Data2": "ext4", "/media/Pool": "ext4"}, []string{"the merge on /media/Pool"}},
		"a disk of it is not in the box": {map[string]string{"/media/Data1": "ext4"}, nil},
	} {
		if got := unmountedMergesWithTheirDisks([]model2.Merge{pool}, test.fstypes); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %v, want %v", name, got, test.want)
		}
	}
}
