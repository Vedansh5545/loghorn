package store

import "testing"

func peakRSS() int64 { return 0 } // no getrusage on Windows

func logPeakRSS(*testing.T) {}
