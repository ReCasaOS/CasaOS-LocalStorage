package v2

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/ReCasaOS/CasaOS-LocalStorage/codegen"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/mergerfs"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/v2/fs"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const DefaultMinFreeSpace int64 = 1 << 20

// Exact integer representation in JSON clients, up to 8 PiB minus one byte.
const MaxMinFreeSpace int64 = 1<<53 - 1

var ErrInvalidMinFreeSpace = errors.New("minimum free space must be an integer from 0 to 9007199254740991 bytes")
var ErrMergeSettingsUnavailable = errors.New("mergerfs runtime settings are unavailable")
var ErrMergeSettingsNotFound = errors.New("mergerfs pool not found")

type MergeSettings struct {
	PersistedBytes   int64  `json:"persisted_bytes"`
	EffectiveBytes   *int64 `json:"effective_bytes"`
	DefaultBytes     int64  `json:"default_bytes"`
	RuntimeAvailable bool   `json:"runtime_available"`
}

func validMinFreeSpace(value int64) bool {
	return value >= 0 && value <= MaxMinFreeSpace
}

func mergeMountOptions(merge *model.Merge) (*string, error) {
	if merge.MinFreeSpaceBytes == nil {
		return nil, nil
	}
	if !validMinFreeSpace(*merge.MinFreeSpaceBytes) {
		return nil, ErrInvalidMinFreeSpace
	}
	options := strings.Replace(fs.MergerFSDefaultOptions, "minfreespace=1M", "minfreespace="+strconv.FormatInt(*merge.MinFreeSpaceBytes, 10), 1)
	return &options, nil
}

func settingsForMerge(merge *model.Merge) MergeSettings {
	result := MergeSettings{PersistedBytes: DefaultMinFreeSpace, DefaultBytes: DefaultMinFreeSpace}
	if merge.MinFreeSpaceBytes != nil {
		result.PersistedBytes = *merge.MinFreeSpaceBytes
	}
	return result
}

func isSettingsPool(merge *model.Merge) bool {
	return (merge.FSType == fs.MergerFS || merge.FSType == fs.MergerFSFullName) &&
		filepath.IsAbs(merge.MountPoint) && filepath.Clean(merge.MountPoint) == merge.MountPoint && merge.MountPoint != "/"
}

// The request identifies a database row, never a caller-selected filesystem
// path. Check for an unambiguous exact mount before touching the control file.
func (s *LocalStorageService) mergeForSettings(id int) (*model.Merge, error) {
	if id <= 0 {
		return nil, ErrMergeSettingsNotFound
	}
	var merge model.Merge
	err := s._db.First(&merge, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrMergeSettingsNotFound
	}
	if err != nil {
		return nil, err
	}
	if !isSettingsPool(&merge) {
		return nil, ErrMergeSettingsNotFound
	}
	return &merge, nil
}

func (s *LocalStorageService) openMergeSettings(merge *model.Merge) (*mergerfs.MinFreeSpaceControl, error) {
	if !isSettingsPool(merge) {
		return nil, ErrMergeSettingsNotFound
	}
	mountID, err := s.mergeSettingsMountID(merge)
	if err != nil {
		return nil, err
	}
	return mergerfs.OpenMinFreeSpaceControl(merge.MountPoint, mountID)
}

func (s *LocalStorageService) mergeSettingsMountID(merge *model.Merge) (int, error) {
	mounts, err := s.GetMounts(codegen.GetMountsParams{MountPoint: &merge.MountPoint})
	if err != nil {
		return 0, err
	}
	if len(mounts) != 1 || mounts[0].Id == nil || mounts[0].Fstype == nil || *mounts[0].Fstype != fs.MergerFSFullName {
		return 0, ErrMergeSettingsUnavailable
	}
	return *mounts[0].Id, nil
}

func (s *LocalStorageService) GetMergeSettings(id int) (MergeSettings, error) {
	s._mergeMu.Lock()
	defer s._mergeMu.Unlock()
	merge, err := s.mergeForSettings(id)
	if err != nil {
		return MergeSettings{}, err
	}
	result := settingsForMerge(merge)
	control, err := s.openMergeSettings(merge)
	if err != nil {
		return result, nil
	}
	defer control.Close()
	value, err := control.Read()
	if err == nil {
		result.EffectiveBytes = &value
		result.RuntimeAvailable = true
	}
	return result, nil
}

