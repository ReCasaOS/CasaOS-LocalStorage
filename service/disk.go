package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/ioutil"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/exec"
	"github.com/ReCasaOS/CasaOS-Common/utils/file"
	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/codegen/message_bus"
	"github.com/ReCasaOS/CasaOS-LocalStorage/common"
	"github.com/ReCasaOS/CasaOS-LocalStorage/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/config"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/fstab"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/mount"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/partition"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/utils/command"
	model2 "github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
	jsoniter "github.com/json-iterator/go"
	"github.com/moby/sys/mountinfo"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

type DiskService interface {
	EnsureDefaultMergePoint() bool
	AddPartition(path string) error
	DeletePartition(path string) error
	CheckSerialDiskMount() []string
	FormatDisk(path string) error
	GetDiskInfo(path string) model.LSBLKModel
	GetFilesystemLabel(path string) string
	GetPersistentTypeByUUID(uuid string) string
	GetUSBDriveStatusList() []model.USBDriveStatus
	LSBLK(isUseCache bool) []model.LSBLKModel
	MountDisk(path, volume string) (string, error)
	RenameStorage(path, name string) error
	RemoveLSBLKCache()
	SmartCTL(path string) model.SmartctlA
	SmartFresh(path string) model.SmartctlA
	UmountPointAndRemoveDir(m model.LSBLKModel) error
	UmountUSB(path string) error

	UpdateMountPointInDB(m model2.Volume) error
	DeleteMountPointFromDB(path, mountPoint string) error
	GetSerialAllFromDB() ([]model2.Volume, error)
	SaveMountPointToDB(m model2.Volume) error
	InitCheck()
	GetSystemDf() (model.DFDiskSpace, error)
}

type diskService struct {
	db *gorm.DB
}

const (
	PersistentTypeNone   = "none"
	PersistentTypeFStab  = "fstab"
	PersistentTypeCasaOS = "casaos"
)

var (
	ErrVolumeWithEmptyUUID = errors.New("cannot save volume with empty uuid")
	json2                  = jsoniter.ConfigCompatibleWithStandardLibrary
)

func (d *diskService) EnsureDefaultMergePoint() bool {
	// a merge anywhere keeps mergerfs enabled: one that is not on /DATA has to be mounted again at the next boot as much as the one that is
	existingMerges, err := MyService.LocalStorage().GetMergeAllFromDB(nil)
	if err != nil {
		panic(err)
	}

	if len(existingMerges) > 0 {
		config.ServerInfo.EnableMergerFS = "true"
		return true
	}

	// Do not create the historical system-backed merge when there is no
	// configured pool. The first external-only merge must be initialized by
	// the API after the user selects its source volumes.
	config.ServerInfo.EnableMergerFS = "false"
	if config.Cfg != nil {
		config.Cfg.Section("server").Key("EnableMergerFS").SetValue("false")
		if err := config.Cfg.SaveTo(config.LocalStorageConfigFilePath); err != nil {
			logger.Error("failed to persist disabled mergerfs state", zap.Error(err))
			return false
		}
	}
	return true
}

func (d *diskService) RemoveLSBLKCache() {
	key := "system_lsblk"
	Cache.Delete(key)
}

func (d *diskService) UmountUSB(path string) error {
	// by bash, as MountDisk: "source" is no program to run, and the path is an argument, not text of a command
	helper := filepath.Join(config.AppInfo.ShellPath, "local-storage-helper.sh")
	if out, err := osexec.Command("bash", "-c", `source "$0"; UDEVILUmount "$1"`, helper, path).CombinedOutput(); err != nil {
		logger.Error("error when ejecting", zap.Error(err), zap.String("path", path), zap.String("output", string(out)))
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out))) // what udevil said, for the dashboard
	}

	return nil
}

// SmartFresh reads a disk's SMART now, never waking a disk asleep, for the alerts' look at the
// disks: SmartCTL keeps its read (see smartKeep). A read that tells the disk's health (ok or failed)
// replaces SmartCTL's; one of a disk asleep or that did not answer leaves the dashboard's as it was.
// The caller runs it inside SpindownQuiet.
func (d *diskService) SmartFresh(path string) model.SmartctlA {
	m, _ := healthOf(path)
	if state := m.HealthState(); state == model.HealthOK || state == model.HealthFailed {
		Cache.Set("system_smart_"+path, m, smartKeep(m))
	}
	return m
}

