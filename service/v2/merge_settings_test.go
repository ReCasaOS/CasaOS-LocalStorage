package v2

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/mergerfs"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/sqlite"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/v2/wrapper"
)

type fakeMinFreeSpace struct {
	value       int64
	fail        bool
	ignore      bool
	failOnWrite int
	writes      []int64
}

func (f *fakeMinFreeSpace) Read() (int64, error) { return f.value, nil }
func (f *fakeMinFreeSpace) Write(value int64) error {
	f.writes = append(f.writes, value)
	if f.fail || len(f.writes) == f.failOnWrite {
		return errors.New("write rejected")
	}
	if !f.ignore {
		f.value = value
	}
	return nil
}

func TestMinFreeSpaceValidationAndMountOptions(t *testing.T) {
	for _, value := range []int64{-1, MaxMinFreeSpace + 1} {
		if validMinFreeSpace(value) {
			t.Fatalf("accepted %d", value)
		}
	}
	for _, value := range []int64{0, DefaultMinFreeSpace, 50 << 30, MaxMinFreeSpace} {
		if !validMinFreeSpace(value) {
			t.Fatalf("rejected %d", value)
		}
	}
	if opts, err := mergeMountOptions(&model.Merge{}); opts != nil || err != nil {
		t.Fatalf("legacy pool: options %v error %v", opts, err)
	}
	size := int64(50 << 30)
	opts, err := mergeMountOptions(&model.Merge{MinFreeSpaceBytes: &size})
	if err != nil || *opts != "defaults,allow_other,use_ino,category.create=mfs,moveonenospc=true,minfreespace=53687091200" {
		t.Fatalf("unexpected options %v, %v", opts, err)
	}
}

func TestMinFreeSpaceApplyAndRollback(t *testing.T) {
	const before = 1 << 20
	const after = 50 << 30
	for _, test := range []struct {
		name                                string
		failWrite, ignoreWrite, failPersist bool
	}{
		{name: "success"},
		{name: "write error", failWrite: true},
		{name: "readback mismatch", ignoreWrite: true},
		{name: "database error", failPersist: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			runtime := &fakeMinFreeSpace{value: before, fail: test.failWrite, ignore: test.ignoreWrite}
			persisted := int64(before)
			err := applyMinFreeSpace(runtime, after, func() error {
				if test.failPersist {
					return errors.New("database error")
				}
				persisted = after
				return nil
			})
			if test.failWrite || test.ignoreWrite || test.failPersist {
				if err == nil || runtime.value != before || persisted != before {
					t.Fatalf("failed change left value=%d persisted=%d error=%v", runtime.value, persisted, err)
				}
			} else if err != nil || runtime.value != after || persisted != after {
				t.Fatalf("value=%d persisted=%d error=%v", runtime.value, persisted, err)
			}
		})
	}
	t.Run("rollback failure is explicit", func(t *testing.T) {
		runtime := &fakeMinFreeSpace{value: before, failOnWrite: 2}
		err := applyMinFreeSpace(runtime, after, func() error { return errors.New("db write failed") })
		if err == nil || !strings.Contains(err.Error(), "restoring previous runtime value failed") || runtime.value != after {
			t.Fatalf("rollback failure not reported: %d %v", runtime.value, err)
		}
	})
}

func TestMinFreeSpacePersistenceAndSourceUpdate(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "storage.db")
	db := sqlite.GetDBByFile(dbPath)
	svc := NewLocalStorageService(db, nil)
	value := int64(20 << 30)
	a := &model.Merge{FSType: "fuse.mergerfs", MountPoint: "/DATA", MinFreeSpaceBytes: &value}
	b := &model.Merge{FSType: "fuse.mergerfs", MountPoint: "/media/Pool"}
	for _, merge := range []*model.Merge{a, b} {
		if err := svc.CreateMergeInDB(merge); err != nil {
			t.Fatal(err)
		}
	}
	source := "/media/Drive"
	a.SourceBasePath = &source
	if err := svc.UpdateMergeSourcesInDB(a); err != nil {
		t.Fatal(err)
	}
	connection, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := NewLocalStorageService(sqlite.GetDBByFile(dbPath), nil)
	got, err := restarted.mergeForSettings(int(a.ID))
	if err != nil || got.MinFreeSpaceBytes == nil || *got.MinFreeSpaceBytes != value {
		t.Fatalf("persisted value lost: %+v %v", got, err)
	}
	got, err = restarted.mergeForSettings(int(b.ID))
	if err != nil || settingsForMerge(got).PersistedBytes != DefaultMinFreeSpace || got.MinFreeSpaceBytes != nil {
		t.Fatalf("legacy pool changed: %+v %v", got, err)
	}
	if _, err := restarted.mergeForSettings(0); !errors.Is(err, ErrMergeSettingsNotFound) {
		t.Fatalf("invalid ID: %v", err)
	}
}

func TestMinFreeSpaceMigratesLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db := sqlite.GetDBByFile(path)
	merge := model.Merge{FSType: "fuse.mergerfs", MountPoint: "/media/Pool"}
	if err := db.Create(&merge).Error; err != nil {
		t.Fatal(err)
	}
	// Reproduce the legacy schema with an existing row, before AutoMigrate.
	if err := db.Exec("ALTER TABLE o_merge DROP COLUMN min_free_space_bytes").Error; err != nil {
		t.Fatal(err)
	}
	connection, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	svc := NewLocalStorageService(sqlite.GetDBByFile(path), nil)
	got, err := svc.mergeForSettings(int(merge.ID))
	if err != nil || got.MinFreeSpaceBytes != nil || settingsForMerge(got).PersistedBytes != DefaultMinFreeSpace {
		t.Fatalf("legacy migration: %+v %v", got, err)
	}
}

// Run only in a dedicated Linux test container or VM with FUSE and mergerfs.
// All sources and mount points are newly created directories below t.TempDir.
func TestMinFreeSpaceLivePools(t *testing.T) {
	if os.Getenv("RECASAOS_MERGERFS_TEST") != "1" {
		t.Skip("requires isolated mergerfs test environment")
	}
	root := t.TempDir()
	db := sqlite.GetDBByFile(filepath.Join(root, "storage.db"))
	svc := NewLocalStorageService(db, wrapper.NewMountInfo())
	for _, name := range []string{"a", "b"} {
		source := filepath.Join(root, "source-"+name)
		merge := &model.Merge{FSType: "fuse.mergerfs", MountPoint: filepath.Join(root, "pool-"+name), SourceBasePath: &source}
		if err := svc.CreateMerge(merge); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Umount(merge.MountPoint) })
		if err := svc.CreateMergeInDB(merge); err != nil {
			t.Fatal(err)
		}
		actual, err := svc.GetMergeSettings(int(merge.ID))
		if err != nil || !actual.RuntimeAvailable || actual.EffectiveBytes == nil || *actual.EffectiveBytes != DefaultMinFreeSpace {
			t.Fatalf("initial runtime: %+v %v", actual, err)
		}
		value := int64(4 << 30)
		if name == "b" {
			value = 50 << 30
		}
		actual, err = svc.SetMergeSettings(int(merge.ID), value)
		if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != value || actual.PersistedBytes != value {
			t.Fatalf("apply: %+v %v", actual, err)
		}
		extraSource := filepath.Join(root, "extra-"+name)
		if err := os.Mkdir(extraSource, 0755); err != nil {
			t.Fatal(err)
		}
		for _, branches := range [][]string{{source, extraSource}, {source}} {
			if err := mergerfs.SetSource(merge.MountPoint, branches); err != nil {
				t.Fatal(err)
			}
			actual, err = svc.GetMergeSettings(int(merge.ID))
			if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != value {
				t.Fatalf("branch change altered threshold: %+v %v", actual, err)
			}
		}
		merge.SourceBasePath = &extraSource
		if err := svc.SaveMergeSources(merge); err != nil {
			t.Fatal(err)
		}
		// Simulate a manual runtime adjustment and restart of LocalStorage.
		control, err := svc.openMergeSettings(merge)
		if err != nil {
			t.Fatal(err)
		}
		err = control.Write(DefaultMinFreeSpace)
		control.Close()
		if err != nil {
			t.Fatal(err)
		}
		actual, err = svc.GetMergeSettings(int(merge.ID))
		if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != DefaultMinFreeSpace || actual.PersistedBytes != value {
			t.Fatalf("runtime drift not shown: %+v %v", actual, err)
		}
		svc = NewLocalStorageService(db, wrapper.NewMountInfo())
		svc.RestoreMergeSettings()
		actual, err = svc.GetMergeSettings(int(merge.ID))
		if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != value {
			t.Fatalf("restart did not restore setting: %+v %v", actual, err)
		}
		if err := svc.Umount(merge.MountPoint); err != nil {
			t.Fatal(err)
		}
		svc.CheckMergeMount()
		actual, err = svc.GetMergeSettings(int(merge.ID))
		if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != value {
			t.Fatalf("restored: %+v %v", actual, err)
		}
	}
	merges, err := svc.GetMergeAllFromDB(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, merge := range merges {
		actual, err := svc.GetMergeSettings(int(merge.ID))
		if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != actual.PersistedBytes {
			t.Fatalf("independent pools: %+v %v", actual, err)
		}
		if strings.HasSuffix(merge.MountPoint, "pool-a") && actual.PersistedBytes != 4<<30 {
			t.Fatal("pool a overwritten")
		}
	}
}

func TestMinFreeSpaceDataBootstrap(t *testing.T) {
	if os.Getenv("RECASAOS_MERGERFS_TEST") != "1" {
		t.Skip("requires isolated mergerfs test environment")
	}
	if _, err := os.Stat("/.dockerenv"); err != nil {
		t.Skip("requires a disposable Docker container")
	}
	if _, err := os.Stat("/DATA"); !os.IsNotExist(err) {
		t.Skip("requires an unused /DATA in the container")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	value := MaxMinFreeSpace
	merge := &model.Merge{FSType: "fuse.mergerfs", MountPoint: "/DATA", SourceBasePath: &source, MinFreeSpaceBytes: &value}
	svc := NewLocalStorageService(sqlite.GetDBByFile(filepath.Join(root, "storage.db")), wrapper.NewMountInfo())
	if err := svc.SaveMergeSources(merge); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Umount("/DATA") })
	actual, err := svc.GetMergeSettings(int(merge.ID))
	if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != value {
		t.Fatalf("bootstrap did not restore threshold: %+v %v", actual, err)
	}
	if _, err := os.Stat("/DATA/AppData"); err != nil {
		t.Fatal(err)
	}
}

