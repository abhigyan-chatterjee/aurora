package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/spf13/cobra"
)

func TestRootCmd_Flags(t *testing.T) {
	if rootCmd.PersistentFlags().Lookup("yes") == nil {
		t.Errorf("expected --yes persistent flag on rootCmd")
	}

	if rootCmd.PersistentFlags().Lookup("concise") == nil {
		t.Errorf("expected --concise persistent flag on rootCmd")
	}

	if !rootCmd.SilenceUsage {
		t.Errorf("expected SilenceUsage to be true on rootCmd")
	}

	if !rootCmd.SilenceErrors {
		t.Errorf("expected SilenceErrors to be true on rootCmd")
	}

	if rootCmd.Version == "" || rootCmd.Version != Version {
		t.Errorf("expected rootCmd.Version to match cmd.Version (%q), got %q", Version, rootCmd.Version)
	}
	if Version != "0.7.0" {
		t.Errorf("expected default Version = %q, got %q", "0.7.0", Version)
	}
}

func TestShouldExitSilently(t *testing.T) {
	execErr := exec.Command("sh", "-c", "exit 7").Run()
	if execErr == nil {
		t.Fatal("expected non-nil *exec.ExitError")
	}

	cases := []struct {
		name     string
		err      error
		wantCode int
		wantOK   bool
	}{
		{"nil", nil, 0, false},
		{"direct silentExitError", &silentExitError{code: 1}, 1, true},
		{"wrapped silentExitError", fmt.Errorf("wrap: %w", &silentExitError{code: 2}), 2, true},
		{"direct exec.ExitError", execErr, 0, false},
		{"wrapped exec.ExitError", fmt.Errorf("subprocess failed: %w", execErr), 0, false},
		{"generic error", errors.New("boom"), 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, ok := shouldExitSilently(tc.err)
			if ok != tc.wantOK || code != tc.wantCode {
				t.Errorf("shouldExitSilently(%v) = (%d, %v), want (%d, %v)", tc.err, code, ok, tc.wantCode, tc.wantOK)
			}
		})
	}
}

func TestRootCmd_PreRunFailsWithoutPacman(t *testing.T) {
	// Keep PreRunE from reading whatever config file the developer happens to
	// have: a malformed one would fail this test for the wrong reason.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	origPath := os.Getenv("PATH")
	t.Cleanup(func() {
		_ = os.Setenv("PATH", origPath)
	})
	_ = os.Setenv("PATH", "")

	err := rootCmd.PersistentPreRunE(rootCmd, nil)
	if err == nil {
		t.Fatalf("expected PersistentPreRunE to fail when pacman is missing from PATH")
	}
	if !strings.Contains(err.Error(), "pacman not found") {
		t.Errorf("expected error to mention pacman not found, got: %v", err)
	}
}

func TestRootCmd_JSONCapableWhyAndOwns(t *testing.T) {
	for _, name := range []string{"why", "owns"} {
		if !jsonCapableCommands[name] {
			t.Errorf("expected %q to be in jsonCapableCommands", name)
		}
	}

	jsonFlagDesc := rootCmd.PersistentFlags().Lookup("json").Usage
	for _, name := range []string{"why", "owns"} {
		if !strings.Contains(jsonFlagDesc, name) {
			t.Errorf("expected --json flag description to mention %q, got: %q", name, jsonFlagDesc)
		}
	}

	// Provide a fake pacman on PATH and an empty config dir so PersistentPreRunE
	// runs offline on any host.
	fakeBin := t.TempDir()
	fakePacman := filepath.Join(fakeBin, "pacman")
	if err := os.WriteFile(fakePacman, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("failed to write fake pacman: %v", err)
	}
	t.Setenv("PATH", fakeBin)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	origJSON, origYes, origConcise, origQuiet := jsonFlag, yesFlag, conciseFlag, quietFlag
	origUIQuiet, origUIJSON := ui.Quiet, ui.JSONMode
	origConfig := appConfig
	t.Cleanup(func() {
		jsonFlag, yesFlag, conciseFlag, quietFlag = origJSON, origYes, origConcise, origQuiet
		ui.Quiet, ui.JSONMode = origUIQuiet, origUIJSON
		appConfig = origConfig
	})

	jsonFlag = true
	for _, c := range []*cobra.Command{whyCmd, ownsCmd} {
		if err := rootCmd.PersistentPreRunE(c, nil); err != nil {
			t.Errorf("expected PersistentPreRunE to accept --json for %q, got: %v", c.Name(), err)
		}
	}

	err := rootCmd.PersistentPreRunE(removeCmd, nil)
	if err == nil {
		t.Fatalf("expected PersistentPreRunE to reject --json for %q", removeCmd.Name())
	}
	for _, want := range []string{"why", "owns"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected unsupported --json error to mention %q, got: %v", want, err)
		}
	}
}