// smartctlRun is smartctl -a -n standby -j on a disk, a var for the tests.
var smartctlRun = command.ExecSmartCTLByPath

// smartctlOf is smartctlRun on a disk that has SMART to ask, nil on a virtual one.
func smartctlOf(path string) []byte {
	if VirtualDisk(path) {
		return nil
	}
	return smartctlRun(path)
}

// healthOf is what a disk says of its health: smartctl's report, or the kernel's registers for an
// eMMC. False when there is no answer at all.
func healthOf(path string) (model.SmartctlA, bool) {
	var m model.SmartctlA
	if m.EMMC = EMMCHealth(filepath.Base(path)); m.EMMC != nil {
		return m, true
	}
	buf := smartctlOf(path)
	if buf == nil {
		return m, false
	}
	_ = json2.Unmarshal(buf, &m)
	return m, true
}

// smartKeep is how long a SMART read is kept: a day, so that a disk that sleeps is left alone. Ten
// minutes for a disk asleep or that did not answer, and for an NVMe disk: it has no platters to
// leave asleep, and on a kernel that gives no temperature the dashboard's would be a day old.
func smartKeep(m model.SmartctlA) time.Duration {
	if m.SmartHealth() == model.SmartHealthUnavailable || m.NvmeSmartHealthInformationLog != nil {
		return time.Minute * 10
	}
	return time.Hour * 24
}

// readSmart reads a disk's health and caches it under key, as long as smartKeep says.
func (d *diskService) readSmart(key, path string) model.SmartctlA {
	m, answered := healthOf(path)
	if !answered {
		Cache.Set(key, m, time.Minute*10)
		return m
	}
	if !reflect.DeepEqual(m, model.SmartctlA{}) {
		Cache.Set(key, m, smartKeep(m))
	}
	return m
}

func (d *diskService) SmartCTL(path string) model.SmartctlA {
	key := "system_smart_" + path
	if result, ok := Cache.Get(key); ok {

		res, ok := result.(model.SmartctlA)
		if ok {
			return res
		}
	}
	return d.readSmart(key, path)
}

// 格式化硬盘
func (d *diskService) FormatDisk(path string) error {
	// wait for partition path to be ready
	count := 5
	for count > 0 {
		if _, err := os.Stat(path); err != nil {
			if os.IsNotExist(err) {
				time.Sleep(1 * time.Second)
				count--
				continue
			}
			logger.Error("error when checking partition path", zap.Error(err), zap.String("path", path))
			return err
		}
		break
	}

	logger.Info("formatting partition...", zap.String("path", path))
	if err := partition.FormatPartition(path); err != nil {
		logger.Error("failed to format partition", zap.Error(err), zap.String("path", path))
		return err
	}

	return nil
}

// RenameStorage updates the filesystem label without changing any filesystem
// contents or mount configuration.
func (d *diskService) RenameStorage(path, name string) error {
	if _, err := command.ExecuteCommand("e2label", path, name); err != nil {
		logger.Error("failed to rename storage", zap.Error(err), zap.String("path", path), zap.String("name", name))
		return err
	}

	return nil
}

// 移除挂载点,删除目录
func (d *diskService) UmountPointAndRemoveDir(m model.LSBLKModel) error {
	if len(m.MountPoint) > 0 {
		if err := mount.UmountByMountPoint(m.MountPoint); err != nil {
			logger.Error("error when umounting partition", zap.Error(err), zap.String("path", m.Path), zap.String("mount point", m.MountPoint))
			return err
		}
		if err := file.RMDir(m.MountPoint); err != nil {
			logger.Error("error when removing mount point directory", zap.Error(err), zap.String("path", m.Path), zap.String("mount point", m.MountPoint))
			return err
		}
	}
	for _, p := range m.Children {
		if len(p.MountPoint) > 0 {

			if err := mount.UmountByMountPoint(p.MountPoint); err != nil {
				logger.Error("error when umounting partition", zap.Error(err), zap.String("path", p.Path), zap.String("mount point", p.MountPoint))
				return err
			}
			if err := file.RMDir(p.MountPoint); err != nil {
				logger.Error("error when removing mount point directory", zap.Error(err), zap.String("path", p.Path), zap.String("mount point", p.MountPoint))
				return err
			}
		}
	}

	return nil
}