func TestMinFreeSpaceConcurrentTopologyChange(t *testing.T) {
	if os.Getenv("RECASAOS_MERGERFS_TEST") != "1" {
		t.Skip("requires isolated mergerfs test environment")
	}
	root := t.TempDir()
	svc := NewLocalStorageService(sqlite.GetDBByFile(filepath.Join(root, "storage.db")), wrapper.NewMountInfo())
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	merge := &model.Merge{FSType: "fuse.mergerfs", MountPoint: filepath.Join(root, "pool"), SourceBasePath: &first}
	if err := svc.SaveMergeSources(merge); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Umount(merge.MountPoint) })
	for i := 1; i <= 6; i++ {
		current, err := svc.GetFirstMergeFromDB(merge.MountPoint)
		if err != nil {
			t.Fatal(err)
		}
		current.SourceBasePath = &second
		if i%2 == 0 {
			current.SourceBasePath = &first
		}
		value := int64(i) << 30
		start := make(chan struct{})
		results := make(chan error, 2)
		go func() {
			<-start
			_, err := svc.SetMergeSettings(int(merge.ID), value)
			results <- err
		}()
		go func() {
			<-start
			results <- svc.SaveMergeSources(current)
		}()
		close(start)
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		actual, err := svc.GetMergeSettings(int(merge.ID))
		if err != nil || actual.EffectiveBytes == nil || *actual.EffectiveBytes != value || actual.PersistedBytes != value {
			t.Fatalf("concurrent branch update lost settings: %+v %v", actual, err)
		}
		sources, err := mergerfs.GetSource(merge.MountPoint)
		if err != nil || len(sources) != 1 || sources[0] != *current.SourceBasePath {
			t.Fatalf("concurrent settings update lost branch selection: %v %v", sources, err)
		}
	}
}

// Two-stage test for the disposable VM fixture. Its two ext4 test volumes are
// mounted from fstab, and the SQLite file survives an actual system reboot.
func TestMinFreeSpaceVMReboot(t *testing.T) {
	stage := os.Getenv("RECASAOS_MERGERFS_VM_STAGE")
	if stage != "initial" && stage != "reboot" {
		t.Skip("requires disposable VM fixture")
	}
	if _, err := os.Stat("/run/recasaos-mergerfs-test-vm"); err != nil {
		t.Skip("requires disposable VM marker")
	}
	db := sqlite.GetDBByFile("/var/lib/recasaos-mergerfs-test/storage.db")
	svc := NewLocalStorageService(db, wrapper.NewMountInfo())
	const pool = "/media/Pool"
	const expected int64 = 50 << 30
	check := func(merge *model.Merge) {
		t.Helper()
		result, err := svc.GetMergeSettings(int(merge.ID))
		if err != nil || result.EffectiveBytes == nil || *result.EffectiveBytes != expected || result.PersistedBytes != expected {
			t.Fatalf("unexpected pool settings: %+v %v", result, err)
		}
	}
	if stage == "initial" {
		var volumes []*model.Volume
		for _, name := range []string{"A", "B"} {
			uuid := os.Getenv("RECASAOS_MERGERFS_VM_UUID_" + name)
			if uuid == "" {
				t.Fatal("missing fixture volume UUID")
			}
			volume := &model.Volume{UUID: uuid, MountPoint: "/media/TestDisk" + name}
			if err := db.Create(volume).Error; err != nil {
				t.Fatal(err)
			}
			volumes = append(volumes, volume)
		}
		merge := &model.Merge{FSType: "fuse.mergerfs", MountPoint: pool, SourceVolumes: volumes[:1]}
		if err := svc.SaveMergeSources(merge); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SetMergeSettings(int(merge.ID), expected); err != nil {
			t.Fatal(err)
		}
		for _, selection := range [][]*model.Volume{volumes, volumes[1:], volumes} {
			merge.SourceVolumes = selection
			if err := svc.SaveMergeSources(merge); err != nil {
				t.Fatal(err)
			}
			check(merge)
		}
	} else {
		merge, err := svc.GetFirstMergeFromDB(pool)
		if err != nil || merge == nil || len(merge.SourceVolumes) != 2 {
			t.Fatalf("pool record did not survive reboot: %+v %v", merge, err)
		}
		svc.CheckMergeMount()
		check(merge)
	}
	for _, name := range []string{"A", "B"} {
		contents, err := os.ReadFile(filepath.Join(pool, "witness-"+name))
		if err != nil || strings.TrimSpace(string(contents)) != name {
			t.Fatalf("disk witness %s was lost: %q %v", name, contents, err)
		}
	}
}
