package v1

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/model"
	"github.com/ReCasaOS/CasaOS-Common/utils/common_err"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/common"
	model1 "github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service"
	model2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
	"github.com/labstack/echo/v4"
	"github.com/shirou/gopsutil/v3/disk"
	"go.uber.org/zap"
)

const messagePathStorageStatus = common.ServiceName + ":storage_status"

// nvmeTemperature is the kernel's temperature of an NVMe disk, a var for the tests.
var nvmeTemperature = service.NVMeTemperature

type StorageMessage struct {
	Type   string `json:"type"`   // sata,usb
	Action string `json:"action"` // remove add
	Path   string `json:"path"`
	Volume string `json:"volume"`
	Size   uint64 `json:"size"`
}

// @Summary disk list
// @Produce  application/json
// @Accept application/json
// @Tags disk
// @Security ApiKeyAuth
// @Success 200 {string} string "ok"
// @Router /disk/list [get]
func GetDiskList(ctx echo.Context) error {
	blkList := service.MyService.Disk().LSBLK(false)

	dbList, err := service.MyService.Disk().GetSerialAllFromDB()
	if err != nil {
		logger.Error("error when getting all volumes from database", zap.Error(err))
		return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}

	part := make(map[string]int64, len(dbList))
	for _, v := range dbList {
		part[v.MountPoint] = v.CreatedAt
	}

	disks := []model1.Drive{}
	avail := []model1.Drive{}

	var systemDisk *model1.LSBLKModel

	for _, currentDisk := range blkList {
		childre := []model1.DiskChildren{}
		supported := true
		if len(currentDisk.Children) > 0 {
			for _, v := range currentDisk.Children {
				if !service.IsFormatSupported(v) {
					supported = false
				}
				t := model1.DiskChildren{
					Name:      v.Name,
					Size:      v.Size,
					Format:    v.FsType,
					Label:     v.Label,
					Supported: service.IsFormatSupported(v),
				}
				childre = append(childre, t)
			}
		} else {
			if !service.IsFormatSupported(currentDisk) {
				supported = false
			}
		}

		disk := model1.Drive{
			Serial:         currentDisk.Serial,
			Label:          currentDisk.UniqueLabel(),
			Name:           currentDisk.Name,
			Size:           currentDisk.Size,
			Path:           currentDisk.Path,
			Model:          currentDisk.Model,
			ChildrenNumber: len(currentDisk.Children),
			Children:       childre,
			Supported:      supported,
		}

		if currentDisk.Rota {
			disk.DiskType = "HDD"
		} else {
			disk.DiskType = "SSD"
		}
		if currentDisk.Tran == "usb" {
			disk.DiskType = "USB"
		}

		temp := service.MyService.Disk().SmartCTL(currentDisk.Path)
		disk.Temperature = temp.Temperature.Current
		if now, ok := nvmeTemperature(currentDisk.Name); ok { // SmartCTL's read is cached, the kernel's is of now
			disk.Temperature = now
		}
		disk.SmartStatus = temp.SmartHealth()
		disk.Health = strconv.FormatBool(disk.SmartStatus != model1.SmartHealthFailed)

		if systemDisk == nil {
			// go 5 level deep to look for system block device by mount point being "/"
			systemDisk := service.WalkDisk(currentDisk, 5, func(blk model1.LSBLKModel) bool { return blk.MountPoint == "/" })

			if systemDisk != nil {
				disk.Model = "System"
				if strings.Contains(systemDisk.SubSystems, "mmc") {
					disk.DiskType = "MMC"
				} else if strings.Contains(systemDisk.SubSystems, "usb") {
					disk.DiskType = "USB"
				}
				disks = append(disks, disk)
				continue
			}
		}

		if !service.IsDiskSupported(currentDisk) {
			continue
		}

		// Only direct children used to be looked at for a mount point, so a disk
		// whose partitions were RAID members, or held a volume group, was offered
		// for formatting.
		if !service.DiskInUse(currentDisk) {
			disk.NeedFormat = !service.HoldsMountableFilesystem(currentDisk)
			avail = append(avail, disk)
		}

		disks = append(disks, disk)
	}

	data := map[string]interface{}{
		"disks": disks,
		"avail": avail,
	}

	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: data})
}