// part
func (d *diskService) AddPartition(path string) error {
	logger.Info("creating partition table...", zap.String("path", path))
	if err := partition.CreatePartitionTable(path); err != nil {
		logger.Error("failed to create partition table", zap.Error(err), zap.String("path", path))
		return err
	}

	logger.Info("creating partition...", zap.String("path", path))
	partitions, err := partition.AddPartition(path)
	if err != nil {
		logger.Error("failed to create partition", zap.Error(err), zap.String("path", path))
		return err
	}

	for _, p := range partitions {
		partitionPath := p.LSBLKProperties["PATH"]

		// wait for partition path to be ready
		count := 5
		for count > 0 {
			if _, err := os.Stat(partitionPath); err != nil {
				if os.IsNotExist(err) {
					time.Sleep(1 * time.Second)
					count--
					continue
				}
				logger.Error("error when checking partition path", zap.Error(err), zap.String("path", partitionPath))
				return err
			}
			break
		}

		logger.Info("formatting partition...", zap.String("path", partitionPath))
		if err := partition.FormatPartition(partitionPath); err != nil {
			logger.Error("failed to format partition", zap.Error(err), zap.String("path", partitionPath))
			return err
		}
	}

	return nil
}

func (d *diskService) DeletePartition(path string) error {
	// check if path exists
	if !file.Exists(path) {
		return errors.New("device " + path + " does not exists")
	}

	logger.Info("trying to get all partitions of device...", zap.String("path", path))
	partitions, err := partition.GetPartitions(path)
	if err != nil {
		logger.Error("error when getting all partitions of device", zap.Error(err), zap.String("path", path))
		return err
	}

	for _, p := range partitions {

		n, err := strconv.Atoi(p.PARTXProperties["NR"])
		if err != nil {
			logger.Error("error when converting partition number to int", zap.Error(err), zap.String("path", path), zap.String("partition number", p.PARTXProperties["NR"]))
			return err
		}

		logger.Info("trying to delete partition...", zap.String("path", p.LSBLKProperties["PATH"]))
		if err := partition.DeletePartition(path, n); err != nil {
			logger.Error("error when deleting partition", zap.Error(err), zap.String("path", p.LSBLKProperties["PATH"]))
			return err
		}
	}

	return nil
}

// get disk details
func (d *diskService) LSBLK(isUseCache bool) []model.LSBLKModel {
	key := "system_lsblk"

	if isUseCache {
		if result, ok := Cache.Get(key); ok {
			if res, ok := result.([]model.LSBLKModel); ok {
				return res
			}
		}
	}

	str := command.ExecLSBLK()
	if str == nil {
		logger.Error("Failed to exec shell - lsblk exec error")
		return nil
	}

	blkList, err := ParseBlockDevices(str)
	if err != nil {
		logger.Error("Failed to parse block devices from output of lsblk", zap.Error(err))
	}

	var fsused uint64

	result := make([]model.LSBLKModel, 0)

	for _, blk := range blkList {

		if blk.Type == "loop" || blk.RO {
			continue
		}

		fsused = 0

		var blkChildren []model.LSBLKModel
		smart := MyService.Disk().SmartCTL(blk.Path)
		for _, child := range blk.Children {
			if child.RM {

				// if strings.ToLower(strings.TrimSpace(child.State)) != "ok" {
				// 	health = false
				// }
				f, _ := strconv.ParseUint(child.FSUsed.String(), 10, 64)
				fsused += f
			}
			blkChildren = append(blkChildren, child)
		}
		if smart.SmartHealth() != model.SmartHealthFailed {
			blk.Health = "OK"
		}

		// A disk with no partitions carries its own filesystem: keep lsblk's
		// fsused instead of replacing it with the (empty) sum of its children.
		if len(blk.Children) > 0 {
			blk.FSUsed = json.Number(fmt.Sprintf("%d", fsused))
		}
		blk.Children = blkChildren
		if fsused > 0 {
			blk.UsedPercent, err = strconv.ParseFloat(fmt.Sprintf("%.4f", float64(fsused)/float64(blk.Size)), 64)
			if err != nil {
				logger.Error("Failed to parse float", zap.Error(err))
			}
		}
		result = append(result, blk)
	}

	if len(result) > 0 {
		Cache.Set(key, result, time.Second*100)
	}

	return result
}

