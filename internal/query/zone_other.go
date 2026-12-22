//go:build !windows

package query

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// localZoneName is the IANA name of time.Local, found the way Go loads it:
// from TZ, else the /etc/localtime link.
func localZoneName() (string, error) {
	if tz, ok := os.LookupEnv("TZ"); ok {
		tz = strings.TrimPrefix(tz, ":")
		switch {
		case tz == "":
			return "UTC", nil
		case strings.HasPrefix(tz, "/"):
			return zoneFromPath(tz)
		}
		if _, err := time.LoadLocation(tz); err == nil {
			return tz, nil
		}
		return "UTC", nil // Go falls back to UTC for an unknown TZ
	}
	p, err := os.Readlink("/etc/localtime")
	if err != nil {
		return "", fmt.Errorf("cannot name the local time zone: %w", err)
	}
	return zoneFromPath(p)
}
