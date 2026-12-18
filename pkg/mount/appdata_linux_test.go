package mount

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	"golang.org/x/sys/unix"
)

func TestAppDataGuard0777(t *testing.T) {
	if os.Getenv("RECASAOS_ISOLATED_MOUNT_TEST") != "1" {
		t.Skip("requires a disposable isolated Linux mount namespace")
	}
	base, err := os.MkdirTemp("/run", "appdata-mount-")
	if err != nil {
		t.Fatal(err)
	}
	// The integration runner destroys the namespace. No host paths are touched.
	t.Cleanup(func() { os.RemoveAll(base) })
	sourcePath, targetPath := filepath.Join(base, "source"), filepath.Join(base, "target")
	for _, p := range []string{sourcePath, targetPath} {
		if err := os.Mkdir(p, 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0777); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(base, 0777); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", sourcePath, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0777"); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(sourcePath, 0)
	source, sourceObj, err := appdata.OpenLayoutDirectory(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, targetObj, err := appdata.OpenLayoutDirectory(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if err := os.Rename(targetPath, targetPath+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(targetPath, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceAppDataGuard(targetPath, target, targetObj); err == nil {
		t.Fatal("stale descriptor was accepted for a replaced target")
	}
	if err := os.Remove(targetPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(targetPath+"-old", targetPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetPath, "existing"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceAppDataGuard(targetPath, target, targetObj); err == nil {
		t.Fatal("nonempty directory accepted")
	}
	if err := os.Remove(filepath.Join(targetPath, "existing")); err != nil {
		t.Fatal(err)
	}
	guardObj, err := PlaceAppDataGuard(targetPath, target, targetObj)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(targetPath, 0)
	if original, err := appdata.ObserveDirectory(target); err != nil || original != targetObj {
		t.Fatalf("the underlying directory descriptor changed: %#v %v", original, err)
	}
	guard, visible, err := appdata.OpenLayoutDirectory(targetPath)
	if err != nil || visible != guardObj {
		t.Fatalf("guard visibility: %#v %v", visible, err)
	}
	defer guard.Close()
	if err := os.WriteFile(filepath.Join(targetPath, "fallback"), []byte("bad"), 0600); !errors.Is(err, unix.EROFS) {
		t.Fatalf("guard write: %v", err)
	}
	if err := AttachAppDataBind(sourcePath, targetPath, source, guard, sourceObj, guardObj); err != nil {
		t.Fatal(err)
	}
	visibleMounts, err := appdata.ReadMounts()
	if err != nil {
		t.Fatal(err)
	}
	visibleTop, err := visibleObject(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	stackCount := 0
	for _, m := range visibleMounts {
		if m.Point == targetPath {
			stackCount++
			if m.ID == visibleTop.MountID && m.Parent != guardObj.MountID {
				t.Fatalf("top mount parent %d, want guard %d", m.Parent, guardObj.MountID)
			}
		}
	}
	if stackCount != 2 {
		t.Fatalf("unexpected mount stack depth %d", stackCount)
	}
	if err := os.WriteFile(filepath.Join(targetPath, "witness"), []byte("ssd"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(sourcePath, "witness")); err != nil || string(got) != "ssd" {
		t.Fatalf("witness: %q %v", got, err)
	}
	if st, err := os.Stat(targetPath); err != nil || st.Mode().Perm() != 0777 {
		t.Fatalf("visible 0777 mode: %v %v", st, err)
	}
	// Simulate the top mount being lost while the read-only guard remains.
	if err := unix.Unmount(targetPath, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetPath, "fallback"), []byte("bad"), 0600); !errors.Is(err, unix.EROFS) {
		t.Fatalf("post-loss write: %v", err)
	}
	if err := emptyDirectory(target); err != nil {
		t.Fatalf("underlay was modified: %v", err)
	}
	if st, err := target.Stat(); err != nil || st.Mode().Perm() != 0777 {
		t.Fatalf("underlying mode: %v %v", st, err)
	}
}
