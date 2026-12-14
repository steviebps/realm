package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain keeps every test from reading the machine's own config: the
// default locations are empty directories, and the realm variables are
// unset. Tests that need a config write one (isolateConfig, writeConfig).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "realm-cmd-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for name, value := range map[string]string{
		"HOME":            dir,
		"XDG_CONFIG_HOME": filepath.Join(dir, ".config"),
		"AppData":         filepath.Join(dir, "AppData"),
	} {
		_ = os.Setenv(name, value)
	}
	for _, name := range []string{ConfigEnv, AddressEnv, TokenEnv} {
		_ = os.Unsetenv(name)
	}
	systemConfigDir = filepath.Join(dir, "etc", "realm")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
