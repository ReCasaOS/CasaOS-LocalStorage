package v1

import (
	"regexp"
	"sync"
)

// diskMap is the disks a request works on. Only holdDisks reads and writes it: a map takes no concurrent access.
var diskMap = make(map[string]string)

var holdDisksLock sync.Mutex

// partitionPath is how the kernel names a partition: the disk and a number, with a p between them when the disk's own name ends in a digit.
// /dev/mapper is left out: data1 there is no part of data.
var partitionPath = regexp.MustCompile(`^(?:(/dev/[a-z]+)|(/dev/\w*\d)p)\d+$`)

// sameDisk says whether a and b are one device, or a disk and one of its partitions. Two partitions of one disk are not.
func sameDisk(a, b string) bool {
	return a == b || partitionPath.ReplaceAllString(a, "$1$2") == b || partitionPath.ReplaceAllString(b, "$1$2") == a
}

// holdDisks puts the mark of formatting, removing and the RAID changes on every path, or on none when one is taken, its disk or a partition of it included.
// release may be called twice: the second call does nothing, the mark may be another request's by then.
func holdDisks(paths ...string) (release func(), ok bool) {
	holdDisksLock.Lock()
	defer holdDisksLock.Unlock()
	for _, path := range paths {
		for taken := range diskMap {
			if sameDisk(path, taken) {
				return nil, false
			}
		}
	}
	for _, path := range paths {
		diskMap[path] = "busying"
	}
	return sync.OnceFunc(func() {
		holdDisksLock.Lock()
		defer holdDisksLock.Unlock()
		for _, path := range paths {
			delete(diskMap, path)
		}
	}), true
}
