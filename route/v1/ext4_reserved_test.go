package v1

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
		`{"uuid": "` + reservedUUID + `", "percent": 1.5}`, `{"uuid": "/dev/sda1", "percent": 1}`, `{"uuid": "` + reservedUUID + `", "percent": 0}`,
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
	if len(diskMap) != 0 {
		t.Fatalf("a disk is still marked: %v", diskMap)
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
