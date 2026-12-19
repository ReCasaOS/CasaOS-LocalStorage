package mergerfs

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const minFreeSpaceKey = "user.mergerfs.minfreespace"

// MinFreeSpaceControl pins the pseudo-file to the observed mount ID. This
// prevents a concurrent unmount from redirecting writes into the underlying
// directory, including when a file named .mergerfs exists there.
type MinFreeSpaceControl struct {
	fd      int
	path    string
	MountID int
}

func OpenMinFreeSpaceControl(mountPoint string, mountID int) (*MinFreeSpaceControl, error) {
	fd, err := unix.Open(ControlFile(mountPoint), unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	control := &MinFreeSpaceControl{fd: fd, path: fmt.Sprintf("/proc/self/fd/%d", fd), MountID: mountID}
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err == nil {
		for _, line := range strings.Split(string(info), "\n") {
			if strings.HasPrefix(line, "mnt_id:") && strings.TrimSpace(strings.TrimPrefix(line, "mnt_id:")) == strconv.Itoa(mountID) {
				// Reject an O_PATH descriptor referring to a symlink.
				var stat unix.Stat_t
				if err = unix.Fstat(fd, &stat); err == nil && stat.Mode&unix.S_IFMT == unix.S_IFREG {
					return control, nil
				}
				break
			}
		}
	}
	control.Close()
	return nil, fmt.Errorf("mergerfs control file does not belong to the expected mount")
}

func (c *MinFreeSpaceControl) Close() { _ = unix.Close(c.fd) }

func (c *MinFreeSpaceControl) Read() (int64, error) {
	buf := make([]byte, 32)
	n, err := unix.Getxattr(c.path, minFreeSpaceKey, buf)
	if err != nil {
		return 0, err
	}
	value, err := strconv.ParseInt(string(buf[:n]), 10, 64)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("invalid mergerfs minimum free space response")
	}
	return value, nil
}

func (c *MinFreeSpaceControl) Write(value int64) error {
	return unix.Setxattr(c.path, minFreeSpaceKey, []byte(strconv.FormatInt(value, 10)), 0)
}
