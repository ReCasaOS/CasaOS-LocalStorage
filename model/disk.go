/*@Author: LinkLeong link@icewhale.com
 *@Date: 2022-07-13 10:43:45
 *@LastEditors: LinkLeong
 *@LastEditTime: 2022-08-03 14:45:35
 *@FilePath: /CasaOS/model/disk.go
 *@Description:
 *@Website: https://www.casaos.io
 *Copyright (c) 2022 by icewhale, All Rights Reserved.
 */
package model

import "encoding/json"

type LSBLKModel struct {
	Name        string       `json:"name"`
	FsType      string       `json:"fstype"`
	Size        uint64       `json:"size"`
	FSSize      json.Number  `json:"fssize"`
	Path        string       `json:"path"`
	Model       string       `json:"model"` // 设备标识符
	RM          bool         `json:"rm"`    // 是否为可移动设备
	RO          bool         `json:"ro"`    // 是否为只读设备
	State       string       `json:"state"`
	PhySec      int          `json:"phy-sec"` // 物理扇区大小
	Type        string       `json:"type"`
	Vendor      string       `json:"vendor"`  // 供应商
	Rev         string       `json:"rev"`     // 修订版本
	FSAvail     json.Number  `json:"fsavail"` // 可用空间
	FSUse       string       `json:"fsuse%"`  // 已用百分比
	MountPoint  string       `json:"mountpoint"`
	Format      string       `json:"format"`
	Health      string       `json:"health"`
	HotPlug     bool         `json:"hotplug"`
	UUID        string       `json:"uuid"`
	PTUUID      string       `json:"ptuuid"`
	PartUUID    string       `json:"partuuid"`
	FSUsed      json.Number  `json:"fsused"`
	Temperature int          `json:"temperature"`
	Tran        string       `json:"tran"`
	MinIO       uint64       `json:"min-io"`
	UsedPercent float64      `json:"used_percent"`
	Serial      string       `json:"serial"`
	Children    []LSBLKModel `json:"children"`
	SubSystems  string       `json:"subsystems"`
	Label       string       `json:"label"`
	PartLabel   string       `json:"partlabel"`
	// 详情特有
	StartSector uint64 `json:"start_sector,omitempty"`
	Rota        bool   `json:"rota"` // true(hhd) false(ssd)
	DiskType    string `json:"disk_type"`
	EndSector   uint64 `json:"end_sector,omitempty"`
}

// DiskHealth is a disk of GET /v1/disks/health: SMART read afresh, for the core's alerts. A
// counter the disk does not report is null; a temperature of 0 is no reading.
type DiskHealth struct {
	Name          string `json:"name"`
	Serial        string `json:"serial"`
	Model         string `json:"model"`
	Rotational    bool   `json:"rotational"`
	Temperature   int    `json:"temperature"`
	State         string `json:"state"` // ok, failed, asleep, no_smart or unreadable
	Reallocated   *int64 `json:"reallocated"`
	Pending       *int64 `json:"pending"`
	Uncorrectable *int64 `json:"uncorrectable"`
	MediaErrors   *int64 `json:"media_errors"`
	// the rest of an NVMe disk's health log, null for another disk: critical_warning is a bit
	// field, the others are percentages
	CriticalWarning         *int64 `json:"critical_warning"`
	AvailableSpare          *int64 `json:"available_spare"`
	AvailableSpareThreshold *int64 `json:"available_spare_threshold"`
	PercentageUsed          *int64 `json:"percentage_used"`
	// an eMMC's own steps (see EMMCHealth), null for another disk or one that does not tell
	EMMCPreEOL   *int64 `json:"emmc_pre_eol"`
	EMMCLifeTime *int64 `json:"emmc_life_time"`
}

type Drive struct {
	Name           string         `json:"name"`
	Size           uint64         `json:"size"`
	Model          string         `json:"model"`
	Health         string         `json:"health"`       // "true" unless SMART reports a failure
	SmartStatus    string         `json:"smart_status"` // passed, failed or unavailable
	Temperature    int            `json:"temperature"`
	DiskType       string         `json:"disk_type"`
	NeedFormat     bool           `json:"need_format"`
	Serial         string         `json:"serial"`
	Label          string         `json:"label"` // the drive's one unambiguous volume label (UniqueLabel), else empty
	Path           string         `json:"path"`
	ChildrenNumber int            `json:"children_number"`
	Children       []DiskChildren `json:"children"`
	Supported      bool           `json:"supported"`
}
type DiskChildren struct {
	Name      string `json:"name"`
	Size      uint64 `json:"size"`
	Format    string `json:"format"`
	Label     string `json:"label"` // lsblk LABEL, empty when the filesystem has none
	Supported bool   `json:"supported"`
}

type USBDriveStatus struct {
	Name     string        `json:"name"`
	Size     uint64        `json:"size"`
	Model    string        `json:"model"`
	Serial   string        `json:"serial"`
	Label    string        `json:"label"` // the drive's one unambiguous volume label, else empty
	Avail    uint64        `json:"avail"`
	Used     uint64        `json:"used"`
	Children []USBChildren `json:"children"`
}
type USBChildren struct {
	Name       string `json:"name"`
	Size       uint64 `json:"size"`
	Avail      uint64 `json:"avail"`
	Used       uint64 `json:"used"`
	MountPoint string `json:"mount_point"`
}

type Storage struct {
	UUID        string `json:"uuid"`
	MountPoint  string `json:"mount_point"`
	Size        string `json:"size"`
	Avail       string `json:"avail"`
	Used        string `json:"used"`
	Type        string `json:"type"`
	Path        string `json:"path"`
	DriveName   string `json:"drive_name"`
	Label       string `json:"label"`
	PersistedIn string `json:"persisted_in"` // none, fstab, casaos
	// ReservedSettable says the share kept for root can be changed (PUT /v1/storage/reserved); a dashboard shows no control without it
	ReservedSettable bool `json:"reserved_settable,omitempty"`
}
type Storages struct {
	DiskName  string    `json:"disk_name"`
	DiskModel string    `json:"disk_model"`
	Size      uint64    `json:"size"`
	Path      string    `json:"path"`
	Children  []Storage `json:"children"`
	Type      string    `json:"type"`
}

type DiskStatus struct {
	Size   uint64 `json:"size"`
	Avail  uint64 `json:"avail"` // 可用空间
	Health bool   `json:"health"`
	Used   uint64 `json:"used"`
	// SmartStatus is "failed" if any supported disk failed, "passed" if at
	// least one reported SMART, "unavailable" otherwise (e.g. virtual disks).
	SmartStatus string `json:"smart_status"`
}