// @Summary disk list
// @Produce  application/json
// @Accept application/json
// @Tags disk
// @Security ApiKeyAuth
// @Success 200 {string} string "ok"
// @Router /disk/list [get]

func DeleteDisksUmount(ctx echo.Context) error {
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

	if len(path) == 0 {
		return ctx.JSON(common_err.CLIENT_ERROR, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}

	release, ok := holdDisks(path)
	if !ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	defer release()

	diskInfo := service.MyService.Disk().GetDiskInfo(path)
	if err := service.UnmountRefusal(path, diskInfo); err != nil { // before anything is unmounted and its folder removed
		status := http.StatusConflict
		if errors.Is(err, service.ErrNotABlockDevice) {
			status = http.StatusBadRequest
		}
		return ctx.JSON(status, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}
	if len(diskInfo.Children) == 0 && service.IsDiskSupported(diskInfo) {
		t := diskInfo
		t.Children = nil
		diskInfo.Children = append(diskInfo.Children, t)
	}
	for _, v := range diskInfo.Children {
		if err := service.MyService.Disk().UmountPointAndRemoveDir(v); err != nil {
			return ctx.JSON(http.StatusInternalServerError, model.Result{Success: common_err.REMOVE_MOUNT_POINT_ERROR, Message: err.Error()})
		}

		// delete data
		if err := service.MyService.Disk().DeleteMountPointFromDB(v.Path, v.MountPoint); err != nil {
			logger.Error("error when deleting mount point from database", zap.Error(err), zap.String("path", v.Path), zap.String("mount point", v.MountPoint))
		}

		if err := service.MyService.Shares().DeleteShare(v.MountPoint); err != nil {
			logger.Error("error when deleting share by mount point", zap.Error(err), zap.String("mount point", v.MountPoint))
		}
	}

	service.MyService.Disk().RemoveLSBLKCache()

	// send notify to client
	go func() {
		message := map[string]interface{}{
			"data": StorageMessage{
				Action: "REMOVED",
				Path:   path,
				Volume: "",
				Size:   0,
				Type:   "",
			},
		}

		if err := service.MyService.Notify().SendNotify(messagePathStorageStatus, message); err != nil {
			logger.Error("error when sending notification", zap.Error(err), zap.String("message path", messagePathStorageStatus), zap.Any("message", message))
		}
	}()

	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: path})
}

// GetRAIDArrays lists the software RAID arrays (md) and the Btrfs mirrors, and the state of each, as
// the kernel shows them: read only.
func GetRAIDArrays(ctx echo.Context) error {
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: service.AllRAIDArrays("/sys")})
}

// raidAnswer answers a refused or failed repair: what the person can fix
// (no such array, a disk that cannot join, mdadm missing) as 400 or 409, the
// rest as 500. The reason is in Message and Data, for the dashboard to show.
func raidAnswer(ctx echo.Context, err error) error {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, service.ErrNoRAIDArray):
		status = http.StatusNotFound
	case errors.Is(err, service.ErrRAIDDiskNotFree), errors.Is(err, service.ErrRAIDDiskTooSmall), errors.Is(err, service.ErrRAIDNotFaulty),
		errors.Is(err, service.ErrRAIDLevel), errors.Is(err, service.ErrRAIDTooFewDisks), errors.Is(err, service.ErrRAIDSameDisk), errors.Is(err, service.ErrRAIDConsent),
		errors.Is(err, service.ErrRAIDNotMirror), errors.Is(err, service.ErrRAIDNotMember), errors.Is(err, service.ErrRAIDFilesystem), errors.Is(err, service.ErrRAIDEngine), errors.Is(err, service.ErrRAIDNoSuchDisk), errors.Is(err, service.ErrBtrfsScrubHour):
		status = http.StatusBadRequest
	case errors.Is(err, service.ErrRAIDWhole), errors.Is(err, service.ErrRAIDNotRunning), errors.Is(err, service.ErrNoMDADM), errors.Is(err, service.ErrRAIDNotSettled),
		errors.Is(err, service.ErrRAIDSystem), errors.Is(err, service.ErrRAIDPooled), errors.Is(err, service.ErrRAIDLayered), errors.Is(err, service.ErrRAIDInUse),
		errors.Is(err, service.ErrNoBtrfsProgs), errors.Is(err, service.ErrNoBtrfsKernel), errors.Is(err, service.ErrRAIDNotManaged), errors.Is(err, service.ErrRAIDNoRoom):
		status = http.StatusConflict
	}
	return ctx.JSON(status, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error(), Data: err.Error()})
}

