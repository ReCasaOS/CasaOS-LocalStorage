/*@Author: LinkLeong link@icewhale.com
 *@Date: 2022-07-11 16:02:29
 *@LastEditors: LinkLeong
 *@LastEditTime: 2022-08-17 19:14:50
 *@FilePath: /CasaOS/route/v1/storage.go
 *@Description:
 *@Website: https://www.casaos.io
 *Copyright (c) 2022 by icewhale, All Rights Reserved.
 */
package v1

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/labstack/echo/v4"
	"go.uber.org/zap"

	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	model2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/model"

	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
)

const storageLabelMaxLength = 16

// keepMu is held while the filesystems of a disk are mounted as they are.
var keepMu sync.Mutex

var storageLabelPattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// GetStorageList is the storages and the filesystems mounted on them, the
// system storage only when asked for with ?system=. An array is one storage
// however many disks it spans (service.StorageDevices).
func GetStorageList(ctx echo.Context) error {
	showSystem := ctx.QueryParam("system") != ""

	blkList := service.MyService.Disk().LSBLK(false)
	systemPath := ""
	df, dfErr := service.MyService.Disk().GetSystemDf()
	if dfErr == nil {
		systemPath = df.FileSystem
	}

	storages := []model1.Storages{}
	systemFound := false
	devices := service.StorageDevices(blkList, systemPath)
	isSystem := systemDrive(devices, blkList)
	for _, device := range devices {
		systemFound = systemFound || device.System
		if device.System && !showSystem {
			continue
		}

		storage := model1.Storages{
			DiskName:  device.Name,
			DiskModel: device.Model,
			Path:      device.Disk.Path,
			Size:      device.Disk.Size,
			Type:      device.Type,
			Children:  []model1.Storage{},
		}
		for _, volume := range device.Volumes {
			if device.System && (volume.MountPoint == "/boot/efi" || volume.FsType == "swap") {
				continue
			}

			label := volume.Label
			if len(label) == 0 && len(volume.Path) > 0 {
				label = service.MyService.Disk().GetFilesystemLabel(volume.Path)
			}
			if len(label) == 0 {
				if volume.MountPoint == "/" {
					label = "System"
				} else {
					label = filepath.Base(volume.MountPoint)
				}
			}

			storage.Children = append(storage.Children, model1.Storage{
				UUID:             volume.UUID,
				MountPoint:       volume.MountPoint,
				Size:             volume.FSSize.String(),
				Avail:            volume.FSAvail.String(),
				Used:             volume.FSUsed.String(),
				Path:             volume.Path,
				Type:             volume.FsType,
				DriveName:        volume.Name,
				Label:            label,
				PersistedIn:      service.MyService.Disk().GetPersistentTypeByUUID(volume.UUID),
				ReservedSettable: !isSystem(device) && service.Ext4ReservedRefusal(device, volume) == "",
			})
		}

		if len(storage.Children) > 0 {
			storages = append(storages, storage)
		}
	}

	// "/" is no block device (an overlay) and lsblk ties it to no drive: the
	// system storage is the space df gives for /, on the drive the kernel holds.
	if showSystem && !systemFound && dfErr == nil && !strings.HasPrefix(df.FileSystem, "/dev/") {
		if disk, ok := service.HiddenSystemDisk(blkList); ok {
			storages = append([]model1.Storages{{
				DiskName:  "System",
				DiskModel: disk.Model,
				Path:      disk.Path,
				Size:      disk.Size,
				Type:      disk.Tran,
				Children: []model1.Storage{{
					MountPoint: "/", Size: df.Blocks, Avail: df.Available, Used: df.Used,
					Path: df.FileSystem, Type: df.Type, Label: "System",
				}},
			}}, storages...)
		}
	}

	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: storages})
}

