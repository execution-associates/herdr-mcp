// Package testsocket gives tests a folder for Unix sockets.
package testsocket

import (
	"os"
	"testing"
)

// Dir returns a temporary folder that is removed after the test. Its path is
// shorter than t.TempDir's, which holds the test's name: macOS allows a
// socket's path only 104 bytes, and its TMPDIR already takes 49.
func Dir(t testing.TB) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "hm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return directory
}
