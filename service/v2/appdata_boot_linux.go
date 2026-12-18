package v2

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	mountpkg "github.com/ReCasaOS/CasaOS-LocalStorage/pkg/mount"
)

// Mount preparation is an offline operation. In particular a 0777 directory
// may still be writable through a descriptor retained before it was mounted.
// Storage-first is ordered ahead of login sessions and known writers. An
// administrator retry after user sessions were enabled needs a reboot.
func requireAppDataBootQuiescence(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "show", "systemd-user-sessions.service", "--property=ActiveState", "--value").Output()
	if err != nil || strings.TrimSpace(string(out)) != "inactive" {
		return errors.New("managed AppData mounting requires storage-first before user sessions are enabled")
	}
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, p := range processes {
		if !p.IsDir() || p.Name() == fmt.Sprint(os.Getpid()) || strings.Trim(p.Name(), "0123456789") != "" {
			continue
		}
		exe, err := os.Readlink(filepath.Join("/proc", p.Name(), "exe"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		name := filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
		if name == "dockerd" || strings.HasPrefix(name, "containerd-shim") || name == "casaos-app-management" ||
			name == "smbd" || name == "restic" || name == "rclone" || name == "virtiofsd" {
			return fmt.Errorf("managed AppData mounting refused while %s is running", name)
		}
		root := filepath.Join("/proc", p.Name())
		fds, err := os.ReadDir(filepath.Join(root, "fd"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		links := []string{filepath.Join(root, "cwd"), filepath.Join(root, "root")}
		for _, fd := range fds {
			links = append(links, filepath.Join(root, "fd", fd.Name()))
		}
		for _, link := range links {
			referenced, err := os.Readlink(link)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			referenced = strings.TrimSuffix(referenced, " (deleted)")
			for _, target := range []string{"/DATA/AppData", "/var/lib/casaos/files/AppData"} {
				if referenced == target || strings.HasPrefix(referenced, target+"/") {
					return fmt.Errorf("process %s retains an AppData reference; reboot with writers stopped", p.Name())
				}
			}
		}
	}
	return nil
}

// recordBootGuard stores mount-namespace-specific evidence on volatile,
// root-only storage. Only the storage-first path may create this record.
func recordBootGuard(generation, guardID uint64) error {
	dir := filepath.Dir(appdata.BootGuardPath)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	// A missing marker is acceptable only if all of its existing ancestors
	// are trusted. A pre-existing marker must never be silently replaced.
	if _, err := appdata.ReadProtectedRecord(appdata.BootGuardPath); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("guard evidence already exists or its directory is untrusted")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	ns, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".guard-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := fmt.Fprintf(f, "[boot]\nGeneration = %d\nGuardMountID = %d\nBootID = %s\nMountNamespace = %s\n", generation, guardID, strings.TrimSpace(string(boot)), ns)
	if writeErr != nil {
		f.Close()
		return writeErr
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Link(f.Name(), appdata.BootGuardPath); err != nil {
		return err
	}
	if err := os.Remove(f.Name()); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

// RestoreManagedAppData is for the storage-first service, before any app
// writers are permitted to start. It never relocates folders or repairs a
// foreign mount stack. Activation and explicit recovery are separate callers.
func (s *LocalStorageService) RestoreManagedAppData(ctx context.Context) error {
	snapshot := appdata.ReadSystemPolicy()
	if snapshot.State == appdata.Legacy {
		return nil
	}
	if snapshot.State != appdata.Committed {
		return appdata.ReadinessError{Reason: appdata.PolicyMismatch}
	}
	if ready, err := appdata.CheckReady(ctx); err == nil {
		ready.Close()
		return nil
	}
	if err := requireAppDataBootQuiescence(ctx); err != nil {
		return err
	}
	lock, err := appdata.TryLayoutLease(appdata.LayoutLockPath, true)
	if err != nil {
		return err
	}
	defer lock.Close()
	snapshot = appdata.ReadSystemPolicy()
	if snapshot.State != appdata.Committed {
		return appdata.ReadinessError{Reason: appdata.PolicyMismatch}
	}
	m := snapshot.Policy.Mappings[appdata.AppData]
	s._mergeMu.Lock()
	defer s._mergeMu.Unlock()
	// Reconcile the registered UUID and mount point before reading the source.
	var registered int64
	if err := s._db.Table("o_disk").Where("uuid = ? AND mount_point = ?", m.FilesystemUUID, m.MountPoint).Count(&registered).Error; err != nil {
		return err
	}
	if registered != 1 {
		return appdata.ReadinessError{Reason: appdata.WrongDevice}
	}
	merges, err := s.GetMergeAllFromDB(nil)
	if err != nil {
		return err
	}
	for _, merge := range merges {
		for _, branch := range merge.SourceVolumes {
			if branch != nil && strings.EqualFold(branch.UUID, m.FilesystemUUID) {
				return appdata.ReadinessError{Reason: appdata.UnsupportedStack}
			}
		}
	}
	mounts, err := appdata.ReadMounts()
	if err != nil {
		return err
	}
	// At boot an existing stack with no matching runtime evidence is ambiguous.
	logicalPath, _ := appdata.AppData.LogicalPath()
	for _, mount := range mounts {
		if mount.Point == logicalPath || strings.HasPrefix(mount.Point, logicalPath+"/") {
			return appdata.ReadinessError{Reason: appdata.UnsupportedStack}
		}
	}
	blocks, err := appdata.ReadBlockDevices(ctx)
	if err != nil {
		return err
	}
	disks, reason := appdata.VerifyBlockInventory(m, blocks)
	if reason != "" {
		return appdata.ReadinessError{Reason: reason}
	}
	source, sourceObj, err := appdata.OpenLayoutDirectory(m.Root)
	if err != nil {
		return err
	}
	defer source.Close()
	if _, reason := appdata.VerifySource(m, mounts, disks, sourceObj, 0); reason != "" {
		return appdata.ReadinessError{Reason: reason}
	}
	target, targetObj, err := appdata.OpenLayoutDirectory(logicalPath)
	if err != nil {
		return err
	}
	defer target.Close()
	guardObj, err := mountpkg.PlaceAppDataGuard(logicalPath, target, targetObj)
	if err != nil {
		return err
	}
	if err := recordBootGuard(snapshot.Policy.Generation, guardObj.MountID); err != nil {
		return err
	}
	guard, visible, err := appdata.OpenLayoutDirectory(logicalPath)
	if err != nil {
		return err
	}
	defer guard.Close()
	if visible != guardObj {
		return errors.New("AppData guard changed before bind")
	}
	if err := mountpkg.AttachAppDataBind(m.Root, logicalPath, source, guard, sourceObj, guardObj); err != nil {
		return err
	}
	finalMounts, err := appdata.ReadMounts()
	if err != nil {
		return err
	}
	finalSource, sourceIdentity, err := appdata.OpenLayoutDirectory(m.Root)
	if err != nil {
		return err
	}
	defer finalSource.Close()
	finalLogical, logicalIdentity, err := appdata.OpenLayoutDirectory(logicalPath)
	if err != nil {
		return err
	}
	defer finalLogical.Close()
	if reason := appdata.VerifyMounts(m, finalMounts, disks, sourceIdentity, logicalIdentity, guardObj.MountID); reason != "" {
		return appdata.ReadinessError{Reason: reason}
	}
	return nil
}
