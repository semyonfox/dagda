package testhome

import "testing"

// Set points os.UserHomeDir at dir until the test ends. unix reads HOME and
// windows reads USERPROFILE, so setting only one passes locally and reads the
// real home on the other OS
func Set(t testing.TB, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("XDG_STATE_HOME", "")
}