type minFreeSpaceRuntime interface {
	Read() (int64, error)
	Write(int64) error
}

func writeVerified(control minFreeSpaceRuntime, value int64) error {
	if err := control.Write(value); err != nil {
		return err
	}
	actual, err := control.Read()
	if err != nil {
		return err
	}
	if actual != value {
		return fmt.Errorf("mergerfs reported %d bytes after setting %d", actual, value)
	}
	return nil
}

// Runtime and SQLite cannot share an atomic transaction. Keep the old value
// until runtime verification succeeds, and restore it on any write/DB failure.
func applyMinFreeSpace(control minFreeSpaceRuntime, value int64, persist func() error) error {
	previous, err := control.Read()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrMergeSettingsUnavailable, err)
	}
	if previous == value {
		return persist()
	}
	err = writeVerified(control, value)
	if err == nil {
		err = persist()
	}
	if err != nil {
		// If a read-only runtime rejected the write, no rollback is needed.
		if actual, readErr := control.Read(); readErr == nil && actual == previous {
			return err
		}
		if rollbackErr := writeVerified(control, previous); rollbackErr != nil {
			return errors.Join(err, fmt.Errorf("restoring previous runtime value failed: %w", rollbackErr))
		}
	}
	return err
}

func (s *LocalStorageService) SetMergeSettings(id int, bytes int64) (MergeSettings, error) {
	if !validMinFreeSpace(bytes) {
		return MergeSettings{}, ErrInvalidMinFreeSpace
	}
	s._mergeMu.Lock()
	defer s._mergeMu.Unlock()
	merge, err := s.mergeForSettings(id)
	if err != nil {
		return MergeSettings{}, err
	}
	control, err := s.openMergeSettings(merge)
	if err != nil {
		return MergeSettings{}, fmt.Errorf("%w: %v", ErrMergeSettingsUnavailable, err)
	}
	defer control.Close()
	err = applyMinFreeSpace(control, bytes, func() error {
		mountID, err := s.mergeSettingsMountID(merge)
		if err != nil || mountID != control.MountID {
			return fmt.Errorf("%w: pool mount changed", ErrMergeSettingsUnavailable)
		}
		result := s._db.Model(&model.Merge{}).Where("id = ?", merge.ID).Update("min_free_space_bytes", bytes)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrMergeSettingsNotFound
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.ENODATA) {
			return MergeSettings{}, fmt.Errorf("%w: %v", ErrMergeSettingsUnavailable, err)
		}
		return MergeSettings{}, err
	}
	merge.MinFreeSpaceBytes = &bytes
	result := settingsForMerge(merge)
	result.EffectiveBytes = &bytes
	result.RuntimeAvailable = true
	return result, nil
}

// Restore explicit preferences on service startup, even when the pool survived
// the previous process. The periodic branch reconciler does not overwrite
// out-of-band adjustments, so the UI can report drift.
func (s *LocalStorageService) RestoreMergeSettings() {
	s._mergeMu.Lock()
	defer s._mergeMu.Unlock()
	merges, err := s.GetMergeAllFromDB(nil)
	if err != nil {
		logger.Error("failed to read stored mergerfs settings", zap.Error(err))
		return
	}
	for i := range merges {
		s.restoreMergeSettingLocked(&merges[i])
	}
}

func (s *LocalStorageService) restoreMergeSettingLocked(merge *model.Merge) {
	if merge.MinFreeSpaceBytes == nil || !validMinFreeSpace(*merge.MinFreeSpaceBytes) {
		return
	}
	control, err := s.openMergeSettings(merge)
	if err == nil {
		err = applyMinFreeSpace(control, *merge.MinFreeSpaceBytes, func() error { return nil })
		control.Close()
	}
	if err != nil {
		logger.Warn("could not restore mergerfs minimum free space", zap.String("mount point", merge.MountPoint), zap.Error(err))
	}
}
