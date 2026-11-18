package core

import (
	"syscall"
	"unsafe"
)

// Power: on mains (AC) or battery, and the battery level (-1 = no battery), from GetSystemPowerStatus.
func Power() (ac bool, battery int) {
	var st struct {
		ACLineStatus, BatteryFlag, BatteryLifePercent, SystemStatusFlag byte
		BatteryLifeTime, BatteryFullLifeTime                            uint32
	}
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemPowerStatus").Call(uintptr(unsafe.Pointer(&st)))
	if r == 0 {
		return true, -1
	}
	battery = -1
	if st.BatteryFlag&128 == 0 && st.BatteryLifePercent <= 100 { // 128 = no system battery
		battery = int(st.BatteryLifePercent)
	}
	return st.ACLineStatus != 0, battery
}
