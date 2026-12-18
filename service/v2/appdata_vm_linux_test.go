package v2

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	"github.com/ReCasaOS/CasaOS-LocalStorage/pkg/sqlite"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/model"
	"github.com/ReCasaOS/CasaOS-LocalStorage/service/v2/wrapper"
	"golang.org/x/sys/unix"
)

// The dedicated VM runner provisions its own disk, policy and gate before
// invoking this opt-in test. It must never be enabled on a production host.
func TestAppDataRestoreOnDisposableVM(t *testing.T) {
	if os.Getenv("RECASAOS_DISPOSABLE_VM") != "1" {
		t.Skip("requires disposable VM fixture")
	}
	if _, err := os.Stat("/run/recasaos-test-vm"); err != nil {
		t.Fatal("missing disposable VM marker")
	}
	snapshot := appdata.ReadSystemPolicy()
	if snapshot.State != appdata.Committed {
		t.Fatalf("fixture policy: %#v", snapshot)
	}
	m := snapshot.Policy.Mappings[appdata.AppData]
	db := sqlite.GetDBByFile(filepath.Join(t.TempDir(), "storage.db"))
	if err := db.Create(&model.Volume{UUID: m.FilesystemUUID, MountPoint: m.MountPoint}).Error; err != nil {
		t.Fatal(err)
	}
	s := NewLocalStorageService(db, wrapper.NewMountInfo())
	// A process holding the old directory across the mount could otherwise
	// bypass the guard by descriptor. Refuse before attaching anything.
	retainer := exec.Command("sh", "-c", "cd /DATA/AppData && exec sleep 30")
	if err := retainer.Start(); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { retainer.Process.Kill(); retainer.Wait() }()
		deadline := time.Now().Add(2 * time.Second)
		for {
			p, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", retainer.Process.Pid))
			if err == nil && p == "/DATA/AppData" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("retained reference fixture not ready")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := s.RestoreManagedAppData(context.Background()); err == nil {
			t.Fatal("boot restore accepted an existing AppData directory reference")
		}
	}()
	// All mount operations are performed by the same production functions.
	if err := s.RestoreManagedAppData(context.Background()); err != nil {
		t.Fatal(err)
	}
	lease, err := appdata.CheckReady(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	lease.Close()
	if err := s.RestoreManagedAppData(context.Background()); err != nil {
		t.Fatalf("idempotent restore: %v", err)
	}
	logical, _ := appdata.AppData.LogicalPath()
	if err := os.WriteFile(filepath.Join(logical, "vm-witness"), []byte("external disk"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(m.Root, "vm-witness")); err != nil || string(got) != "external disk" {
		t.Fatalf("witness: %q %v", got, err)
	}
	if out, err := exec.Command("/usr/bin/casaos-local-storage", "-check-appdata").CombinedOutput(); err != nil {
		t.Fatalf("daemon check: %v %s", err, out)
	}
	if out, err := exec.Command("systemd-run", "--wait", "--collect", "--unit=appdata-ready-proof", "-p", "ExecStartPre=/usr/bin/casaos-local-storage -check-appdata", "/bin/true").CombinedOutput(); err != nil {
		t.Fatalf("systemd pre-start readiness gate: %v %s", err, out)
	}
	if err := unix.Unmount(logical, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logical, "fallback"), []byte("wrong"), 0600); !errors.Is(err, unix.EROFS) {
		t.Fatalf("fallback attempt: %v", err)
	}
	if out, err := exec.Command("/usr/bin/casaos-local-storage", "-check-appdata").CombinedOutput(); err == nil {
		t.Fatalf("daemon gate opened without bind: %s", out)
	}
	if out, err := exec.Command("systemd-run", "--wait", "--collect", "--unit=appdata-blocked-proof", "-p", "ExecStartPre=/usr/bin/casaos-local-storage -check-appdata", "/bin/true").CombinedOutput(); err == nil {
		t.Fatalf("systemd pre-start gate permitted a missing bind: %s", out)
	}
	if err := unix.Unmount(logical, 0); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(logical)
	if err != nil || len(entries) != 0 {
		t.Fatalf("system underlay changed: %v %v", entries, err)
	}
	if info, err := os.Stat(logical); err != nil || info.Mode().Perm() != 0777 {
		t.Fatalf("system underlay mode: %v %v", info, err)
	}
}
