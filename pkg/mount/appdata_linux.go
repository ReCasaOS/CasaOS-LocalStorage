package mount

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/ReCasaOS/CasaOS-Common/utils/appdata"
	"golang.org/x/sys/unix"
)

func visibleObject(p string) (appdata.Object, error) {
	f, obj, err := appdata.OpenLayoutDirectory(p)
	if f != nil {
		f.Close()
	}
	return obj, err
}

func requireVisible(p string, expected appdata.Object) error {
	actual, err := visibleObject(p)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("directory changed during mount preparation")
	}
	return nil
}

func emptyDirectory(f *os.File) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	entries, err := f.Readdirnames(1)
	if len(entries) != 0 {
		return errors.New("target directory contains existing data")
	}
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("could not establish empty directory: %v", err)
	}
	return nil
}

// PlaceAppDataGuard attaches an already read-only detached tmpfs to the pinned
// empty target. No permissions on the underlying data directory are changed.
// The caller must exclusively quiesce consumers before calling this function
// and retain the target descriptor to detect hidden data. Any error blocks
// activation. A guard already placed is deliberately left in place for recovery.
func PlaceAppDataGuard(targetPath string, target *os.File, expected appdata.Object) (appdata.Object, error) {
	if err := requireVisible(targetPath, expected); err != nil {
		return appdata.Object{}, err
	}
	if observed, err := appdata.ObserveDirectory(target); err != nil || observed != expected {
		return appdata.Object{}, errors.New("target descriptor does not match the reviewed directory")
	}
	if err := emptyDirectory(target); err != nil {
		return appdata.Object{}, err
	}
	fsfd, err := unix.Fsopen("tmpfs", unix.FSOPEN_CLOEXEC)
	if err != nil {
		return appdata.Object{}, err
	}
	defer unix.Close(fsfd)
	for _, option := range [][2]string{{"mode", "0755"}, {"size", "4096"}} {
		if err := unix.FsconfigSetString(fsfd, option[0], option[1]); err != nil {
			return appdata.Object{}, err
		}
	}
	if err := unix.FsconfigCreate(fsfd); err != nil {
		return appdata.Object{}, err
	}
	guardfd, err := unix.Fsmount(fsfd, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_RDONLY|unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV|unix.MOUNT_ATTR_NOEXEC)
	if err != nil {
		return appdata.Object{}, err
	}
	guard := os.NewFile(uintptr(guardfd), "appdata guard")
	defer guard.Close()
	if err := requireVisible(targetPath, expected); err != nil {
		return appdata.Object{}, err
	}
	if err := unix.MoveMount(guardfd, "", int(target.Fd()), "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return appdata.Object{}, err
	}
	obj, err := appdata.ObserveDirectory(guard)
	if err != nil {
		return appdata.Object{}, err
	}
	if err := requireVisible(targetPath, obj); err != nil {
		return appdata.Object{}, err
	}
	if err := emptyDirectory(target); err != nil {
		return appdata.Object{}, err
	}
	return obj, nil
}

// AttachAppDataBind clones the selected directory by descriptor and attaches it
// above the verified guard. The caller must verify the complete mount table
// afterwards, including guard ownership and the source filesystem UUID.
func AttachAppDataBind(sourcePath, targetPath string, source, guard *os.File, expectedSource, expectedGuard appdata.Object) error {
	if observed, err := appdata.ObserveDirectory(source); err != nil || observed != expectedSource {
		return errors.New("source descriptor changed")
	}
	if observed, err := appdata.ObserveDirectory(guard); err != nil || observed != expectedGuard {
		return errors.New("guard descriptor changed")
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(guard.Fd()), &fs); err != nil || fs.Type != unix.TMPFS_MAGIC || fs.Flags&unix.ST_RDONLY == 0 {
		return errors.New("target guard is not a read-only tmpfs")
	}
	for _, check := range []struct {
		path     string
		expected appdata.Object
	}{{sourcePath, expectedSource}, {targetPath, expectedGuard}} {
		if err := requireVisible(check.path, check.expected); err != nil {
			return err
		}
	}
	cloned, err := unix.OpenTree(int(source.Fd()), "", unix.AT_EMPTY_PATH|unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return err
	}
	bind := os.NewFile(uintptr(cloned), "appdata bind")
	defer bind.Close()
	if err := unix.MoveMount(cloned, "", int(guard.Fd()), "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return err
	}
	obj, err := appdata.ObserveDirectory(bind)
	if err != nil {
		return err
	}
	if obj.Device != expectedSource.Device || obj.Inode != expectedSource.Inode || obj.MountID == expectedSource.MountID {
		return errors.New("compatibility bind does not match the pinned source")
	}
	if err := requireVisible(targetPath, obj); err != nil {
		return err
	}
	return requireVisible(sourcePath, expectedSource)
}
