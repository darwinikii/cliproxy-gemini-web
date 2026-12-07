package main

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// Set up test environment
	os.Setenv("HOME", "/tmp/test-home")
	os.Setenv("USERPROFILE", "/tmp/test-home")

	code := m.Run()
	os.Exit(code)
}