func PostAddStorage(ctx echo.Context) error {
	// Typed rather than a map: a field of the wrong type is Bind's 400, where the
	// map's type assertions panicked, and a missing one is its zero value -- an
	// empty path is refused below, before any disk is touched.
	var request struct {
		Path   string `json:"path"`
		Name   string `json:"name"`
		Format bool   `json:"format"`
	}
	if err := ctx.Bind(&request); err != nil {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS), Data: err.Error()})
	}

	path, name, format := request.Path, request.Name, request.Format

	if len(path) == 0 {
		return ctx.JSON(common_err.CLIENT_ERROR, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}
	if _, ok := diskMap[path]; ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}

	diskMap[path] = "busying"

	defer service.MyService.Disk().RemoveLSBLKCache()
	defer delete(diskMap, path)
	currentDisk := service.MyService.Disk().GetDiskInfo(path)
	// before anything is unmounted or erased; a disk that is only mounted must still be one
	if err := service.EraseRefusal(path, currentDisk, false); err != nil && (format || errors.Is(err, service.ErrNotABlockDevice)) {
		status := http.StatusConflict
		if errors.Is(err, service.ErrNotABlockDevice) {
			status = http.StatusBadRequest
		}
		return ctx.JSON(status, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}
	// a disk of a mirror of ours that is not mounted looks free: the mirror is deleted whole, from its RAID
	if format && service.InUnmountedBtrfsMirror(currentDisk, service.MyService.Disk().LSBLK(false)) {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: service.ErrBtrfsMember.Error()})
	}
	if format {

		if err := service.MyService.Disk().UmountPointAndRemoveDir(currentDisk); err != nil {
			logger.Error("error when trying to umount storage", zap.Error(err), zap.String("path", path))
			return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.REMOVE_MOUNT_POINT_ERROR, Message: err.Error()})
		}

		logger.Info("deleting storage...", zap.String("path", path))
		if err := service.MyService.Disk().DeletePartition(path); err != nil {
			logger.Error("error when trying to delete partition", zap.Error(err), zap.String("path", path))
			return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
		}

		logger.Info("formatting storage...", zap.String("path", path))
		if err := service.MyService.Disk().AddPartition(path); err != nil {
			return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
		}
	}
	currentDisk = service.MyService.Disk().GetDiskInfo(path)
	if len(currentDisk.Children) == 0 && service.IsDiskSupported(currentDisk) {
		currentDisk.Children = append(currentDisk.Children, currentDisk)
		// mountPoint := currentDisk.GetMountPoint(name)

		// // mount disk
		// if output, err := service.MyService.Disk().MountDisk(currentDisk.Path, mountPoint); err != nil {
		// 	logger.Error("err", zap.Error(err), zap.String("output", mountPoint))
		// 	return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: output, Data: err.Error()})
		// 	return
		// }

		// var b model1.LSBLKModel
		// retry := 3 // ugly workaround for lsblk not returning UUID after creating partition on time - need a better solution
		// for b.UUID == "" && retry > 0 {
		// 	time.Sleep(1 * time.Second)
		// 	b = service.MyService.Disk().GetDiskInfo(currentDisk.Path)
		// 	retry--
		// }

		// m := model2.Volume{
		// 	MountPoint: b.MountPoint,
		// 	UUID:       b.UUID,
		// 	CreatedAt:  time.Now().Unix(),
		// }

		// if err := service.MyService.Disk().SaveMountPointToDB(m); err != nil {
		// 	return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
		// 	return
		// }

		// // send notify to client
		// go func(blkChild model1.LSBLKModel) {
		// 	message := map[string]interface{}{
		// 		"data": StorageMessage{
		// 			Action: "ADDED",
		// 			Path:   blkChild.Path,
		// 			Volume: "/mnt/",
		// 			Size:   blkChild.Size,
		// 			Type:   blkChild.Tran,
		// 		},
		// 	}

		// 	if err := service.MyService.Notify().SendNotify(messagePathStorageStatus, message); err != nil {
		// 		logger.Error("error when sending notification", zap.Error(err), zap.String("message path", messagePathStorageStatus), zap.Any("message", message))
		// 	}
		// }(currentDisk)
	}
	// a disk kept as it is may have partitions that hold no files (the reserved one of Windows, a swap): they are no failure beside one that mounts
	if !format && service.HoldsMountableFilesystem(currentDisk) {
		currentDisk.Children = slices.DeleteFunc(slices.Clone(currentDisk.Children), func(c model1.LSBLKModel) bool { return !service.IsFormatSupported(c) })
		// the biggest first: it takes the name the person gave, not the small partition a computer starts from
		slices.SortStableFunc(currentDisk.Children, func(a, b model1.LSBLKModel) int { return cmp.Compare(b.Size, a.Size) })
	}
	message := ""
	var mounted []model1.LSBLKModel
	if !format {
		// two disks of one Btrfs filesystem added at the same time: the second one has to see the first one mounted
		keepMu.Lock()
		defer keepMu.Unlock()
		mounted = service.MyService.Disk().LSBLK(false)
	}
	for _, blkChild := range currentDisk.Children {
		// another disk of a Btrfs filesystem that is already a storage: mounted twice, it would be one storage recorded over the other
		if !format && blkChild.FsType == "btrfs" && (service.DeviceBusy(blkChild.Path) || service.FilesystemMountPoint(blkChild.UUID, mounted) != "") {
			message += blkChild.Path + "\n"
			continue
		}
		if !mountStorage(blkChild, name) {
			message += blkChild.Path + "\n"
		}
	}
	if len(message) > 0 {
		return ctx.JSON(http.StatusOK, model.Result{Success: common_err.SERVICE_ERROR, Message: message})
	}
	return ctx.JSON(http.StatusOK, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS)})
}

