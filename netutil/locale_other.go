//go:build !windows

package netutil

import (
	"os"
	"strings"
)

// SystemLocale returns the OS locale from LANG/LC_ALL on non-Windows platforms.
func SystemLocale() string {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

// IsChineseLocale reports whether the current OS user locale is Chinese (zh*).
func IsChineseLocale() bool {
	loc := strings.ToLower(SystemLocale())
	return strings.HasPrefix(loc, "zh")
}
