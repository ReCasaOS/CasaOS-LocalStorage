package v2

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	"golang.org/x/sys/unix"
)

func directoryEmpty(f *os.File) (bool, error) {
	entries, err := f.Readdirnames(1)
	if len(entries) != 0 {
		return false, nil
	}
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

// An ext4 filesystem freshly created by mkfs may have the reserved inode 11
// recovery directory. Only its empty, root-owned original is ignored.
// An arbitrary lost+found name or recovered data still requires migration.
func appDataSourceEmpty(source *os.File, obj appdata.Object, m appdata.Mapping) (bool, error) {
	if m.Root != m.MountPoint || m.FilesystemType != "ext4" {
		return directoryEmpty(source)
	}
	names, err := source.Readdirnames(2)
	if len(names) == 0 && errors.Is(err, io.EOF) {
		return true, nil
	}
	if len(names) != 1 || names[0] != "lost+found" {
		return false, nil
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	fd, err := unix.Openat(int(source.Fd()), "lost+found", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, nil
	}
	f := os.NewFile(uintptr(fd), "lost+found")
	defer f.Close()
	child, err := appdata.ObserveDirectory(f)
	if err != nil {
		return false, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return false, err
	}
	if child.Inode != 11 || child.Device != obj.Device || child.MountID != obj.MountID || st.Uid != 0 || st.Mode&0777 != 0700 {
		return false, nil
	}
	return directoryEmpty(f)
}

// InspectAppData reports the durable policy. Until runtime verification is
// integrated, managed state is reported as unavailable to callers.
func (s *LocalStorageService) InspectAppData(ctx context.Context) AppDataPlan {
	snapshot := appdata.ReadSystemPolicy()
	logical, _ := appdata.AppData.LogicalPath()
	plan := AppDataPlan{Mode: "legacy", LogicalPath: logical, Generation: snapshot.Policy.Generation, State: snapshot.State, Reason: snapshot.Reason,
		RequiredActions: []string{"Activation requires the compatible component bundle and offline verification."}}
	if snapshot.State != appdata.Legacy {
		plan.Mode = "managed"
		if mapping, ok := snapshot.Policy.Mappings[appdata.AppData]; ok {
			plan.Root, plan.MountPoint, plan.FilesystemUUID, plan.FilesystemType = mapping.Root, mapping.MountPoint, mapping.FilesystemUUID, mapping.FilesystemType
		}
		if snapshot.State == appdata.Committed {
			lease, err := appdata.CheckReady(ctx)
			if err == nil {
				lease.Close()
				plan.State = appdata.Ready
				plan.Reason = ""
			} else {
				plan.State = appdata.Blocked
				plan.Reason = appdata.UnsupportedStack
				var refusal appdata.ReadinessError
				if errors.As(err, &refusal) {
					plan.Reason = refusal.Reason
				}
			}
		}
	}
	return plan
}

// PreviewAppData reads registered storage and live mount/device observations.
// Consumer inventory is deliberately incomplete until its authoritative readers
// are integrated, so even a physically viable proposal cannot activate.
func (s *LocalStorageService) PreviewAppData(ctx context.Context, proposal AppDataProposal) AppDataPlan {
	s._mergeMu.Lock()
	defer s._mergeMu.Unlock()
	observed := AppDataObservation{Snapshot: appdata.ReadSystemPolicy()}
	if observed.Snapshot.State != appdata.Legacy {
		return PlanAppData(proposal, observed)
	}
	if err := s._db.Find(&observed.Volumes).Error; err != nil {
		return PlanAppData(proposal, observed)
	}
	var err error
	observed.Merges, err = s.GetMergeAllFromDB(nil)
	if err != nil {
		return PlanAppData(proposal, observed)
	}
	observed.Mounts, err = appdata.ReadMounts()
	if err != nil {
		return PlanAppData(proposal, observed)
	}
	blocks, err := appdata.ReadBlockDevices(ctx)
	if err != nil {
		return PlanAppData(proposal, observed)
	}
	observed.StorageReason = appdata.WrongDevice
	var selected appdata.BlockDevice
	var mountPoint string
	for _, volume := range observed.Volumes {
		if strings.EqualFold(volume.UUID, proposal.VolumeUUID) {
			mountPoint = volume.MountPoint
		}
	}
	for _, block := range blocks {
		observed.Devices = append(observed.Devices, appdata.DeviceIdentity{Device: block.Device, UUID: block.UUID})
		if strings.EqualFold(block.UUID, proposal.VolumeUUID) {
			if selected.Device != "" {
				return PlanAppData(proposal, observed)
			}
			selected = block
		}
	}
	mapping := appdata.Mapping{Root: proposal.Root, MountPoint: mountPoint, FilesystemUUID: selected.UUID, FilesystemType: selected.Filesystem}
	if err := appdata.ValidateMapping(mapping); err != nil {
		observed.StorageReason = appdata.PolicyMismatch
		return PlanAppData(proposal, observed)
	}
	if selected.Removable || (selected.Type != "disk" && selected.Type != "part") {
		observed.StorageReason = appdata.UnsupportedStack
		return PlanAppData(proposal, observed)
	}
	if selected.ReadOnly {
		observed.StorageReason = appdata.ReadOnly
		return PlanAppData(proposal, observed)
	}
	source, obj, err := appdata.OpenLayoutDirectory(mapping.Root)
	if err != nil {
		observed.StorageReason = appdata.DeviceMissing
		return PlanAppData(proposal, observed)
	}
	defer source.Close()
	observed.Source = obj
	observed.SourceEmpty, err = appDataSourceEmpty(source, obj, mapping)
	if err != nil {
		return PlanAppData(proposal, observed)
	}
	logical, _ := appdata.AppData.LogicalPath()
	target, _, err := appdata.OpenLayoutDirectory(logical)
	if err != nil {
		observed.StorageReason = appdata.TargetOccupied
		return PlanAppData(proposal, observed)
	}
	defer target.Close()
	observed.TargetEmpty, err = directoryEmpty(target)
	if err != nil {
		return PlanAppData(proposal, observed)
	}
	observed.StorageComplete = true
	// Report actual persisted container binds without opening the Docker socket.
	// Even a successful read does not authorize activation of a candidate.
	references, _ := InspectStoredContainerBinds("/var/lib/docker", mapping, observed.Mounts)
	observed.References = references
	plan := PlanAppData(proposal, observed)
	plan.RequiredActions = []string{"Consumer inventory and offline activation are required."}
	return plan
}