// mountStorage mounts the filesystem of blkChild under /media, records it by its UUID and tells the dashboard; false when it could not be mounted or recorded.
func mountStorage(blkChild model1.LSBLKModel, name string) bool {
	mountPoint := blkChild.GetMountPoint(name)
	// mount disk
	if output, err := service.MyService.Disk().MountDisk(blkChild.Path, mountPoint); err != nil {
		logger.Error("err", zap.Error(err), zap.String("mountPoint", mountPoint), zap.String("output", output))
		return false
	}

	var b model1.LSBLKModel
	retry := 3 // ugly workaround for lsblk not returning UUID after creating partition on time - need a better solution
	for b.UUID == "" && retry > 0 {
		time.Sleep(1 * time.Second)
		b = service.MyService.Disk().GetDiskInfo(blkChild.Path)
		retry--
	}

	// lsblk shows a Btrfs filesystem of several disks on one of them only, which may be another one
	if b.MountPoint == "" {
		b.MountPoint = service.FilesystemMountPoint(b.UUID, service.MyService.Disk().LSBLK(false))
	}
	seen := b.MountPoint != ""
	if !seen {
		b.MountPoint = mountPoint
	}
	m := model2.Volume{
		MountPoint: b.MountPoint,
		UUID:       b.UUID,
		CreatedAt:  time.Now().Unix(),
	}

	if err := service.MyService.Disk().SaveMountPointToDB(m); err != nil {
		if seen { // never the folder asked for on trust: it may be another storage's
			blkChild.MountPoint = b.MountPoint
			service.MyService.Disk().UmountPointAndRemoveDir(blkChild)
		}
		return false
	}

	// send notify to client
	go func(blkChild model1.LSBLKModel) {
		message := map[string]interface{}{
			"data": StorageMessage{
				Action: "ADDED",
				Path:   blkChild.Path,
				Volume: "/media/",
				Size:   blkChild.Size,
				Type:   blkChild.Tran,
			},
		}

		if err := service.MyService.Notify().SendNotify(messagePathStorageStatus, message); err != nil {
			logger.Error("error when sending notification", zap.Error(err), zap.String("message path", messagePathStorageStatus), zap.Any("message", message))
		}
	}(blkChild)
	return true
}