func (d *diskService) GetDiskInfo(path string) model.LSBLKModel {
	str := command.ExecLSBLKByPath(path)
	if str == nil {
		logger.Error("Failed to exec shell - lsblk exec error")
		return model.LSBLKModel{}
	}

	blkList, err := ParseBlockDevices(str)
	if err != nil {
		logger.Error("Failed to parse block devices from output of lsblk", zap.Error(err))
		return model.LSBLKModel{}
	}

	blk := model.LSBLKModel{}
	if len(blkList) > 0 {
		blk = blkList[0]
	}
	return blk
}

func (d *diskService) GetFilesystemLabel(path string) string {
	return command.ExecFilesystemLabel(path)
}

func (d *diskService) MountDisk(path, mountPoint string) (string, error) {
	logger.Info("trying to mount...", zap.String("path", path), zap.String("mountPoint", mountPoint))

	// check if path is already mounted at mountPoint
	if mountInfoList, err := mountinfo.GetMounts(func(i *mountinfo.Info) (skip bool, stop bool) {
		if i.Source == path && i.Mountpoint == mountPoint {
			return false, true
		}
		return true, false
	}); err != nil {
		logger.Error("error when trying to get mount info", zap.Error(err))
		return "", err
	} else if len(mountInfoList) > 0 {
		logger.Info("already mounted", zap.String("path", path), zap.String("mount point", mountPoint))
		return "", nil
	}

	if err := file.IsNotExistMkDir(mountPoint); err != nil {
		logger.Error("error when checking if mount point already exists, or when creating the mount point if it does not exists", zap.Error(err), zap.String("mount point", mountPoint))
		return "", err
	}

	// The device and the mount point are arguments of the shell, never part of its
	// command line: the mount point is made of the label and the model of the disk,
	// which say what they like ("My Passport", or a command).
	helper := filepath.Join(config.AppInfo.ShellPath, "local-storage-helper.sh")
	if out, err := osexec.Command("bash", "-c", `source "$0"; do_mount "$1" "$2"`, helper, path, mountPoint).CombinedOutput(); err != nil {
		logger.Error("error when mounting", zap.Error(err), zap.String("path", path), zap.String("mount point", mountPoint), zap.String("output", string(out)))
		return string(out), err
	}

	// return "", partition.ProbePartition(path)
	return "", nil
}

func (d *diskService) SaveMountPointToDB(m model2.Volume) error {
	if m.UUID == "" {
		return ErrVolumeWithEmptyUUID
	}

	var existing model2.Volume

	result := d.db.Where(&model2.Volume{UUID: m.UUID}).Limit(1).Find(&existing)

	if result.Error != nil {
		logger.Error("error when querying volume by UUID", zap.Error(result.Error), zap.Any("uuid", m.UUID))
		return result.Error
	}

	if result.RowsAffected > 0 {
		m.ID = existing.ID
	}

	if result := d.db.Save(&m); result.Error != nil {
		logger.Error("error when saving volume to db", zap.Error(result.Error), zap.Any("volume", m))
		return result.Error
	}

	return nil
}

func (d *diskService) UpdateMountPointInDB(m model2.Volume) error {
	result := d.db.Model(&model2.Volume{}).Where(&model2.Volume{UUID: m.UUID}).Update("mount_point", m.MountPoint)
	if result.Error != nil {
		logger.Error("error when updating mount point in db by UUID", zap.Error(result.Error), zap.String("uuid", m.UUID), zap.String("mount point", m.MountPoint))
		return result.Error
	}

	logger.Info(strconv.Itoa(int(result.RowsAffected))+" volume(s) with mount point updated in db by UUID", zap.String("uuid", m.UUID), zap.String("mount point", m.MountPoint))

	return nil
}

func (d *diskService) DeleteMountPointFromDB(path, mountPoint string) error {
	// asked of the device itself: partx, which reads partitions, refuses a disk that holds its filesystem without any, and the storage came back at the next boot
	info := d.GetDiskInfo(path)
	if info.Path == "" { // not read: the mount point alone could be the one of another storage
		return fmt.Errorf("%s could not be read, its storage is still known", path)
	}
	f := model2.Volume{MountPoint: mountPoint, UUID: info.UUID}
	if f.UUID == "" { // every storage is recorded with its UUID: the mount point alone would match another storage's
		return nil
	}
	if info.MountPoint == "" {
		list := d.LSBLK(false)
		if len(list) == 0 { // unknown is not unmounted
			return fmt.Errorf("the disks could not be read, the storage of %s is still known", path)
		}
		if FilesystemMountPoint(f.UUID, list) != "" { // a disk of a Btrfs filesystem still mounted through another one, whatever folder was named
			return nil
		}
	}

	var existingVolumes []model2.Volume
	logger.Info("trying to delete volume by path and mount point", zap.String("path", path), zap.Any("volume", f))

	result := d.db.Where(&f).Limit(1).Find(&existingVolumes)
	logger.Info("result", zap.Any("result", result))
	if result.Error != nil {
		logger.Error("error when finding the volume by path and mount point", zap.Error(result.Error), zap.String("path", path), zap.String("mount point", mountPoint))
	}

	if result.RowsAffected == 0 {
		logger.Info("no volume found by path and mount point", zap.String("path", path), zap.String("mount point", mountPoint))
		return nil
	}

	if result := d.db.Delete(&existingVolumes); result.Error != nil {
		logger.Error("error when deleting volume", zap.Error(result.Error), zap.Any("volume", existingVolumes))
		return result.Error
	}

	return nil
}

