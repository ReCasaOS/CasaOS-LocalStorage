package v2

import (
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
)

func TestAppDataPlan(t *testing.T) {
	const uuid = "abcdef01-1234-5678-abcd-0123456789ab"
	request := AppDataProposal{VolumeUUID: uuid, Root: "/media/ssd/apps"}
	good := AppDataObservation{
		Snapshot: appdata.Snapshot{State: appdata.Legacy},
		Volumes:  []model.Volume{{UUID: uuid, MountPoint: "/media/ssd"}},
		Mounts: []appdata.Mount{
			{ID: 1, Device: "8:1", Point: "/", Root: "/", Filesystem: "ext4"},
			{ID: 2, Parent: 1, Device: "8:2", Point: "/media/ssd", Root: "/", Filesystem: "ext4"},
		},
		Devices:     []appdata.DeviceIdentity{{Device: "8:2", UUID: uuid}},
		Source:      appdata.Object{MountID: 2, Device: "8:2", Inode: 7},
		SourceEmpty: true, TargetEmpty: true, StorageComplete: true, CompleteConsumerInventory: true,
	}
	for _, tc := range []struct {
		name   string
		change func(*AppDataObservation)
		want   appdata.Reason
	}{
		{"empty safe candidate", func(*AppDataObservation) {}, ""},
		{"unavailable inventory", func(o *AppDataObservation) { o.CompleteConsumerInventory = false }, appdata.UnsupportedStack},
		{"nonempty target", func(o *AppDataObservation) { o.TargetEmpty = false }, appdata.MigrationRequired},
		{"nonempty source", func(o *AppDataObservation) { o.SourceEmpty = false }, appdata.MigrationRequired},
		{"parent bind", func(o *AppDataObservation) { o.ConsumerPaths = []string{"/DATA"} }, appdata.MigrationRequired},
		{"physical bind", func(o *AppDataObservation) { o.ConsumerPaths = []string{"/media/ssd/apps/app"} }, appdata.MigrationRequired},
		{"other standard folders", func(o *AppDataObservation) { o.ConsumerPaths = []string{"/DATA/Downloads", "/DATA/Media"} }, ""},
		{"merged volume", func(o *AppDataObservation) { o.Merges = []model.Merge{{SourceVolumes: []*model.Volume{&o.Volumes[0]}}} }, appdata.UnsupportedStack},
		{"missing disk", func(o *AppDataObservation) { o.Mounts = o.Mounts[:1] }, appdata.DeviceMissing},
		{"existing configuration", func(o *AppDataObservation) { o.Snapshot.State = appdata.Committed }, appdata.MigrationRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := good
			tc.change(&o)
			got := PlanAppData(request, o)
			if got.Reason != tc.want || got.CanActivate {
				t.Fatalf("plan: %#v, want reason %q and activation disabled", got, tc.want)
			}
		})
	}
}
