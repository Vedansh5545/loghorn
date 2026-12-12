package query

import (
	"errors"
	"fmt"
	"time"
	_ "time/tzdata" // Windows has no zoneinfo for LoadLocation to read
	"unsafe"

	"golang.org/x/sys/windows"
)

var ucalGetDefaultTimeZone = windows.NewLazySystemDLL("icu.dll").NewProc("ucal_getDefaultTimeZone")

// localZoneName is the IANA name of time.Local. Go on Windows takes the
// system's zone, ignoring TZ, and calls it "Local"; Windows' own ICU
// (Windows 10 1903 and later) names that zone.
func localZoneName() (string, error) {
	if name := time.Local.String(); name != "Local" {
		return name, nil
	}
	const fail = "cannot name the local time zone"
	if err := ucalGetDefaultTimeZone.Find(); err != nil {
		return "", fmt.Errorf("%s: %w", fail, err)
	}
	var buf [128]uint16
	var status int32
	n, _, _ := ucalGetDefaultTimeZone.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&status)))
	name := windows.UTF16ToString(buf[:])
	if status > 0 || int32(n) <= 0 || name == "Etc/Unknown" { // a positive UErrorCode is a failure
		return "", errors.New(fail)
	}
	if _, err := time.LoadLocation(name); err != nil {
		return "", fmt.Errorf("%s: %w", fail, err)
	}
	return name, nil
}