func (d *diskService) GetSerialAllFromDB() ([]model2.Volume, error) {
	var volumes []model2.Volume

	result := d.db.Find(&volumes)
	if result.Error != nil {
		logger.Error("error when querying all volumes from db", zap.Error(result.Error))
		return nil, result.Error
	}

	return volumes, nil
}

func (d *diskService) GetPersistentTypeByUUID(uuid string) string {
	// check if path is in database
	var m model2.Volume

	if result := d.db.Where(&model2.Volume{UUID: uuid}).Limit(1).Find(&m); result.Error != nil {
		logger.Error("error when finding the volume by uuid in database", zap.Error(result.Error), zap.String("uuid", uuid))
	} else if result.RowsAffected > 0 {
		return PersistentTypeCasaOS
	}

	// check if it is in fstab
	if entry, err := fstab.Get().GetEntryBySource(uuid); err != nil {
		logger.Error("error when finding the volume by uuid in fstab", zap.Error(err), zap.String("uuid", uuid))
	} else if entry != nil {
		return PersistentTypeFStab
	}

	// return none if not found
	return PersistentTypeNone
}

// CheckSerialDiskMount mounts the storages of the box again and returns the
// ones that are there and could not be mounted. A storage whose disk is not
// in the box is not one of them: it may have been taken out for good.
func (d *diskService) CheckSerialDiskMount() []string {
	logger.Info("Checking serial disk mount...")
	var failed []string

	// check mount point
	dbList, err := d.GetSerialAllFromDB()
	if err != nil {
		logger.Error("error when getting all volumes from db", zap.Error(err))
		return []string{"the list of storages could not be read: " + err.Error()}
	}

	list := d.LSBLK(true)
	if raidMemberWithoutArray(list) {
		list = d.awaitRAIDArrays(list)
	}
	list = d.awaitBtrfsMirrors(list)
	mountPointMap := make(map[string]string, len(dbList))

	defer d.RemoveLSBLKCache()

	// remount
	for _, v := range dbList {
		logger.Info("previously persisted mount point", zap.Any("volume", v))
		mountPointMap[v.UUID] = v.MountPoint
	}

	// the members of a Btrfs mirror all carry its UUID: the mirror is mounted once
	btrfsDone := btrfsMountedUUIDs(list, mountPointMap)

	for _, currentDisk := range list {
		output, err := command.ExecEnabledSMART(currentDisk.Path)
		if err != nil {
			if output != nil {
				logger.Error("failed to enable S.M.A.R.T: "+string(output), zap.Error(err), zap.String("path", currentDisk.Path))
			} else {
				logger.Error("failed to enable S.M.A.R.T", zap.Error(err), zap.String("path", currentDisk.Path))
			}
		}

		for _, blkChild := range filesystemsOf(currentDisk) {
			m, ok := mountPointMap[blkChild.UUID]
			if !ok {
				continue
			}
			if blkChild.MountPoint == m {
				continue
			}
			if blkChild.FsType == "btrfs" && btrfsDone[blkChild.UUID] {
				continue
			}
			logger.Info("trying to re-mount...", zap.String("path", blkChild.Path), zap.String("mount point", m))
			// mount point check
			mountPoint := m
			mount.UmountByMountPoint(m)
			dir, _ := ioutil.ReadDir(m)
			if len(dir) > 0 {
				i := 1
				for {
					mountPoint = m + "-" + strconv.Itoa(i)
					if file.CheckNotExist(mountPoint) {
						break
					}
					i++
				}
				logger.Info("mount point already exists, using new mount point", zap.String("path", blkChild.Path), zap.String("mount point", mountPoint))
			}

			var output string
			var mountErr error
			if blkChild.FsType == "btrfs" {
				_, mountErr = mountBtrfs(blkChild.Path, mountPoint, func(path, mountPoint string) error {
					if out, err := d.MountDisk(path, mountPoint); err != nil {
						return fmt.Errorf("%w: %s", err, out)
					}
					return nil
				})
				btrfsDone[blkChild.UUID] = mountErr == nil
			} else {
				output, mountErr = d.MountDisk(blkChild.Path, mountPoint)
			}
			if mountErr != nil {
				logger.Error(output, zap.Error(mountErr), zap.String("path", blkChild.Path), zap.String("volume", mountPoint))
			}

			// obtain the actual mount path (just in case)
			actual := d.GetDiskInfo(blkChild.Path).MountPoint
			if actual == "" {
				// a storage that something else mounted first (fstab, the USB automount)
				// is refused here and is there all the same: only one mounted nowhere counts
				if mountErr != nil {
					failed = append(failed, blkChild.Path+" on "+mountPoint+": "+mountErr.Error())
					continue // its mount point stays known, for the next boot
				}
				// lsblk shows a Btrfs filesystem of several disks on one of them only
				if actual = FilesystemMountPoint(blkChild.UUID, d.LSBLK(false)); actual == "" {
					actual = mountPoint
				}
			}
			mountPoint = actual

			if mountPoint != m {
				v := model2.Volume{
					UUID:       blkChild.UUID,
					MountPoint: mountPoint,
				}
				if err := d.UpdateMountPointInDB(v); err != nil {
					logger.Error("error when updating mount point in db", zap.Error(err), zap.Any("volume", v))
				}
			}
		}
	}
	return failed
}

