package cmd

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/abhigyan-chatterjee/aurora/internal/ui"
)

func setupDoctorMocks(t *testing.T) {
	t.Helper()
	origFind, origChecks := doctorFindPacnew, doctorChecksFunc
	origJSON, origConcise, origQuiet := jsonFlag, conciseFlag, quietFlag
	origUIQuiet, origUIJSON := ui.Quiet, ui.JSONMode
	t.Cleanup(func() {
		doctorFindPacnew = origFind
		doctorChecksFunc = origChecks
		jsonFlag, conciseFlag, quietFlag = origJSON, origConcise, origQuiet
		ui.Quiet, ui.JSONMode = origUIQuiet, origUIJSON
	})
	jsonFlag, conciseFlag, quietFlag = false, false, false
	ui.Quiet, ui.JSONMode = false, false
}

func TestCheckPacnew_NoneFound(t *testing.T) {
	setupDoctorMocks(t)
	doctorFindPacnew = func() ([]string, error) { return nil, nil }

	got := checkPacnew()
	if got.Name != "pacnew" {
		t.Errorf("Name = %q, want %q", got.Name, "pacnew")
	}
	if got.Status != statusOK {
		t.Errorf("Status = %q, want %q", got.Status, statusOK)
	}
	if got.Detail != "no .pacnew or .pacsave files found" {
		t.Errorf("Detail = %q, want %q", got.Detail, "no .pacnew or .pacsave files found")
	}
}

func TestCheckPacnew_FilesFound(t *testing.T) {
	setupDoctorMocks(t)
	doctorFindPacnew = func() ([]string, error) {
		return []string{"/etc/pacman.conf.pacnew", "/etc/ssh/sshd_config.pacsave"}, nil
	}

	got := checkPacnew()
	if got.Name != "pacnew" {
		t.Errorf("Name = %q, want %q", got.Name, "pacnew")
	}
	if got.Status != statusWarn {
		t.Errorf("Status = %q, want %q", got.Status, statusWarn)
	}
	for _, want := range []string{
		"2 file(s) found",
		"/etc/pacman.conf.pacnew",
		"/etc/ssh/sshd_config.pacsave",
		"pacdiff",
	} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("Detail %q missing %q", got.Detail, want)
		}
	}
}

func TestCheckPacnew_ScanError(t *testing.T) {
	setupDoctorMocks(t)
	doctorFindPacnew = func() ([]string, error) {
		return nil, errors.New("pacdiff failed")
	}

	got := checkPacnew()
	if got.Name != "pacnew" {
		t.Errorf("Name = %q, want %q", got.Name, "pacnew")
	}
	if got.Status != statusWarn {
		t.Errorf("Status = %q, want %q", got.Status, statusWarn)
	}
	if !strings.Contains(got.Detail, "could not scan for .pacnew/.pacsave files:") || !strings.Contains(got.Detail, "pacdiff failed") {
		t.Errorf("unexpected Detail: %q", got.Detail)
	}
}

func TestDoctorJSON_IncludesPacnewCheck(t *testing.T) {
	tests := []struct {
		name         string
		files        []string
		wantStatus   doctorStatus
		wantWarnings int
	}{
		{
			name:         "ok when empty",
			files:        nil,
			wantStatus:   statusOK,
			wantWarnings: 0,
		},
		{
			name:         "warn when files exist",
			files:        []string{"/etc/mkinitcpio.conf.pacnew"},
			wantStatus:   statusWarn,
			wantWarnings: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupDoctorMocks(t)
			jsonFlag = true
			ui.JSONMode = true
			doctorFindPacnew = func() ([]string, error) { return tc.files, nil }
			doctorChecksFunc = func() []doctorCheck {
				return []doctorCheck{checkPacnew()}
			}

			var err error
			out := captureStdout(func() { err = doctor(doctorCmd, nil) })
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var payload struct {
				Checks   []doctorCheck `json:"checks"`
				Failures int           `json:"failures"`
				Warnings int           `json:"warnings"`
			}
			if err := json.Unmarshal([]byte(out), &payload); err != nil {
				t.Fatalf("invalid JSON %q: %v", out, err)
			}
			if payload.Failures != 0 || payload.Warnings != tc.wantWarnings {
				t.Errorf("failures=%d warnings=%d, want 0/%d", payload.Failures, payload.Warnings, tc.wantWarnings)
			}
			var found *doctorCheck
			for i := range payload.Checks {
				if payload.Checks[i].Name == "pacnew" {
					found = &payload.Checks[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("expected pacnew check in JSON output: %s", out)
			}
			if found.Status != tc.wantStatus {
				t.Errorf("pacnew status = %q, want %q", found.Status, tc.wantStatus)
			}
		})
	}
}

func TestDoctor_QuietSurfacesPacnewWarning(t *testing.T) {
	setupDoctorMocks(t)
	quietFlag = true
	ui.Quiet = true
	doctorFindPacnew = func() ([]string, error) {
		return []string{"/etc/pacman.conf.pacnew"}, nil
	}
	doctorChecksFunc = func() []doctorCheck {
		return []doctorCheck{checkPacnew()}
	}

	var err error
	out, errOut := captureBoth(func() { err = doctor(doctorCmd, nil) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "" {
		t.Errorf("expected stdout suppressed under --quiet, got %q", out)
	}
	if !strings.Contains(errOut, "pacnew") || !strings.Contains(errOut, "/etc/pacman.conf.pacnew") {
		t.Errorf("expected pacnew warning on stderr under --quiet, got %q", errOut)
	}
}
