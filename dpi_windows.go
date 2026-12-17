//go:build windows

package main

import (
	"golang.org/x/sys/windows"
)

// init enables per-monitor DPI awareness before any window is created, so
// Windows does not bitmap-scale the window on 125%/150% displays (which makes
// fonts blurry on 125%/150% displays).
func init() {
	enableDPIAwareness()
}

func enableDPIAwareness() {
	user32 := windows.NewLazySystemDLL("user32.dll")
	if proc := user32.NewProc("SetProcessDpiAwarenessContext"); proc.Find() == nil {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
		if r, _, _ := proc.Call(^uintptr(3)); r != 0 {
			return
		}
	}
	shcore := windows.NewLazySystemDLL("shcore.dll")
	if proc := shcore.NewProc("SetProcessDpiAwareness"); proc.Find() == nil {
		// PROCESS_PER_MONITOR_DPI_AWARE = 2
		if r, _, _ := proc.Call(2); r == 0 {
			return
		}
	}
	if proc := user32.NewProc("SetProcessDPIAware"); proc.Find() == nil {
		_, _, _ = proc.Call()
	}
}

// systemDPIScale returns the primary display scale factor (1.0 at 96 DPI,
// 1.25 at 120 DPI, 1.5 at 144 DPI, ...).
func systemDPIScale() float64 {
	user32 := windows.NewLazySystemDLL("user32.dll")
	if proc := user32.NewProc("GetDpiForSystem"); proc.Find() == nil {
		if r, _, _ := proc.Call(); r >= 48 {
			return float64(r) / 96.0
		}
	}
	// Fallback for old Windows: GetDeviceCaps(GetDC(0), LOGPIXELSX=88)
	gdi32 := windows.NewLazySystemDLL("gdi32.dll")
	getDC := user32.NewProc("GetDC")
	releaseDC := user32.NewProc("ReleaseDC")
	getCaps := gdi32.NewProc("GetDeviceCaps")
	if getDC.Find() == nil && getCaps.Find() == nil {
		hdc, _, _ := getDC.Call(0)
		if hdc != 0 {
			if r, _, _ := getCaps.Call(hdc, 88); r >= 48 {
				if releaseDC.Find() == nil {
					_, _, _ = releaseDC.Call(0, hdc)
				}
				return float64(r) / 96.0
			}
			if releaseDC.Find() == nil {
				_, _, _ = releaseDC.Call(0, hdc)
			}
		}
	}
	return 1.0
}