// @Param  pwd formData string true "user password"
// @Param  volume formData string true "mount point"
// @Success 200 {string} string "ok"
// @Router /disk/format [post]
func PutFormatStorage(ctx echo.Context) error {
	js := make(map[string]string)
	if err := ctx.Bind(&js); err != nil {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS), Data: err.Error()})
	}

	// requires password from user to confirm the action
	// if claims, err := jwt.ParseToken(c.GetHeader("Authorization"), false); err != nil || encryption.GetMD5ByStr(js["password"]) != claims.Password {
	// 	return ctx.JSON(http.StatusUnauthorized, model.Result{Success: common_err.PWD_INVALID, Message: common_err.GetMsg(common_err.PWD_INVALID)})
	// 	return
	// }

	path := js["path"]
	mountPoint := js["volume"]

	if len(path) == 0 {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}
	if service.SnapRAIDUses(mountPoint) {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: service.ErrStorageInSnapRAID.Error()})
	}

	if _, ok := diskMap[path]; ok {
		return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}

	diskMap[path] = "busying"

	defer service.MyService.Disk().RemoveLSBLKCache()
	defer delete(diskMap, path)
	diskInfo := service.MyService.Disk().GetDiskInfo(path)
	if service.SnapRAIDUses(diskInfo.MountPoint) {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: service.ErrStorageInSnapRAID.Error()})
	}
	// one disk of a Btrfs mirror formatted alone: the mirror would lose it and say so for ever; the mirror is deleted whole, from its RAID
	if diskInfo.FsType == "btrfs" && service.InBtrfsMirror(diskInfo.UUID) {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: service.ErrBtrfsMember.Error()})
	}
	if err := service.EraseRefusal(path, diskInfo, true); err != nil { // before anything is unmounted or erased
		status := http.StatusConflict
		if errors.Is(err, service.ErrNotABlockDevice) {
			status = http.StatusBadRequest
		}
		return ctx.JSON(status, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}
	// the merged storage is made of mount points: formatting one takes its files out of the merge
	if taken := raidTakenMounts(); diskInfo.MountPoint != "" && slices.Contains(taken, diskInfo.MountPoint) || diskInfo.UUID != "" && slices.Contains(taken, diskInfo.UUID) {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: "the merged storage or SnapRAID uses this storage: take it out of it first"})
	}
	if err := service.MyService.Disk().UmountPointAndRemoveDir(diskInfo); err != nil {
		return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.REMOVE_MOUNT_POINT_ERROR, Message: err.Error()})
	}

	if err := service.MyService.Disk().FormatDisk(path); err != nil {
		delete(diskMap, path)
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.FORMAT_ERROR, Message: common_err.GetMsg(common_err.FORMAT_ERROR)})
	}
	currentDisk := service.MyService.Disk().GetDiskInfo(path)
	for diskInfo.UUID == currentDisk.UUID {
		time.Sleep(1 * time.Second)
		currentDisk = service.MyService.Disk().GetDiskInfo(path)
	}
	if mountPoint == "" {
		mountPoint = currentDisk.GetMountPoint("")
	}

	if output, err := service.MyService.Disk().MountDisk(path, mountPoint); err != nil {
		return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: output})
	}

	m := model2.Volume{
		MountPoint: mountPoint,
		UUID:       currentDisk.UUID,
		CreatedAt:  time.Now().Unix(),
	}

	if err := service.MyService.Disk().SaveMountPointToDB(m); err != nil {
		return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}

	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS)})
}