// filesystemsOf is what a disk may hold storages on: its partitions, or the disk itself when it has none.
func filesystemsOf(disk model.LSBLKModel) []model.LSBLKModel {
	if len(disk.Children) == 0 {
		return []model.LSBLKModel{disk}
	}
	return disk.Children
}

func (d *diskService) GetUSBDriveStatusList() []model.USBDriveStatus {
	blockList := d.LSBLK(false)
	statusList := []model.USBDriveStatus{}
	for _, v := range blockList {
		if v.Tran != "usb" {
			continue
		}

		stats := MountedFilesystemStats(v)
		if stats.MountCount == 0 {
			continue
		}

		statusList = append(statusList, model.USBDriveStatus{
			Model:  v.Model,
			Serial: v.Serial,
			Label:  v.UniqueLabel(),
			Name:   v.Name,
			Size:   v.Size,
			Avail:  stats.Avail,
			Used:   stats.Used,
		})
	}
	return statusList
}

func (d *diskService) InitCheck() {
	time.Sleep(time.Second * 5)
	var fileName string = "local-storage.json"
	diskMap := make(map[string]model.LSBLKModel)
	diskMapNew := make(map[string]model.LSBLKModel)
	diskTempFilePath := filepath.Join(config.AppInfo.DBPath, fileName)
	if file.Exists(diskTempFilePath) {
		tempData := file.ReadFullFile(diskTempFilePath)
		err := json.Unmarshal(tempData, &diskMap)
		if err != nil {
			os.Remove(diskTempFilePath)
		}
	}

	diskList := MyService.Disk().LSBLK(false)
	for _, v := range diskList {
		if IsDiskSupported(v) {
			if _, ok := diskMap[v.Serial]; !ok {
				properties := common.AdditionalProperties(v)
				eventModel := message_bus.Event{
					SourceID:   "local-storage",
					Name:       "local-storage:disk:added",
					Properties: properties,
				}
				// add UI properties to applicable events so that CasaOS UI can render it
				event := common.EventAdapterWithUIProperties(&eventModel)

				bk := false
				for _, k := range v.Children {
					if k.MountPoint == "/" {
						bk = true
						break
					}
					for _, s := range k.Children {
						if s.MountPoint == "/" {
							bk = true
							break
						}
					}
					if bk {
						break
					}
				}
				if bk {
					continue
				}

				logger.Info("disk added", zap.Any("eventModel", eventModel))

				response, err := MyService.MessageBus().PublishEventWithResponse(context.Background(), event.SourceID, event.Name, event.Properties)
				if err != nil {
					logger.Error("failed to publish event to message bus", zap.Error(err), zap.Any("event", event))
					continue
				}

				if response.StatusCode() != http.StatusOK {
					logger.Error("failed to publish event to message bus", zap.String("status", response.Status()), zap.Any("response", response))
				}

			}
			diskMapNew[v.Serial] = v
		}
	}
	for k, v := range diskMap {
		if _, ok := diskMapNew[k]; !ok {
			logger.Info("disk removed", zap.Any("disk", v))
			properties := common.AdditionalProperties(v)
			eventModel := message_bus.Event{
				SourceID:   "local-storage",
				Name:       "local-storage:disk:removed",
				Properties: properties,
			}
			event := common.EventAdapterWithUIProperties(&eventModel)
			logger.Info("InitCheck disk removed", zap.Any("eventModel", eventModel))
			PublishEvent(context.Background(), event) // at start the bus often does not answer yet: no response to read then
		}
	}
	data, err := json.Marshal(diskMapNew)
	if err != nil {
		return
	}
	file.WriteToPath(data, config.AppInfo.DBPath, fileName)
}