// PostRAIDDisk wipes a blank disk and adds it to an array that lacks one. The
// body names the disk twice, its path and its name typed again by the person
// ({"path": "/dev/sdd", "confirm": "sdd"}): it is erased.
func PostRAIDDisk(ctx echo.Context) error {
	var request struct {
		Path    string `json:"path"`
		Confirm string `json:"confirm"`
	}
	if err := ctx.Bind(&request); err != nil || request.Path == "" || request.Confirm != strings.TrimPrefix(request.Path, "/dev/") {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "the disk's name was not typed again", Data: "the disk's name was not typed again"})
	}
	release, ok := holdDisks(request.Path)
	if !ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	defer release()
	defer service.MyService.Disk().RemoveLSBLKCache()

	array, err := service.RAIDArrayNamed("/sys", ctx.Param("name"))
	if err != nil {
		return raidAnswer(ctx, err)
	}
	disk, err := service.RAIDCandidate(service.MyService.Disk().LSBLK(false), request.Path, array.ComponentSize)
	if err != nil {
		return raidAnswer(ctx, err)
	}
	if array.Engine == "btrfs" {
		if err := service.AddBtrfsDisk(array, disk); err != nil {
			logger.Error("error when adding a disk to a Btrfs mirror", zap.Error(err), zap.String("mirror", array.Name), zap.String("disk", disk.Path))
			return raidAnswer(ctx, err)
		}
		array, _ = service.RAIDArrayNamed("/sys", array.Name)
		return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
	}
	if err := service.AddRAIDDisk(array, disk); err != nil {
		logger.Error("error when adding a disk to a RAID array", zap.Error(err), zap.String("array", array.Path), zap.String("disk", disk.Path))
		return raidAnswer(ctx, err)
	}
	array, _ = service.RAIDArrayNamed("/sys", array.Name)
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}

// raidBackupFile is where mdadm may keep the copy of the data it cannot move in place during a reshape: on the system disk, never on the array.
func raidBackupFile(array string) string {
	return filepath.Join(config.AppInfo.DBPath, "raid-"+array+".backup")
}

// PostRAIDLevel changes the RAID 1 called :name to a RAID 5, with a third disk that is blank and erased. A mirror of three has no third disk to give: the path is
// then the disk of its last drive, which is taken out, erased and put back as the third (it is told which when another is named). The body names the level and the disk twice,
// its path and its name typed again by the person ({"level": "raid5", "path": "/dev/sdd", "confirm": "sdd"}). It answers once the reshape has started; it goes on
// in the background, and the array reads "reshaping" until it is over. RAID 5 is the only level offered.
func PostRAIDLevel(ctx echo.Context) error {
	var request struct {
		Level   string `json:"level"`
		Path    string `json:"path"`
		Confirm string `json:"confirm"`
	}
	if err := ctx.Bind(&request); err != nil || request.Path == "" || request.Confirm != strings.TrimPrefix(request.Path, "/dev/") {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "the disk's name was not typed again", Data: "the disk's name was not typed again"})
	}
	if request.Level != "raid5" {
		return raidAnswer(ctx, service.ErrRAIDLevel)
	}
	release, ok := holdDisks(request.Path)
	if !ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	defer release()
	defer service.MyService.Disk().RemoveLSBLKCache()

	array, err := service.RAIDArrayNamed("/sys", ctx.Param("name"))
	if err != nil {
		return raidAnswer(ctx, err)
	}
	if array.Engine == "btrfs" {
		return raidAnswer(ctx, service.ErrRAIDLevel)
	}
	var change error
	if array.Level == "raid1" && array.Disks == 3 {
		disk, member, err := service.RAIDFreeableDisk(service.MyService.Disk().LSBLK(false), array, request.Path)
		if err != nil {
			return raidAnswer(ctx, err)
		}
		change = service.RAIDTrioToRAID5(array, disk, member, raidBackupFile(array.Name))
	} else {
		disk, err := service.RAIDCandidate(service.MyService.Disk().LSBLK(false), request.Path, array.ComponentSize)
		if err != nil {
			return raidAnswer(ctx, err)
		}
		change = service.RAIDToRAID5(array, disk, raidBackupFile(array.Name))
	}
	if change != nil {
		logger.Error("error when changing a RAID array to RAID 5", zap.Error(change), zap.String("array", array.Path), zap.String("disk", request.Path))
		return raidAnswer(ctx, change)
	}
	array, _ = service.RAIDArrayNamed("/sys", array.Name)
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}

