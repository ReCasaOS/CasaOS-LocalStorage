package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
)

const reservedUUID = "0f3a1c2e-1111-2222-3333-444455556666"

func putReserved(t *testing.T, body string) (int, map[string]interface{}) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/v1/storage/reserved", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	if err := PutExt4Reserved(echo.New().NewContext(req, rec)); err != nil {
		t.Fatal(err)
	}
	var answer map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%s: %v", rec.Body.String(), err)
	}
	return rec.Code, answer
}

func useStorages(t *testing.T, devices ...service.StorageDevice) {
	t.Helper()
	was := ext4Storages
	ext4Storages = func() []service.StorageDevice { return devices }
	t.Cleanup(func() { ext4Storages = was })
}

func TestPutExt4ReservedRefusesWhatItDoesNotKnow(t *testing.T) {
	useStorages(t)
	for _, body := range []string{
		`{}`, `{"uuid": "` + reservedUUID + `"}`, `{"uuid": "` + reservedUUID + `", "percent": "1"}`,
		`{"uuid": "` + reservedUUID + `", "percent": 1.5}`, `{"uuid": "/dev/sda1", "percent": 1}`,
	} {
		if code, answer := putReserved(t, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", body, code, answer)
		}
	}
}

func TestPutExt4ReservedSaysWhyAFilesystemIsLeftAlone(t *testing.T) {
	useStorages(t, service.StorageDevice{System: true, Disk: model1.LSBLKModel{Path: "/dev/sda"}, Volumes: []model1.LSBLKModel{
		{Path: "/dev/sda3", MountPoint: "/media/data", FsType: "ext4", UUID: reservedUUID},
	}})
	if code, answer := putReserved(t, `{"uuid": "`+reservedUUID+`", "percent": 1}`); code != http.StatusConflict || answer["data"] != service.Ext4System {
		t.Fatalf("%d %v", code, answer)
	}
	if len(marks()) != 0 {
		t.Fatalf("a disk is still marked: %v", marks())
	}
}

// fakeExt4 mounts every device at point and records what is run, with the disks marked busy meanwhile.
func fakeExt4(t *testing.T, point string, fail error) (ran *[]string, marked *int) {
	t.Helper()
	logger.LogInitConsoleOnly()
	ran, marked = new([]string), new(int)
	run, mounts := service.Ext4Run, service.Ext4Mounts
	service.Ext4Run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		*ran, *marked = append(*ran, strings.Join(append([]string{name}, args...), " ")), len(marks())
		return nil, fail
	}
	service.Ext4Mounts = func(string) ([]service.DeviceMount, error) { return []service.DeviceMount{{Point: point}}, nil }
	t.Cleanup(func() { service.Ext4Run, service.Ext4Mounts = run, mounts })
	return ran, marked
}

func TestPutExt4ReservedChangesADataDisk(t *testing.T) {
	forgotten := noLSBLK(t)
	useStorages(t, service.StorageDevice{Disk: model1.LSBLKModel{Path: "/dev/sdb"}, Volumes: []model1.LSBLKModel{
		{Path: "/dev/sdb1", MountPoint: "/media/data", FsType: "ext4", UUID: reservedUUID},
	}})
	ran, marked := fakeExt4(t, "/media/data", nil)

	// 0 is a value, not a missing one
	if code, answer := putReserved(t, `{"uuid": "`+reservedUUID+`", "percent": 0}`); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	if len(*ran) != 1 || (*ran)[0] != "tune2fs -m 0 /dev/sdb1" || *marked != 2 || *forgotten != 2 || len(marks()) != 0 {
		t.Errorf("ran %q, %d disks marked meanwhile, %d after", *ran, *marked, len(marks()))
	}
	if code, _ := putReserved(t, `{"uuid": "`+reservedUUID+`", "percent": 3}`); code != http.StatusBadRequest || len(*ran) != 1 {
		t.Errorf("3 %%: %d, ran %q", code, *ran)
	}

	// formatting names the disk, or its partition
	for _, held := range []string{"/dev/sdb", "/dev/sdb1"} {
		release, _ := holdDisks(held)
		code, answer := putReserved(t, `{"uuid": "`+reservedUUID+`", "percent": 1}`)
		kept := slices.Contains(marks(), held)
		release()
		if code != http.StatusConflict || answer["data"] != service.Ext4Busy || !kept || len(*ran) != 1 {
			t.Errorf("%s held: %d %v, mark kept %v", held, code, answer, kept)
		}
	}

	// formatted between the first look and the mark: the new filesystem is not the one asked for
	first := ext4Storages
	looks := 0
	ext4Storages = func() []service.StorageDevice {
		looks++
		devices := slices.Clone(first())
		if looks > 1 {
			devices[0].Volumes = []model1.LSBLKModel{{Path: "/dev/sdb1", MountPoint: "/media/data", FsType: "ext4", UUID: "11111111-2222-3333-4444-555555555555"}}
		}
		return devices
	}
	if code, answer := putReserved(t, `{"uuid": "`+reservedUUID+`", "percent": 1}`); code != http.StatusBadRequest || len(*ran) != 1 || len(marks()) != 0 {
		t.Errorf("replaced meanwhile: %d %v, ran %q", code, answer, *ran)
	}
	ext4Storages = first

	fakeExt4(t, "/media/data", errors.New("tune2fs: no"))
	if code, _ := putReserved(t, `{"uuid": "`+reservedUUID+`", "percent": 1}`); code != http.StatusInternalServerError || len(marks()) != 0 {
		t.Errorf("a failure: %d, marks %v", code, marks())
	}
}

