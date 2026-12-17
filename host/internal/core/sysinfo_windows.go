package core

import (
	"syscall"
	"unsafe"
)

var (
	globalMemoryStatusEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
	userNotificationSt   = syscall.NewLazyDLL("shell32.dll").NewProc("SHQueryUserNotificationState")
)

// Memory: free and total RAM in MiB (free = what programs can still get), 0 = unknown.
func Memory() (free, total int) {
	var m struct {
		length, load                                     uint32
		total, avail, pageT, pageA, virtT, virtA, extend uint64
	}
	m.length = uint32(unsafe.Sizeof(m))
	if r, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r == 0 {
		return 0, 0
	}
	return int(m.avail >> 20), int(m.total >> 20)
}

// FullScreen: does a program fill the screen (a game, a film, a presentation)? Windows keeps this for its own
// notifications: 2 = a full-screen program, 3 = a full-screen Direct3D game, 4 = presentation. nil = cannot tell.
func FullScreen() *bool {
	var st uint32
	if r, _, _ := userNotificationSt.Call(uintptr(unsafe.Pointer(&st))); r != 0 {
		return nil
	}
	on := st >= 2 && st <= 4
	return &on
}
