package v1

import "sync"

// diskMap is the disks a request works on. Only holdDisks reads and writes it: a map takes no concurrent access.
var diskMap = make(map[string]string)

var holdDisksLock sync.Mutex

// holdDisks puts the mark of formatting, removing and the RAID changes on every path, or on none when one is taken.
// release may be called twice: the second call does nothing, the mark may be another request's by then.
func holdDisks(paths ...string) (release func(), ok bool) {
	holdDisksLock.Lock()
	defer holdDisksLock.Unlock()
	for _, path := range paths {
		if _, taken := diskMap[path]; taken {
			return nil, false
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
