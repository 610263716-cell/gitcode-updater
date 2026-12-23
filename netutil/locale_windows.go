//go:build windows

package netutil

import (
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL               = windows.NewLazySystemDLL("kernel32.dll")
	procGetUserDefaultLocale  = kernel32DLL.NewProc("GetUserDefaultLocaleName")
)

// SystemLocale returns the current Windows user locale name (e.g. "zh-CN", "en-US", "fr-FR").
func SystemLocale() string {
	var buf [85]uint16
	r1, _, _ := procGetUserDefaultLocale.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if r1 == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:]))
}

// IsChineseLocale reports whether the current OS user locale is Chinese (zh-*).
func IsChineseLocale() bool {
	loc := strings.ToLower(SystemLocale())
	return strings.HasPrefix(loc, "zh")
}