// PostRAIDFilesystem makes the filesystem on the array :name take all the room the array has, which it has more of after a reshape. It answers 409 while the array
// is not healthy and idle, and 400 for a filesystem that is not ext2, ext3 or ext4.
func PostRAIDFilesystem(ctx echo.Context) error {
	array, err := service.RAIDArrayNamed("/sys", ctx.Param("name"))
	if err != nil {
		return raidAnswer(ctx, err)
	}
	// a Btrfs mirror takes the room of a disk added by itself
	if array.Engine == "btrfs" {
		return raidAnswer(ctx, service.ErrRAIDFilesystem)
	}
	release, ok := holdDisks(array.Path)
	if !ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	defer release()
	defer service.MyService.Disk().RemoveLSBLKCache()

	if err := service.GrowRAIDFilesystem(array, service.MyService.Disk().GetDiskInfo(array.Path).FsType, raidBackupFile(array.Name)); err != nil {
		logger.Error("error when growing the filesystem of a RAID array", zap.Error(err), zap.String("array", array.Path))
		return raidAnswer(ctx, err)
	}
	array, _ = service.RAIDArrayNamed("/sys", array.Name)
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}

// PostRAIDArray makes an array of the blank disks it names, puts a filesystem on it and mounts it as a storage called name, as Create Storage does for one disk.
// The disks are erased: the body repeats the name ({"name": "Data", "confirm": "Data", "level": "raid1", "disks": ["/dev/sdb", "/dev/sdc"]}).
func PostRAIDArray(ctx echo.Context) error {
	var request struct {
		Name    string   `json:"name"`
		Level   string   `json:"level"`
		Disks   []string `json:"disks"`
		Confirm string   `json:"confirm"`
		// Engine is md (mdadm, the default) or btrfs (a Btrfs mirror: raid1 only)
		Engine string `json:"engine"`
		// AcceptDataLoss is what a RAID 0 asks for in addition: it has no protection
		AcceptDataLoss bool `json:"accept_data_loss"`
	}
	if err := ctx.Bind(&request); err != nil || request.Name == "" || request.Confirm != request.Name {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "the name of the storage was not typed again", Data: "the name of the storage was not typed again"})
	}
	if len(request.Name) > storageLabelMaxLength || !storageLabelPattern.MatchString(request.Name) {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "a storage name is letters, digits and underscores, 16 at most", Data: "a storage name is letters, digits and underscores, 16 at most"})
	}
	switch request.Engine {
	case "", "md":
		if request.Level == "raid0" && !request.AcceptDataLoss {
			return raidAnswer(ctx, service.ErrRAIDConsent)
		}
	case "btrfs":
		if request.Level != "raid1" {
			return raidAnswer(ctx, service.ErrRAIDLevel)
		}
	default:
		return raidAnswer(ctx, service.ErrRAIDEngine)
	}
	release, ok := holdDisks(request.Disks...)
	if !ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	defer release()
	defer service.MyService.Disk().RemoveLSBLKCache()

	blk := service.MyService.Disk().LSBLK(false)
	disks := make([]model1.LSBLKModel, 0, len(request.Disks))
	for _, path := range request.Disks {
		disk, err := service.RAIDCandidate(blk, path, 0)
		if err != nil {
			return raidAnswer(ctx, err)
		}
		disks = append(disks, disk)
	}
	if request.Engine == "btrfs" {
		return postBtrfsMirror(ctx, request.Name, disks)
	}
	arrayPath, err := service.CreateRAIDArray(service.RAIDArrays("/sys"), request.Level, disks)
	if err != nil {
		logger.Error("error when making a RAID array", zap.Error(err), zap.String("level", request.Level), zap.Strings("disks", request.Disks))
		return raidAnswer(ctx, err)
	}
	// from here the disks are erased and the array exists: say which step failed, for the person to finish by hand
	if err := service.MyService.Disk().FormatDisk(arrayPath); err != nil {
		logger.Error("error when formatting a new RAID array", zap.Error(err), zap.String("array", arrayPath))
		return raidAnswer(ctx, fmt.Errorf("%s is made but could not be formatted: %w", arrayPath, err))
	}
	if !mountStorage(service.MyService.Disk().GetDiskInfo(arrayPath), request.Name) {
		return raidAnswer(ctx, fmt.Errorf("%s is made and formatted but could not be mounted", arrayPath))
	}
	array, _ := service.RAIDArrayNamed("/sys", strings.TrimPrefix(arrayPath, "/dev/"))
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}

