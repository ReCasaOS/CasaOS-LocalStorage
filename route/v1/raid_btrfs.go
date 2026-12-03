package v1

import (
	"fmt"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	"github.com/labstack/echo/v4"
	"go.uber.org/zap"
)

// deleteBtrfsMirror deletes a Btrfs mirror ReCasaOS made, as DeleteRAIDArray does an md array: the same guards, its storage unmounted and forgotten, then its
// disks erased. The caller has checked the confirmation and holds the guard on the array.
func deleteBtrfsMirror(ctx echo.Context, array service.RAIDArray) error {
	if !array.Managed {
		return raidAnswer(ctx, service.ErrRAIDNotManaged)
	}
	var mounted model1.LSBLKModel
	for _, m := range array.Members {
		if m.State != "missing" {
			if blk := service.MyService.Disk().GetDiskInfo("/dev/" + m.Name); blk.MountPoint != "" {
				mounted = blk
				break
			}
		}
	}
	if mounted.Path != "" {
		if err := service.RAIDDeletable(mounted, raidTakenMounts()); err != nil {
			return raidAnswer(ctx, err)
		}
		if err := service.MyService.Disk().UmountPointAndRemoveDir(mounted); err != nil {
			logger.Error("error when unmounting a Btrfs mirror to delete it", zap.Error(err), zap.String("mirror", array.Name))
			return raidAnswer(ctx, fmt.Errorf("%w: %v", service.ErrRAIDInUse, err))
		}
		if err := service.MyService.Disk().DeleteMountPointFromDB(mounted.Path, mounted.MountPoint); err != nil {
			logger.Error("error when deleting mount point from database", zap.Error(err), zap.String("path", mounted.Path), zap.String("mount point", mounted.MountPoint))
		}
		if err := service.MyService.Shares().DeleteShare(mounted.MountPoint); err != nil {
			logger.Error("error when deleting share by mount point", zap.Error(err), zap.String("mount point", mounted.MountPoint))
		}
	}
	names := map[string]bool{}
	for _, m := range array.Members {
		if m.State != "missing" && m.Disk != "" {
			names[m.Disk] = true
		}
	}
	var disks []model1.LSBLKModel
	for _, d := range service.MyService.Disk().LSBLK(false) {
		if names[d.Name] {
			disks = append(disks, d)
		}
	}
	if err := service.DeleteBtrfsMirror(array, disks); err != nil {
		logger.Error("error when deleting a Btrfs mirror", zap.Error(err), zap.String("mirror", array.Name))
		return raidAnswer(ctx, err)
	}
	go func() {
		message := map[string]interface{}{"data": StorageMessage{Action: "REMOVED", Path: array.Path}}
		if err := service.MyService.Notify().SendNotify(messagePathStorageStatus, message); err != nil {
			logger.Error("error when sending notification", zap.Error(err), zap.String("message path", messagePathStorageStatus), zap.Any("message", message))
		}
	}()
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array.Path})
}

// PostRAIDCheck starts a check of the array :name: a scrub of a Btrfs mirror (which repairs from the other copy), a check of an md array. It answers at once;
// its progress is in GET /v1/disks/raid.
func PostRAIDCheck(ctx echo.Context) error {
	return raidCheck(ctx, service.StartRAIDCheck)
}

// DeleteRAIDCheck stops it.
func DeleteRAIDCheck(ctx echo.Context) error {
	return raidCheck(ctx, service.StopRAIDCheck)
}

func raidCheck(ctx echo.Context, do func(service.RAIDArray) error) error {
	array, err := service.RAIDArrayNamed("/sys", ctx.Param("name"))
	if err != nil {
		return raidAnswer(ctx, err)
	}
	if err := do(array); err != nil {
		logger.Error("error when checking a RAID array", zap.Error(err), zap.String("array", array.Name))
		return raidAnswer(ctx, err)
	}
	array, _ = service.RAIDArrayNamed("/sys", array.Name)
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}

// PostRAIDResync brings the Btrfs mirror :name back to two copies of everything once all its disks are there: a scrub then a balance, in the background. It
// answers 409 for a whole mirror and 400 while a disk is still missing.
func PostRAIDResync(ctx echo.Context) error {
	array, err := service.RAIDArrayNamed("/sys", ctx.Param("name"))
	if err != nil {
		return raidAnswer(ctx, err)
	}
	if array.Engine != "btrfs" {
		return raidAnswer(ctx, service.ErrRAIDEngine)
	}
	if err := service.ResyncBtrfsMirror(array); err != nil {
		logger.Error("error when resyncing a Btrfs mirror", zap.Error(err), zap.String("mirror", array.Name))
		return raidAnswer(ctx, err)
	}
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}

// PutRAIDSchedule sets the hour (0 to 23) of the monthly scrub of the Btrfs mirror :name ({"hour": 3}).
func PutRAIDSchedule(ctx echo.Context) error {
	var request struct {
		Hour *int `json:"hour"`
	}
	if err := ctx.Bind(&request); err != nil || request.Hour == nil {
		return raidAnswer(ctx, service.ErrBtrfsScrubHour)
	}
	array, err := service.RAIDArrayNamed("/sys", ctx.Param("name"))
	if err != nil {
		return raidAnswer(ctx, err)
	}
	if array.Engine != "btrfs" {
		return raidAnswer(ctx, service.ErrRAIDEngine)
	}
	if err := service.SetBtrfsScrubHour(array, *request.Hour); err != nil {
		return raidAnswer(ctx, err)
	}
	array, _ = service.RAIDArrayNamed("/sys", array.Name)
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}
