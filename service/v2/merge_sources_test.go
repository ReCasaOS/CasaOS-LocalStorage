package v2

import (
	"testing"

	"github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
	"github.com/tidwall/gjson"
)

func TestASourceIsLookedForOnEveryDevice(t *testing.T) {
	devices := gjson.Parse(`[
		{"path":"/dev/sdb","uuid":null,"mountpoint":null,"children":[{"path":"/dev/sdb1","uuid":"mirror","mountpoint":null}]},
		{"path":"/dev/sdc","uuid":null,"mountpoint":null,"children":[{"path":"/dev/sdc1","uuid":"mirror","mountpoint":"/media/Mirror"}]},
		{"path":"/dev/sdd","uuid":"whole","mountpoint":"/media/Whole"},
		{"path":"/dev/sde","uuid":null,"children":[{"path":"/dev/sde1","uuid":"member","children":[{"path":"/dev/md0","uuid":"array","mountpoint":"/media/Array"}]}]},
		{"path":"/dev/sdf","uuid":"elsewhere","mountpoint":"/mnt/usb"}]`)
	for uuid, c := range map[string]struct {
		mountPoint string
		want       bool
	}{
		"mirror": {"/media/Mirror", true}, "whole": {"/media/Whole", true}, "array": {"/media/Array", true},
		"elsewhere": {"/media/Elsewhere", false}, "gone": {"/media/Whole", false},
	} {
		if got := mountedOnADevice(devices, &model.Volume{UUID: uuid, MountPoint: c.mountPoint}); got != c.want {
			t.Errorf("%s on %s: %v, want %v", uuid, c.mountPoint, got, c.want)
		}
	}
}
