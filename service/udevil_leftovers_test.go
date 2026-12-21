package service

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestUdevilMediaDirs(t *testing.T) {
	conf := `# allowed_media_dirs = /nope
allowed_media_dirs_nfs = /media/network
 allowed_media_dirs = /DATA, /DATA/$USER , relative, /run/media/$USER
allowed_media_dirs = /second/line/ignored`
	got := udevilMediaDirs(conf, "devmon", "root")
	want := []string{"/DATA", "/DATA/devmon", "/DATA/root", "/run/media/devmon", "/run/media/root"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := udevilMediaDirs("# nothing here\n"); got != nil {
		t.Fatalf("no key: got %v", got)
	}
}

// what udevil left of a card that is gone goes; anything that may hold something else stays as it was (CasaOS#389)
func TestRemoveUdevilLeftovers(t *testing.T) {
	data := t.TempDir()
	outside := t.TempDir()
	old := time.Now().Add(-time.Hour)
	mark := func(dir string, age time.Time) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, udevilMarker)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, age, age); err != nil {
			t.Fatal(err)
		}
	}
	at := func(p ...string) string { return filepath.Join(append([]string{data}, p...)...) }

	mark(at("MEMTEST"), old)        // the leftover of the issue
	mark(at("devmon", "CARD"), old) // one in /DATA/$USER
	mark(at("EXTRA"), old)          // a file was put in it
	os.WriteFile(at("EXTRA", "photo.jpg"), []byte("x"), 0o644)
	os.Mkdir(at("NOMARK"), 0o755) // a folder of the owner
	mark(at("FRESH"), time.Now()) // udevil is about to mount on it
	mark(outside, old)            // reached only through a link
	os.Symlink(outside, at("LINK"))
	os.Mkdir(at("MARKLINK"), 0o755) // the mark is a link
	os.Symlink("/etc/hostname", at("MARKLINK", udevilMarker))
	os.Mkdir(at("MARKDIR"), 0o755) // the mark is a folder
	os.Mkdir(at("MARKDIR", udevilMarker), 0o755)
	os.WriteFile(at("plain-file"), nil, 0o644)
	linked := t.TempDir() // a media folder that is a link, written with and without its last slash
	mark(filepath.Join(linked, "OLD"), old)
	linkedRoot := filepath.Join(t.TempDir(), "data-link")
	os.Symlink(linked, linkedRoot)

	removed := removeUdevilLeftovers([]string{data, at("devmon"), linkedRoot, linkedRoot + "/", at("missing")}, time.Now().Add(-time.Minute), func(string) bool { return false })
	slices.Sort(removed)
	if want := []string{at("MEMTEST"), at("devmon", "CARD")}; !reflect.DeepEqual(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	for _, gone := range []string{at("MEMTEST"), at("devmon", "CARD")} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("%s still there: %v", gone, err)
		}
	}
	for _, kept := range []string{
		at("EXTRA", udevilMarker), at("EXTRA", "photo.jpg"), at("NOMARK"), at("FRESH", udevilMarker),
		filepath.Join(outside, udevilMarker), at("LINK"), at("MARKLINK", udevilMarker), at("MARKDIR", udevilMarker),
		at("plain-file"), at("devmon"), filepath.Join(linked, "OLD", udevilMarker),
	} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("%s was touched: %v", kept, err)
		}
	}

	// a folder something is mounted on is never touched, mark included
	mark(at("MOUNTED"), old)
	if got := removeUdevilLeftovers([]string{data}, time.Now().Add(-time.Minute), func(p string) bool { return p == at("MOUNTED") }); len(got) != 0 {
		t.Fatalf("removed a mount point: %v", got)
	}
	if _, err := os.Lstat(at("MOUNTED", udevilMarker)); err != nil {
		t.Fatalf("the mark of a mount point was removed: %v", err)
	}

	// while a udevil runs, it may be mounting on an old folder: nothing goes this time
	atWork := udevilAtWork
	t.Cleanup(func() { udevilAtWork = atWork })
	udevilAtWork = func() bool { return true }
	mark(at("REUSED"), old)
	if got := removeUdevilLeftovers([]string{data}, time.Now().Add(-time.Minute), func(string) bool { return false }); len(got) != 0 {
		t.Fatalf("removed while udevil runs: %v", got)
	}
	udevilAtWork = func() bool { return false }
	if got := removeUdevilLeftovers([]string{data}, time.Now().Add(-time.Minute), func(string) bool { return false }); !slices.Contains(got, at("REUSED")) {
		t.Fatalf("not removed once udevil is done: %v", got)
	}
}

// a real mount, for root in a throwaway container: the kernel's answer, not the stub's
func TestRemoveUdevilLeftoversKeepsARealMount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to mount a tmpfs")
	}
	data := t.TempDir()
	point := filepath.Join(data, "CARD")
	os.Mkdir(point, 0o755)
	if err := unix.Mount("tmpfs", point, "tmpfs", 0, ""); err != nil {
		t.Skipf("cannot mount here: %v", err)
	}
	defer unix.Unmount(point, unix.MNT_DETACH)
	old := time.Now().Add(-time.Hour)
	p := filepath.Join(point, udevilMarker) // a mark inside the mounted card, as udevil clean would delete
	os.WriteFile(p, nil, 0o644)
	os.Chtimes(p, old, old)

	if got := removeUdevilLeftovers([]string{data}, time.Now().Add(-time.Minute), isMountPoint); len(got) != 0 {
		t.Fatalf("removed a mount point: %v", got)
	}
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("the mark inside the mounted card was removed: %v", err)
	}

	// once unmounted, the folder udevil left goes
	if err := unix.Unmount(point, 0); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, nil, 0o644)
	os.Chtimes(p, old, old)
	if got := removeUdevilLeftovers([]string{data}, time.Now().Add(-time.Minute), isMountPoint); !reflect.DeepEqual(got, []string{point}) {
		t.Fatalf("got %v, want %v", got, []string{point})
	}
}