// PutRenameStorage changes the filesystem label used by CasaOS as the storage
// name. It deliberately does not alter the filesystem contents or mount point.
func PutRenameStorage(ctx echo.Context) error {
	var request struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}

	if err := ctx.Bind(&request); err != nil {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS), Data: err.Error()})
	}

	request.Path = filepath.Clean(strings.TrimSpace(request.Path))
	request.Name = strings.TrimSpace(request.Name)
	if request.Path == "." || !strings.HasPrefix(request.Path, "/dev/") ||
		!storageLabelPattern.MatchString(request.Name) || len(request.Name) > storageLabelMaxLength {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "Storage name must contain only letters, numbers, or underscores and be 16 characters or fewer"})
	}

	diskInfo := service.MyService.Disk().GetDiskInfo(request.Path)
	fsType := strings.ToLower(diskInfo.FsType)
	if fsType != "ext2" && fsType != "ext3" && fsType != "ext4" {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "Only ext2, ext3, and ext4 storage can be renamed"})
	}

	if diskInfo.MountPoint == "/" || diskInfo.MountPoint == "/boot" ||
		diskInfo.MountPoint == "/boot/efi" || strings.HasPrefix(diskInfo.MountPoint, "/boot/") {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "System storage cannot be renamed"})
	}

	if err := service.MyService.Disk().RenameStorage(request.Path, request.Name); err != nil {
		return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}

	service.MyService.Disk().RemoveLSBLKCache()
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS)})
}

func DeleteStorage(ctx echo.Context) error {
	js := make(map[string]string)
	if err := ctx.Bind(&js); err != nil {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS), Data: err.Error()})
	}

	// requires password from user to confirm the action
	// if claims, err := jwt.ParseToken(c.GetHeader("Authorization"), false); err != nil || encryption.GetMD5ByStr(js["password"]) != claims.Password {
	// 	return ctx.JSON(http.StatusUnauthorized, model.Result{Success: common_err.PWD_INVALID, Message: common_err.GetMsg(common_err.PWD_INVALID)})
	// 	return
	// }

	path := js["path"]
	mountPoint := js["volume"]

	if len(path) == 0 || len(mountPoint) == 0 {
		return ctx.JSON(common_err.CLIENT_ERROR, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}
	if service.SnapRAIDUses(mountPoint) {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: service.ErrStorageInSnapRAID.Error()})
	}

	if _, ok := diskMap[path]; ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	diskInfo := service.MyService.Disk().GetDiskInfo(path)
	if service.SnapRAIDUses(diskInfo.MountPoint) {
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: service.ErrStorageInSnapRAID.Error()})
	}
	if err := service.UnmountRefusal(path, diskInfo); err != nil { // before anything is unmounted and its folder removed
		status := http.StatusConflict
		if errors.Is(err, service.ErrNotABlockDevice) {
			status = http.StatusBadRequest
		}
		return ctx.JSON(status, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}
	if diskInfo.MountPoint != mountPoint { // a list older than the box: what is there now is not what was asked to be removed
		return ctx.JSON(http.StatusConflict, model.Result{Success: common_err.SERVICE_ERROR, Message: fmt.Sprintf("%s is not mounted on %s", path, mountPoint)})
	}
	if err := service.MyService.Disk().UmountPointAndRemoveDir(diskInfo); err != nil {
		return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.REMOVE_MOUNT_POINT_ERROR, Message: err.Error()})
	}
	if err := service.MyService.Shares().DeleteShare(mountPoint); err != nil {
		logger.Error("error when deleting share by mount point", zap.Error(err), zap.String("mount point", mountPoint))
	}

	// delete data
	defer func() {
		if err := service.MyService.Disk().DeleteMountPointFromDB(path, mountPoint); err != nil {
			logger.Error("error when deleting mount point from database", zap.Error(err))
		}
	}()
	defer service.MyService.Disk().RemoveLSBLKCache()

	// send notify to client
	go func() {
		message := map[string]interface{}{
			"data": StorageMessage{
				Action: "REMOVED",
				Path:   path,
				Volume: mountPoint,
				Size:   0,
				Type:   "",
			},
		}

		if err := service.MyService.Notify().SendNotify(messagePathStorageStatus, message); err != nil {
			logger.Error("error when sending notification", zap.Error(err), zap.String("message path", messagePathStorageStatus), zap.Any("message", message))
		}
	}()

	return ctx.JSON(http.StatusOK, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS)})
}
