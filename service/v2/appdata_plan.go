package v2

import (
	"strings"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
)

// AppDataProposal is an owner request. The mount point, filesystem type and
// identity are derived from registered and observed storage.
type AppDataProposal struct {
	VolumeUUID         string `json:"volume_uuid"`
	Root               string `json:"root"`
	ExpectedGeneration uint64 `json:"expected_generation"`
}

type AppDataPlan struct {
	Mode              string             `json:"mode"`
	LogicalPath       string             `json:"logical_path"`
	Root              string             `json:"configured_root,omitempty"`
	MountPoint        string             `json:"mount_point,omitempty"`
	FilesystemUUID    string             `json:"filesystem_uuid,omitempty"`
	FilesystemType    string             `json:"filesystem_type,omitempty"`
	Generation        uint64             `json:"generation"`
	State             appdata.State      `json:"state"`
	Reason            appdata.Reason     `json:"reason,omitempty"`
	CanActivate       bool               `json:"can_activate"`
	MigrationRequired bool               `json:"migration_required"`
	RequiredActions   []string           `json:"required_actions"`
	References        []AppDataReference `json:"references,omitempty"`
}

// AppDataObservation is collected without making directories or mounting
// anything. Unavailable observations never count as empty or unused.
type AppDataObservation struct {
	Snapshot        appdata.Snapshot
	Volumes         []model.Volume
	Merges          []model.Merge
	Mounts          []appdata.Mount
	Devices         []appdata.DeviceIdentity
	Source          appdata.Object
	SourceEmpty     bool
	TargetEmpty     bool
	StorageComplete bool
	StorageReason   appdata.Reason
	// CompleteConsumerInventory is true only after all consumer authorities
	// have been inspected. This stage has no deployment capability assertion.
	CompleteConsumerInventory bool
	ConsumerPaths             []string
	References                []AppDataReference
}

func PlanAppData(proposal AppDataProposal, observed AppDataObservation) AppDataPlan {
	logical, _ := appdata.AppData.LogicalPath()
	plan := AppDataPlan{LogicalPath: logical, State: observed.Snapshot.State, Generation: observed.Snapshot.Policy.Generation, RequiredActions: []string{}}
	plan.Mode = "legacy"
	if observed.Snapshot.State == appdata.Blocked {
		plan.Mode = "managed"
		return AppDataPlan{Mode: "managed", LogicalPath: logical, State: appdata.Blocked, Reason: appdata.PolicyMismatch, RequiredActions: []string{"Resolve the policy and activation fence mismatch."}}
	}
	if observed.Snapshot.State != appdata.Legacy {
		plan.Mode = "managed"
	}
	refuse := func(reason appdata.Reason) AppDataPlan {
		plan.Reason = reason
		plan.MigrationRequired = reason == appdata.MigrationRequired
		return plan
	}
	if observed.Snapshot.State != appdata.Legacy {
		return refuse(appdata.MigrationRequired)
	}
	if proposal.ExpectedGeneration != plan.Generation {
		return refuse(appdata.PolicyMismatch)
	}
	if !observed.StorageComplete {
		if observed.StorageReason != "" {
			return refuse(observed.StorageReason)
		}
		return refuse(appdata.DeviceMissing)
	}
	var selected model.Volume
	matches := 0
	for _, v := range observed.Volumes {
		if strings.EqualFold(v.UUID, proposal.VolumeUUID) {
			selected = v
			matches++
		}
	}
	if matches != 1 {
		return refuse(appdata.WrongDevice)
	}
	for _, merge := range observed.Merges {
		for _, branch := range merge.SourceVolumes {
			if branch != nil && strings.EqualFold(branch.UUID, selected.UUID) {
				return refuse(appdata.UnsupportedStack)
			}
		}
	}
	var fsType string
	for _, mount := range observed.Mounts {
		if mount.Point == selected.MountPoint {
			fsType = mount.Filesystem
		}
		if mount.Point == logical || strings.HasPrefix(mount.Point, logical+"/") {
			return refuse(appdata.UnsupportedStack)
		}
	}
	if fsType == "" {
		return refuse(appdata.DeviceMissing)
	}
	mapping := appdata.Mapping{Root: proposal.Root, MountPoint: selected.MountPoint, FilesystemUUID: selected.UUID, FilesystemType: fsType}
	if err := appdata.ValidateMapping(mapping); err != nil {
		return refuse(appdata.PolicyMismatch)
	}
	if _, reason := appdata.VerifySource(mapping, observed.Mounts, observed.Devices, observed.Source, 0); reason != "" {
		return refuse(reason)
	}
	plan.Root, plan.MountPoint, plan.FilesystemUUID, plan.FilesystemType = mapping.Root, mapping.MountPoint, mapping.FilesystemUUID, mapping.FilesystemType
	plan.References = observed.References
	if !observed.SourceEmpty || !observed.TargetEmpty {
		return refuse(appdata.MigrationRequired)
	}
	if len(observed.References) != 0 {
		return refuse(appdata.MigrationRequired)
	}
	for _, candidate := range observed.ConsumerPaths {
		relation, err := appdata.ClassifyResolved(mapping, observed.Mounts, candidate)
		if err != nil {
			return refuse(appdata.PolicyMismatch)
		}
		if relation != appdata.Unrelated {
			return refuse(appdata.MigrationRequired)
		}
	}
	if !observed.CompleteConsumerInventory {
		return refuse(appdata.UnsupportedStack)
	}
	// This is a read-only plan. The activation capability and exclusive offline
	// revalidation belong to the subsequent implementation packages.
	return plan
}
