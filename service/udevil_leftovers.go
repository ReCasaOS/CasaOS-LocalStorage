package service

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ReCasaOS/CasaOS-Common/utils/logger"
	"github.com/moby/sys/mountinfo"
	"go.uber.org/zap"
	"golang.org/x/sys/unix"
)

// The folders udevil makes for the drives devmon mounts by itself (CasaOS#389).
//
// udevil makes the folder and puts its mark (.udevil-mount-point) in it, and takes both away when udevil itself unmounts
// the drive. A drive unmounted by anything else (the shutdown, umount by hand, devmon stopped or restarted in between)
// leaves the folder for good: devmon cleans only on the events of a drive it saw, and `udevil clean` is not safe to run
// for it (it follows a link out of the media folder, deletes the mark inside a mounted drive, and strips the mark of a
// folder it then cannot remove). So this removes, from the folders udevil mounts in, only a folder that is not a link,
// holds the mark and nothing else, has nothing mounted on it, was marked over a minute ago (udevil marks a folder
// just before it mounts on it), and only while no udevil runs (it reuses an old folder as it finds it); the mark is a
// plain file, and the folder goes by rmdir, never anything recursive.

const (
	udevilConfPath = "/etc/udevil/udevil.conf"
	udevilMarker   = ".udevil-mount-point"
)

// CleanUdevilLeftovers removes the folders udevil left of drives that are gone, run every minute.
func CleanUdevilLeftovers() {
	conf, err := os.ReadFile(udevilConfPath)
	if err != nil {
		return // no udevil (the Red Hat family): nothing mounts by itself
	}
	// devmon mounts as its own user, the dashboard unmounts as root: $USER is either
	dirs := udevilMediaDirs(string(conf), "devmon", "root")
	for _, dir := range removeUdevilLeftovers(dirs, time.Now().Add(-time.Minute), isMountPoint) {
		logger.Info("removed the folder of a drive that is no longer there", zap.String("folder", dir))
	}
}

// udevilMediaDirs reads allowed_media_dirs, the folders udevil mounts in, with $USER for each user.
// shortcut: only the plain key, not allowed_media_dirs_FSTYPE (network mounts); read those too if a box mounts a drive type elsewhere
func udevilMediaDirs(conf string, users ...string) []string {
	for _, line := range strings.Split(conf, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(key) != "allowed_media_dirs" {
			continue
		}
		var dirs []string
		for _, dir := range strings.Split(value, ",") {
			dir = strings.TrimSpace(dir)
			if !filepath.IsAbs(dir) {
				continue // udevil skips these too
			}
			if !strings.Contains(dir, "$USER") {
				dirs = append(dirs, dir)
				continue
			}
			for _, user := range users {
				dirs = append(dirs, strings.ReplaceAll(dir, "$USER", user))
			}
		}
		return dirs // udevil reads the first one
	}
	return nil
}

// udevilAtWork says whether a udevil runs: udevil mounts on an old folder as it finds it, without marking it again, so
// an old mark does not tell that no mount is about to use it. Checked just before each removal; a var for the tests.
// shortcut: a udevil that starts between this check and the rmdir can still lose its folder (that one mount fails); lock with devmon if it ever shows
var udevilAtWork = func() bool {
	comms, _ := filepath.Glob("/proc/[0-9]*/comm")
	for _, comm := range comms {
		if name, err := os.ReadFile(comm); err == nil && strings.TrimSpace(string(name)) == "udevil" {
			return true
		}
	}
	return false
}

func isMountPoint(path string) bool {
	mounted, err := mountinfo.Mounted(path)
	return mounted || err != nil // not sure: leave it
}

// removeUdevilLeftovers removes, in each of dirs, the folders udevil left (see the top of this file) and says which.
func removeUdevilLeftovers(dirs []string, markedBefore time.Time, mounted func(string) bool) (removed []string) {
	for _, dir := range dirs {
		// opened without following a link, and worked on through the descriptor: a folder swapped for a link meanwhile is not followed either
		dir = filepath.Clean(dir) // "/DATA/" would follow a link at /DATA: O_NOFOLLOW is about the last name only
		fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			continue // not there, or a link
		}
		parent := os.NewFile(uintptr(fd), dir)
		names, _ := parent.Readdirnames(-1)
		for _, name := range names {
			if removeUdevilLeftover(fd, filepath.Join(dir, name), name, markedBefore, mounted) {
				removed = append(removed, filepath.Join(dir, name))
			}
		}
		parent.Close()
	}
	return removed
}

func removeUdevilLeftover(parent int, path, name string, markedBefore time.Time, mounted func(string) bool) bool {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false // a file, or a link
	}
	folder := os.NewFile(uintptr(fd), path)
	defer folder.Close()
	if names, err := folder.Readdirnames(-1); err != nil || len(names) != 1 || names[0] != udevilMarker {
		return false
	}
	var st unix.Stat_t
	if err := unix.Fstatat(fd, udevilMarker, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return false
	}
	if !time.Unix(st.Mtim.Unix()).Before(markedBefore) || mounted(path) || udevilAtWork() {
		return false
	}
	if err := unix.Unlinkat(fd, udevilMarker, 0); err != nil {
		return false
	}
	if err := unix.Unlinkat(parent, name, unix.AT_REMOVEDIR); err != nil {
		// something came in meanwhile: the mark goes back, so the folder is still known for udevil's
		mark, markErr := unix.Openat(fd, udevilMarker, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
		if markErr == nil {
			unix.Close(mark)
		}
		logger.Info("left the folder of a drive, it is in use", zap.String("folder", path), zap.Error(err), zap.NamedError("mark_put_back", markErr))
		return false
	}
	return true
}
