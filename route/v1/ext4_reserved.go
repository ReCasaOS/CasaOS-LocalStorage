package v1

import (
	"errors"
	"net/http"
	"slices"
	"sync"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
	"go.uber.org/zap"
)

// ext4Storages is the storages of the box, read now; a var for the tests.
var ext4Storages = func() []service.StorageDevice {
	disks := service.MyService.Disk().LSBLK(false)
	systemPath := ""
	if df, err := service.MyService.Disk().GetSystemDf(); err == nil {
		systemPath = df.FileSystem
	}
	devices := service.StorageDevices(disks, systemPath)
	isSystem := systemDrive(devices, disks)
	for i := range devices {
		devices[i].System = isSystem(devices[i])
	}
	return devices
}

// systemDrive tells the drive of the system from the others, for what must never touch it: also when lsblk ties "/" to no drive (service.HiddenSystemDisk).
// When nothing says which drive it is, every drive counts as the system's: an overlay root keeps its writable half under /media on some images.
func systemDrive(devices []service.StorageDevice, disks []model1.LSBLKModel) func(service.StorageDevice) bool {
	if slices.ContainsFunc(devices, func(d service.StorageDevice) bool { return d.System }) {
		return func(d service.StorageDevice) bool { return d.System }
	}
	hidden, ok := service.HiddenSystemDisk(disks)
	return func(d service.StorageDevice) bool { return !ok || d.Disk.Path == hidden.Path }
}

var holdDisksLock sync.Mutex

// holdDisks puts the mark of formatting, removing and the RAID changes on every path, or on none when one is taken.
// shortcut: those other handlers read and write diskMap without this lock, move them here to make every mark safe against the others.
func holdDisks(paths ...string) (release func(), ok bool) {
	holdDisksLock.Lock()
	defer holdDisksLock.Unlock()
	for _, path := range paths {
		if _, taken := diskMap[path]; taken {
			return nil, false
		}
	}
	for _, path := range paths {
		diskMap[path] = "busying"
	}
	return func() {
		holdDisksLock.Lock()
		defer holdDisksLock.Unlock()
		for _, path := range paths {
			delete(diskMap, path)
		}
	}, true
}

// PutExt4Reserved changes the share of an ext2/3/4 data filesystem kept for root: {"uuid": "...", "percent": 0, 1, 2 or 5}. The filesystem stays mounted. It
// answers 400 for another percentage or a UUID no mounted filesystem has, and 409 with the reason as data (service.Ext4*) for a filesystem the box leaves alone.
func PutExt4Reserved(ctx echo.Context) error {
	var request struct {
		UUID    string `json:"uuid"`
		Percent *int   `json:"percent"` // a pointer: 0 is a value, a missing one is refused
	}
	if err := ctx.Bind(&request); err != nil || request.Percent == nil || !slices.Contains(service.Ext4ReservedPercents, *request.Percent) {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}

	path, disk, err := service.Ext4ReservedVolume(request.UUID, ext4Storages())
	if err == nil {
		release, ok := holdDisks(path, disk)
		if !ok {
			return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING), Data: service.Ext4Busy})
		}
		defer release()
		defer lvmForgetLSBLK()

		// read again now that nothing else works on the disk: it may have been formatted since the first look
		lvmForgetLSBLK()
		var now string
		if now, _, err = service.Ext4ReservedVolume(request.UUID, ext4Storages()); err == nil && now != path {
			err = service.Ext4Refusal(service.Ext4Busy)
		}
	}
	if err == nil {
		err = service.SetExt4Reserved(path, *request.Percent)
	}

	var refusal service.Ext4Refusal
	switch {
	case err == nil:
		logger.Info("reserved space of a filesystem changed", zap.String("path", path), zap.Int("percent", *request.Percent))
		return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS)})
	case errors.As(err, &refusal):
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error(), Data: string(refusal)})
	case errors.Is(err, service.ErrExt4NoVolume), errors.Is(err, service.ErrExt4Percent):
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: err.Error(), Data: err.Error()})
	}
	logger.Error("error when changing the reserved space of a filesystem", zap.Error(err), zap.String("path", path))
	return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error(), Data: err.Error()})
}