// postBtrfsMirror makes the Btrfs mirror and mounts it as a storage called name; the mirror carries its filesystem, nothing is formatted after it.
func postBtrfsMirror(ctx echo.Context, name string, disks []model1.LSBLKModel) error {
	member, err := service.CreateBtrfsMirror(disks, name)
	if err != nil {
		logger.Error("error when making a Btrfs mirror", zap.Error(err), zap.String("name", name))
		if member == "" {
			return raidAnswer(ctx, err)
		}
		return raidAnswer(ctx, fmt.Errorf("the mirror on %s is made: %w", member, err))
	}
	service.MyService.Disk().RemoveLSBLKCache()
	if !mountStorage(service.MyService.Disk().GetDiskInfo(member), name) {
		return raidAnswer(ctx, fmt.Errorf("the mirror on %s is made but could not be mounted", member))
	}
	for _, a := range service.BtrfsArrays() {
		for _, m := range a.Members {
			if "/dev/"+m.Name == member {
				return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: a})
			}
		}
	}
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: member})
}

// raidArrayNamed is the array called name, read now; a var for the tests.
var raidArrayNamed = func(name string) (service.RAIDArray, error) { return service.RAIDArrayNamed("/sys", name) }

// removeRAIDDisk takes a member out of an array; a var for the tests.
var removeRAIDDisk = func(array service.RAIDArray, member string) error {
	if array.Engine == "btrfs" {
		return service.RemoveBtrfsDisk(array, member)
	}
	return service.RemoveRAIDDisk(array, member)
}

// DeleteRAIDDisk takes a failed disk (its member name, sdc1) out of an array. A Btrfs mirror moves its data off the disk after the answer, when the mark is gone:
// its disk is in use until then, which the other requests refuse by themselves.
func DeleteRAIDDisk(ctx echo.Context) error {
	array, err := raidArrayNamed(ctx.Param("name"))
	if err != nil {
		return raidAnswer(ctx, err)
	}
	release, ok := holdDisks(array.Path, "/dev/"+ctx.Param("member"))
	if !ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	defer release()
	// read again now that nothing else works on it: the disk may be out already
	if array, err = raidArrayNamed(array.Name); err != nil {
		return raidAnswer(ctx, err)
	}
	if err := removeRAIDDisk(array, ctx.Param("member")); err != nil {
		logger.Error("error when taking a disk out of a RAID array", zap.Error(err), zap.String("array", array.Path), zap.String("member", ctx.Param("member")))
		return raidAnswer(ctx, err)
	}
	defer service.MyService.Disk().RemoveLSBLKCache()
	array, _ = service.RAIDArrayNamed("/sys", array.Name)
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array})
}

// raidTakenMounts are the mount points and volume UUIDs a RAID array may not give up: the disks of the merged storage, and those SnapRAID protects or keeps its parity on,
// a var for the tests.
var raidTakenMounts = func() []string {
	var taken []string
	if merges, err := service.MyService.LocalStorage().GetMerges(nil); err == nil {
		for _, m := range merges {
			for _, v := range m.SourceVolumes {
				if v != nil {
					taken = append(taken, v.MountPoint, v.UUID)
				}
			}
		}
	}
	if state := service.SnapRAIDStatus(); state.Config != nil {
		for _, d := range state.Config.Data {
			taken = append(taken, d.Path)
		}
		taken = append(taken, state.Config.Parity...)
	}
	return taken
}

