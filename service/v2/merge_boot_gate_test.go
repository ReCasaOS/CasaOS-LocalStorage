package v2

import (
	"reflect"
	"testing"

	model2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
)

// what closes Docker at boot: a merge that is not back although its disks are (CasaOS#226)
func TestUnmountedMergesWithTheirDisks(t *testing.T) {
	data1, data2 := &model2.Volume{MountPoint: "/media/Data1"}, &model2.Volume{MountPoint: "/media/Data2"}
	pool := model2.Merge{FSType: "fuse.mergerfs", MountPoint: "/media/Pool", SourceVolumes: []*model2.Volume{data1, data2}}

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