// The list says where the reserve can be changed, with the answer the route would give.
func TestGetStorageListSaysWhereTheReserveCanBeChanged(t *testing.T) {
	disk := func(name, mount string) model1.LSBLKModel {
		return model1.LSBLKModel{Path: "/dev/" + name, Name: name, Type: "disk", Children: []model1.LSBLKModel{
			{Path: "/dev/" + name + "1", Type: "part", FsType: "ext4", MountPoint: mount, UUID: reservedUUID, Label: name},
		}}
	}
	fakeExt4(t, "/media/data", nil)
	settable := func(disks ...model1.LSBLKModel) map[string]bool {
		useStubDisk(t, storageStubDisk{stubDisk: stubDisk{blk: disks}})
		var body storageList
		getJSON(t, GetStorageList, "/v1/storage?system=show", &body)
		answer := map[string]bool{}
		for _, storage := range body.Data {
			answer[storage.Path] = storage.Children[0].ReservedSettable
		}
		return answer
	}
	if got := settable(disk("sda", "/"), disk("sdb", "/media/data")); got["/dev/sda"] || !got["/dev/sdb"] {
		t.Errorf("the data disk alone: %v", got)
	}
	was := service.DeviceBusy
	service.DeviceBusy = func(string) bool { return false }
	t.Cleanup(func() { service.DeviceBusy = was })
	if got := settable(disk("sdb", "/media/data")); len(got) != 1 || got["/dev/sdb"] {
		t.Errorf("an unknown system drive: %v", got)
	}
}

// When nothing tells which drive the system runs from, none is taken for a data disk.
func TestSystemDriveCountsEveryDriveWhenItCannotTell(t *testing.T) {
	was := service.DeviceBusy
	t.Cleanup(func() { service.DeviceBusy = was })
	service.DeviceBusy = func(string) bool { return false }

	sda := service.StorageDevice{Disk: model1.LSBLKModel{Path: "/dev/sda"}}
	sdb := service.StorageDevice{Disk: model1.LSBLKModel{Path: "/dev/sdb"}}
	if isSystem := systemDrive([]service.StorageDevice{sda, sdb}, nil); !isSystem(sda) || !isSystem(sdb) {
		t.Error("an unknown system drive: both are to be left alone")
	}
	sda.System = true
	if isSystem := systemDrive([]service.StorageDevice{sda, sdb}, nil); !isSystem(sda) || isSystem(sdb) {
		t.Error("a known system drive: it alone is left alone")
	}

	service.DeviceBusy = func(path string) bool { return strings.HasPrefix(path, "/dev/nvme0n1") }
	nvme := service.StorageDevice{Disk: model1.LSBLKModel{Path: "/dev/nvme0n1"}}
	sda.System = false
	if isSystem := systemDrive([]service.StorageDevice{sda, nvme}, overlayRootDisks()); isSystem(sda) || !isSystem(nvme) {
		t.Error("an overlay root: the drive the kernel holds is the system's")
	}
}