// DeleteRAIDArray deletes the array :name and everything on it: its filesystem is unmounted and forgotten, the array is stopped and each disk loses its RAID header, so that
// the disks read blank. The body repeats the array's name ({"confirm": "md0"}). It answers 409 while the system, the merged storage or SnapRAID is on the array, or when
// the array cannot be stopped: it is then mounted again, as it was.
func DeleteRAIDArray(ctx echo.Context) error {
	name := ctx.Param("name")
	var request struct {
		Confirm string `json:"confirm"`
	}
	if err := ctx.Bind(&request); err != nil || request.Confirm != name {
		return ctx.JSON(http.StatusBadRequest, model.Result{Success: common_err.INVALID_PARAMS, Message: "the array's name was not typed again", Data: "the array's name was not typed again"})
	}
	array, err := service.RAIDArrayNamed("/sys", name)
	if err != nil {
		return raidAnswer(ctx, err)
	}
	release, ok := holdDisks(array.Path)
	if !ok {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.DISK_BUSYING, Message: common_err.GetMsg(common_err.DISK_BUSYING)})
	}
	defer release()
	defer service.MyService.Disk().RemoveLSBLKCache()

	if array.Engine == "btrfs" {
		return deleteBtrfsMirror(ctx, array)
	}
	blk := service.MyService.Disk().GetDiskInfo(array.Path)
	if err := service.RAIDDeletable(blk, raidTakenMounts()); err != nil {
		return raidAnswer(ctx, err)
	}

	volumes := service.RAIDVolumes(blk)
	if err := service.MyService.Disk().UmountPointAndRemoveDir(blk); err != nil {
		logger.Error("error when unmounting a RAID array to delete it", zap.Error(err), zap.String("array", array.Path))
		return raidAnswer(ctx, fmt.Errorf("%w: %v", service.ErrRAIDInUse, err))
	}
	// the volume is looked up by the array, which is gone once it is stopped
	for _, v := range volumes {
		if err := service.MyService.Disk().DeleteMountPointFromDB(v.Path, v.MountPoint); err != nil {
			logger.Error("error when deleting mount point from database", zap.Error(err), zap.String("path", v.Path), zap.String("mount point", v.MountPoint))
		}
	}
	if err := service.DeleteRAIDArray(array); err != nil {
		logger.Error("error when deleting a RAID array", zap.Error(err), zap.String("array", array.Path))
		if errors.Is(err, service.ErrRAIDInUse) {
			for _, v := range volumes {
				if _, merr := service.MyService.Disk().MountDisk(v.Path, v.MountPoint); merr != nil {
					logger.Error("error when mounting a RAID array again", zap.Error(merr), zap.String("path", v.Path), zap.String("mount point", v.MountPoint))
					continue
				}
				if serr := service.MyService.Disk().SaveMountPointToDB(model2.Volume{MountPoint: v.MountPoint, UUID: v.UUID, CreatedAt: time.Now().Unix()}); serr != nil {
					logger.Error("error when saving a RAID array's mount point again", zap.Error(serr), zap.String("mount point", v.MountPoint))
				}
			}
		}
		return raidAnswer(ctx, err)
	}
	for _, v := range volumes {
		if err := service.MyService.Shares().DeleteShare(v.MountPoint); err != nil {
			logger.Error("error when deleting share by mount point", zap.Error(err), zap.String("mount point", v.MountPoint))
		}
	}

	go func() {
		message := map[string]interface{}{"data": StorageMessage{Action: "REMOVED", Path: array.Path}}
		if err := service.MyService.Notify().SendNotify(messagePathStorageStatus, message); err != nil {
			logger.Error("error when sending notification", zap.Error(err), zap.String("message path", messagePathStorageStatus), zap.Any("message", message))
		}
	}()
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: array.Path})
}

func GetDiskSize(ctx echo.Context) error {
	path := ctx.QueryParam("path")
	if len(path) == 0 {
		return ctx.JSON(common_err.CLIENT_ERROR, model.Result{Success: common_err.INVALID_PARAMS, Message: common_err.GetMsg(common_err.INVALID_PARAMS)})
	}
	p, err := disk.Usage(path)
	if err != nil {
		return ctx.JSON(common_err.SERVICE_ERROR, model.Result{Success: common_err.SERVICE_ERROR, Message: err.Error()})
	}
	data := map[string]interface{}{
		"path": path,
		"free": p.Free,
		"used": p.Used,
	}
	return ctx.JSON(common_err.SUCCESS, model.Result{Success: common_err.SUCCESS, Message: common_err.GetMsg(common_err.SUCCESS), Data: data})
}