func (d *diskService) GetSystemDf() (model.DFDiskSpace, error) {
	// a hard NFS or CIFS mount whose server is gone hangs df for good: GET /v1/storage then never
	// answered, and each call left one more df behind; the caller goes on with lsblk alone
	ctx, cancel := context.WithTimeout(context.Background(), dfTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "df", "-kPT")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = 2 * time.Second // Output reads through pipes: do not wait on whatever still holds them
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return model.DFDiskSpace{}, ctx.Err()
	}
	// df exits 1 when one mount cannot be read (a dead network or FUSE mount) and still lists the others;
	// this was log.Fatal, which took the whole service down on every GET /v1/storage
	if err != nil && len(out) == 0 {
		return model.DFDiskSpace{}, err
	}

	outputStr := string(out)
	// 按行分割字符串
	lines := strings.Split(outputStr, "\n")
	// 忽略第一行（标题行）
	lines = lines[1:]
	// 遍历每一行，解析文件信息
	for _, line := range lines {
		// 分割行，获取各个字段
		fields := strings.Fields(line)
		// 如果行为空，则跳过
		if len(fields) == 0 {
			continue
		}
		if len(fields) == 7 && fields[6] == "/" {
			m := model.DFDiskSpace{
				FileSystem: fields[0],
				Type:       fields[1],

				UsePercent: fields[5],
				MountedOn:  fields[6],
			}
			b, _ := strconv.ParseInt(fields[2], 10, 64)
			u, _ := strconv.ParseInt(fields[3], 10, 64)
			a, _ := strconv.ParseInt(fields[4], 10, 64)
			m.Blocks = strconv.FormatInt(b*1024, 10)
			m.Used = strconv.FormatInt(u*1024, 10)
			m.Available = strconv.FormatInt(a*1024, 10)
			return m, nil
		} else {
			continue
		}
	}
	return model.DFDiskSpace{}, errors.New("not found")
}

func NewDiskService(db *gorm.DB) DiskService {
	return &diskService{db: db}
}

func IsDiskSupported(d model.LSBLKModel) bool {
	return d.Tran == "sata" ||
		d.Tran == "nvme" ||
		d.Tran == "spi" ||
		d.Tran == "sas" ||
		strings.Contains(d.SubSystems, "virtio") ||
		strings.Contains(d.SubSystems, "block:scsi:vmbus:acpi") || // Microsoft Hyper-V
		strings.Contains(d.SubSystems, "block:mmc:mmc_host:pci") ||
		strings.Contains(d.SubSystems, "block:mmc:mmc_host:platform") ||
		strings.Contains(d.SubSystems, "block:scsi:pci") || d.Tran == "usb"
}

// IsFormatSupported says whether do_mount (local-storage-helper.sh) mounts the filesystem a device holds.
func IsFormatSupported(d model.LSBLKModel) bool {
	switch d.FsType {
	case "vfat", "ext4", "ext3", "ext2", "exfat", "ntfs", "ntfs-3g", "iso9660", "xfs", "btrfs":
		return true
	}
	return false
}

// HoldsMountableFilesystem says whether a disk can become a storage with the files it has: it holds, on a partition or itself when it has none, a filesystem the box
// mounts. The signature of an older filesystem may outlive it on a disk that was given partitions since.
func HoldsMountableFilesystem(d model.LSBLKModel) bool {
	return slices.ContainsFunc(filesystemsOf(d), IsFormatSupported)
}

