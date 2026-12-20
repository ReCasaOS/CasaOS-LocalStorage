package v1

import (
	"errors"
	"net/http"
	"slices"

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

// PutExt4Reserved changes the share of an ext2/3/4 data filesystem kept for root: {"uuid": "...", "percent": 0, 1, 2 or 5}. The filesystem stays mounted. It
// answers 400 for another percentage or a UUID no mounted filesystem has, and 409 with the reason as data (service.Ext4*) for a filesystem the box leaves alone.
func PutExt4Reserved(ctx echo.Context) error {
	var request struct {
		UUID    string `json:"uuid"`
		Percent *int   `json:"percent"` // a pointer: 0 is a value, a missing one is refused
	}
	if err := ctx.Bind(&request); err != nil || request.Percent == nil {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}

	path, disk, err := service.Ext4ReservedVolume(request.UUID, ext4Storages())
	if err == nil {
		// the same mark as formatting, removing and the RAID changes, which name the disk or its partition
		for _, held := range []string{path, disk} {
			if _, ok := diskMap[held]; ok {
				return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING), Data: service.Ext4Busy})
			}
		}
		for _, held := range []string{path, disk} {
			diskMap[held] = "busying"
			defer delete(diskMap, held)
		}
		defer lvmForgetLSBLK()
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
