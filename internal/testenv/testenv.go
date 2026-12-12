// Package testenv points a test's home folder somewhere else on every OS.
package testenv

import "testing"

// SetHome makes dir the home folder for the rest of the test. HOME alone
// isn't enough: on Windows os.UserHomeDir reads USERPROFILE, so a test that
// set only HOME would read and write the real ~/.config/loghorn.
func SetHome(t testing.TB, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

// HomeEnv is SetHome for a child process's environment.
func HomeEnv(dir string) []string {
	return []string{"HOME=" + dir, "USERPROFILE=" + dir}
}