// FilesystemStats contains the space reported by mounted filesystems below a
// block-device node. A filesystem may be nested several levels down (for
// example: disk -> partition -> LVM -> logical volume), so callers must not
// only inspect the node's immediate children.
type FilesystemStats struct {
	Size       uint64
	Avail      uint64
	Used       uint64
	MountCount int
}

// DfStats reads the space of a df line, in bytes as GetSystemDf gives it.
func DfStats(df model.DFDiskSpace) (FilesystemStats, bool) {
	size, err1 := strconv.ParseUint(df.Blocks, 10, 64)
	used, err2 := strconv.ParseUint(df.Used, 10, 64)
	avail, err3 := strconv.ParseUint(df.Available, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || size == 0 {
		return FilesystemStats{}, false
	}
	return FilesystemStats{Size: size, Avail: avail, Used: used, MountCount: 1}, true
}

// MountedFilesystemStats recursively aggregates mounted filesystem values
// from an lsblk tree. FSUsed is used for Used instead of Size-Avail because
// the latter includes filesystem-reserved space and unallocated partitions.
func MountedFilesystemStats(rootBlk model.LSBLKModel) FilesystemStats {
	stats := FilesystemStats{}

	for _, blk := range MountedFilesystems(rootBlk) {
		mounted, ok := parseFilesystemStats(blk)
		if !ok {
			continue
		}
		stats.Size += mounted.Size
		stats.Avail += mounted.Avail
		stats.Used += mounted.Used
		stats.MountCount++
	}
	return stats
}

// MountedFilesystems returns every mounted filesystem below a block-device
// node, including filesystems nested under partitions, LVM, and other device
// mapper nodes. The returned values retain their mount paths and metadata for
// storage-manager API responses.
func MountedFilesystems(rootBlk model.LSBLKModel) []model.LSBLKModel {
	filesystems := make([]model.LSBLKModel, 0)

	var walk func(model.LSBLKModel)
	walk = func(blk model.LSBLKModel) {
		if blk.MountPoint != "" {
			filesystems = append(filesystems, blk)
		}

		for _, child := range blk.Children {
			walk(child)
		}
	}

	walk(rootBlk)
	return filesystems
}

// MountedFilesystemStatsAt returns the space for a specific mount point in
// an lsblk tree. This is used for the dashboard's system-storage card, which
// should represent / rather than /boot or a partition allocated to LVM.
func MountedFilesystemStatsAt(rootBlk model.LSBLKModel, mountPoint string) (FilesystemStats, bool) {
	blk := WalkDisk(rootBlk, 5, func(blk model.LSBLKModel) bool {
		return blk.MountPoint == mountPoint
	})
	if blk == nil {
		return FilesystemStats{}, false
	}

	stats, ok := parseFilesystemStats(*blk)
	if !ok {
		return FilesystemStats{}, false
	}
	stats.MountCount = 1
	return stats, true
}

func parseFilesystemStats(blk model.LSBLKModel) (FilesystemStats, bool) {
	size, sizeOK := parseLSBLKUint(blk.FSSize)
	avail, availOK := parseLSBLKUint(blk.FSAvail)
	if !sizeOK || !availOK || avail > size {
		return FilesystemStats{}, false
	}

	used, usedOK := parseLSBLKUint(blk.FSUsed)
	if !usedOK {
		used = size - avail
	}

	return FilesystemStats{Size: size, Avail: avail, Used: used}, true
}

func parseLSBLKUint(value json.Number) (uint64, bool) {
	if value == "" || value == "null" {
		return 0, false
	}

	parsed, err := strconv.ParseUint(value.String(), 10, 64)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

func WalkDisk(rootBlk model.LSBLKModel, depth uint, shouldStopAt func(blk model.LSBLKModel) bool) *model.LSBLKModel {
	if shouldStopAt(rootBlk) {
		return &rootBlk
	}

	if depth == 0 {
		return nil
	}

	for _, blkChild := range rootBlk.Children {
		if blk := WalkDisk(blkChild, depth-1, shouldStopAt); blk != nil {
			return blk
		}
	}

	return nil
}

func ParseBlockDevices(str []byte) ([]model.LSBLKModel, error) {
	var blkList []model.LSBLKModel
	if err := json2.Unmarshal([]byte(jsoniter.Get(str, "blockdevices").ToString()), &blkList); err != nil {
		return nil, err
	}

	return blkList, nil
}
