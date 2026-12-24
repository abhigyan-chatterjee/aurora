package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/abhigyan-chatterjee/aurora/internal/ui"
)

func exitCodeErr(t *testing.T, code int) error {
	t.Helper()
	return exitCodeErrMsg(t, code, "command failed")
}

// exitCodeErrMsg returns a real typed exit-code error wrapped with msg,
// mimicking run.OutputC embedding pacman's stderr in the error text.
func exitCodeErrMsg(t *testing.T, code int, msg string) error {
	t.Helper()
	err := exec.Command("sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	if err == nil {
		t.Fatalf("expected exit error for code %d", code)
	}
	return fmt.Errorf("%s: %w", msg, err)
}

func setupWhyMocks(t *testing.T) {
	t.Helper()
	origQi, origPactree, origHas := whyRunPacmanQi, whyRunPactree, whyHasPactree
	origJSON, origConcise, origQuiet := jsonFlag, conciseFlag, quietFlag
	origUIQuiet, origUIJSON := ui.Quiet, ui.JSONMode
	t.Cleanup(func() {
		whyRunPacmanQi, whyRunPactree, whyHasPactree = origQi, origPactree, origHas
		jsonFlag, conciseFlag, quietFlag = origJSON, origConcise, origQuiet
		ui.Quiet, ui.JSONMode = origUIQuiet, origUIJSON
	})
	jsonFlag, conciseFlag, quietFlag = false, false, false
	ui.Quiet, ui.JSONMode = false, false
	whyHasPactree = func() bool { return false }
	whyRunPactree = func(string) ([]byte, error) { return []byte("libx11\n  git\n"), nil }
}

const whyExplicitQi = "Name            : git\n" +
	"Version         : 2.52.0-1\n" +
	"Description     : The fast distributed version control system\n" +
	"Required By     : bash  git-gui\n" +
	"Optional For    : None\n" +
	"Install Reason  : Explicitly installed\n"

func TestParsePacmanQiExplicit(t *testing.T) {
	info := parsePacmanQi(whyExplicitQi)
	if info.InstallReason != "Explicitly installed" {
		t.Errorf("InstallReason = %q, want %q", info.InstallReason, "Explicitly installed")
	}
	if !reflect.DeepEqual(info.RequiredBy, []string{"bash", "git-gui"}) {
		t.Errorf("RequiredBy = %v, want [bash git-gui]", info.RequiredBy)
	}
	if info.OptionalFor == nil || len(info.OptionalFor) != 0 {
		t.Errorf("OptionalFor = %v, want non-nil empty slice", info.OptionalFor)
	}
	if !info.explicit() || info.dependency() {
		t.Errorf("explicit()=%v dependency()=%v, want true/false", info.explicit(), info.dependency())
	}
}

func TestParsePacmanQiDependencyOrphan(t *testing.T) {
	out := "Name            : libx11\n" +
		"Required By     : None\n" +
		"Optional For    : emacs  vim\n" +
		"Install Reason  : Installed as a dependency for another package\n"
	info := parsePacmanQi(out)
	if info.RequiredBy == nil || len(info.RequiredBy) != 0 {
		t.Errorf("RequiredBy = %v, want non-nil empty slice for None", info.RequiredBy)
	}
	if !reflect.DeepEqual(info.OptionalFor, []string{"emacs", "vim"}) {
		t.Errorf("OptionalFor = %v, want [emacs vim]", info.OptionalFor)
	}
	if info.explicit() || !info.dependency() {
		t.Errorf("explicit()=%v dependency()=%v, want false/true", info.explicit(), info.dependency())
	}
}

func TestParsePacmanQiWrappedFields(t *testing.T) {
	out := "Name            : libx11\n" +
		"Required By     : alpha  beta  gamma\n" +
		"                  delta  epsilon\n" +
		"Optional For    : one  two\n" +
		"                  three\n" +
		"Install Reason  : Installed as a dependency for another package\n"
	info := parsePacmanQi(out)
	if !reflect.DeepEqual(info.RequiredBy, []string{"alpha", "beta", "gamma", "delta", "epsilon"}) {
		t.Errorf("RequiredBy = %v, want wrapped multi-package list", info.RequiredBy)
	}
	if !reflect.DeepEqual(info.OptionalFor, []string{"one", "two", "three"}) {
		t.Errorf("OptionalFor = %v, want wrapped multi-package list", info.OptionalFor)
	}
}

func TestWhyHelp(t *testing.T) {
	out := captureStdout(func() { _ = whyCmd.Help() })
	for _, want := range []string{"aurora why git", "aurora why libx11", "--json"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in why help, got: %s", want, out)
		}
	}
}

func TestWhyExplicitProse(t *testing.T) {
	setupWhyMocks(t)
	pactreeCalled := false
	whyHasPactree = func() bool { return true }
	whyRunPactree = func(string) ([]byte, error) { pactreeCalled = true; return []byte("unused\n"), nil }
	whyRunPacmanQi = func(pkg string) ([]byte, error) {
		if pkg != "git" {
			t.Errorf("pacman -Qi called with %q, want git", pkg)
		}
		return []byte(whyExplicitQi), nil
	}
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"git"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"git was installed explicitly by you.",
		"Required by: bash, git-gui.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got: %s", want, out)
		}
	}
	if strings.Contains(out, "Optional for:") {
		t.Errorf("did not expect Optional for line (None), got: %s", out)
	}
	if pactreeCalled {
		t.Error("pactree must not run for an explicitly installed package")
	}
}

func TestWhyDependencyWithPactree(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return []byte("Name            : libx11\n" +
			"Required By     : git  neovim\n" +
			"Optional For    : None\n" +
			"Install Reason  : Installed as a dependency for another package\n"), nil
	}
	whyHasPactree = func() bool { return true }
	whyRunPactree = func(pkg string) ([]byte, error) {
		if pkg != "libx11" {
			t.Errorf("pactree called with %q, want libx11", pkg)
		}
		return []byte("libx11\n|-- git\n`-- neovim\n"), nil
	}
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"libx11"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"libx11 was installed as a dependency. Required by: git, neovim.",
		"Reverse dependency chain:",
		"|-- git",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got: %s", want, out)
		}
	}
}

func TestWhyDependencyWithoutPactree(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return []byte("Name            : libx11\n" +
			"Required By     : git\n" +
			"Optional For    : emacs\n" +
			"Install Reason  : Installed as a dependency for another package\n"), nil
	}
	whyHasPactree = func() bool { return false }
	whyRunPactree = func(string) ([]byte, error) { return nil, errors.New("must not be called") }
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"libx11"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "was installed as a dependency. Required by: git.") {
		t.Errorf("expected dependency prose, got: %s", out)
	}
	if !strings.Contains(out, "Optional for: emacs.") {
		t.Errorf("expected Optional for line, got: %s", out)
	}
	if strings.Contains(out, "Reverse dependency chain:") {
		t.Errorf("did not expect pactree section without pactree, got: %s", out)
	}
}

func TestWhyDependencyPactreeFailureIsFailOpen(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return []byte("Required By     : git\nInstall Reason  : Installed as a dependency for another package\n"), nil
	}
	whyHasPactree = func() bool { return true }
	whyRunPactree = func(string) ([]byte, error) { return nil, errors.New("pactree boom") }
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"libx11"}) })
	if err != nil {
		t.Fatalf("pactree failure must not fail why: %v", err)
	}
	if !strings.Contains(out, "Required by: git.") {
		t.Errorf("expected Required By prose despite pactree failure, got: %s", out)
	}
}

func TestWhyOrphanProse(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return []byte("Name            : oldlib\n" +
			"Required By     : None\n" +
			"Optional For    : None\n" +
			"Install Reason  : Installed as a dependency for another package\n"), nil
	}
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"oldlib"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"oldlib was installed as a dependency, and nothing currently requires it (orphan).",
		"Run 'aurora autoremove' to remove unneeded orphan dependencies.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got: %s", want, out)
		}
	}

	conciseFlag = true
	out = captureStdout(func() { err = why(whyCmd, []string{"oldlib"}) })
	if err != nil {
		t.Fatalf("unexpected error in concise mode: %v", err)
	}
	if strings.Contains(out, "aurora autoremove") {
		t.Errorf("concise mode must suppress autoremove hint, got: %s", out)
	}
}

func TestWhyOptionalDependencyNotOrphan(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return []byte("Name            : optlib\n" +
			"Required By     : None\n" +
			"Optional For    : foo\n" +
			"Install Reason  : Installed as a dependency for another package\n"), nil
	}
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"optlib"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(out, "(orphan)") {
		t.Errorf("optional dependency must not be called an orphan, got: %s", out)
	}
	if !strings.Contains(out, "Optional for: foo.") {
		t.Errorf("expected Optional for: foo., got: %s", out)
	}
	if !strings.Contains(out, "not considered an orphan by 'aurora autoremove'") {
		t.Errorf("expected autoremove clarification, got: %s", out)
	}
}

func TestWhyNotInstalledReturnsError(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return nil, exitCodeErrMsg(t, 1, "error: package 'nosuchpkg' was not found")
	}
	var err error
	captureStdout(func() { err = why(whyCmd, []string{"nosuchpkg"}) })
	if err == nil {
		t.Fatal("expected error for not-installed package")
	}
	if !strings.Contains(err.Error(), "not installed") || !strings.Contains(err.Error(), "nosuchpkg") {
		t.Errorf("error should clearly say package is not installed, got: %v", err)
	}

	whyRunPacmanQi = func(string) ([]byte, error) { return nil, errors.New("database locked") }
	captureStdout(func() { err = why(whyCmd, []string{"git"}) })
	if err == nil || !strings.Contains(err.Error(), "database locked") {
		t.Errorf("generic failure should be wrapped, got: %v", err)
	}

	whyRunPacmanQi = func(string) ([]byte, error) { return nil, errors.New("exit status 1") }
	captureStdout(func() { err = why(whyCmd, []string{"git"}) })
	if err == nil || strings.Contains(err.Error(), "not installed") {
		t.Errorf("string-only exit status 1 must not be treated as typed exit code 1, got: %v", err)
	}
}

func TestWhyNotInstalledJSON(t *testing.T) {
	setupWhyMocks(t)
	jsonFlag = true
	ui.JSONMode = true
	whyRunPacmanQi = func(string) ([]byte, error) {
		return nil, exitCodeErrMsg(t, 1, "error: package 'nosuchpkg' was not found")
	}
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"nosuchpkg"}) })
	var silent *silentExitError
	if !errors.As(err, &silent) || silent.ExitCode() != 1 {
		t.Fatalf("expected *silentExitError with code 1, got: %v", err)
	}
	var got whyJSON
	if jerr := json.Unmarshal([]byte(out), &got); jerr != nil {
		t.Fatalf("invalid JSON %q: %v", out, jerr)
	}
	want := whyJSON{
		Package:     "nosuchpkg",
		Installed:   false,
		Reason:      "",
		RequiredBy:  []string{},
		OptionalFor: []string{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JSON = %+v, want %+v", got, want)
	}
}

func TestWhyIncompleteOutputReturnsError(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return []byte("Nom : git\nRequis par : bash\n"), nil
	}
	var err error
	captureStdout(func() { err = why(whyCmd, []string{"git"}) })
	if err == nil || !strings.Contains(err.Error(), "install reason") {
		t.Errorf("expected parse error for missing Install Reason, got: %v", err)
	}
}

func TestWhyJSONShape(t *testing.T) {
	setupWhyMocks(t)
	jsonFlag = true
	ui.JSONMode = true
	whyRunPacmanQi = func(string) ([]byte, error) { return []byte(whyExplicitQi), nil }
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"git"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(out, "null") {
		t.Errorf("JSON must use [] not null for empty lists, got: %s", out)
	}
	if !strings.Contains(out, `"optional_for": []`) {
		t.Errorf("expected optional_for: [] in JSON, got: %s", out)
	}
	var got whyJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("JSON did not decode into whyJSON: %v (%s)", err, out)
	}
	want := whyJSON{
		Package:     "git",
		Installed:   true,
		Reason:      "Explicitly installed",
		RequiredBy:  []string{"bash", "git-gui"},
		OptionalFor: []string{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JSON = %+v, want %+v", got, want)
	}
	// Raw key check: exact field names.
	for _, key := range []string{`"package"`, `"installed"`, `"reason"`, `"required_by"`, `"optional_for"`} {
		if !strings.Contains(out, key) {
			t.Errorf("expected JSON key %s in %s", key, out)
		}
	}
}

func TestWhyArgValidation(t *testing.T) {
	setupWhyMocks(t)
	if err := why(whyCmd, []string{}); err == nil {
		t.Error("expected error with no args")
	}
	if err := why(whyCmd, []string{"git", "bash"}); err == nil {
		t.Error("expected error with two args")
	}
	if err := why(whyCmd, []string{"../evil"}); err == nil || !strings.Contains(err.Error(), "invalid package name") {
		t.Errorf("expected invalid package name error, got: %v", err)
	}
}

func TestWhyUnknownReasonProse(t *testing.T) {
	setupWhyMocks(t)
	whyRunPacmanQi = func(string) ([]byte, error) {
		return []byte("Required By     : git\nInstall Reason  : Installed by the system installer\n"), nil
	}
	var err error
	out := captureStdout(func() { err = why(whyCmd, []string{"base"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "Installed by the system installer") || !strings.Contains(out, "Required by: git.") {
		t.Errorf("expected unknown reason printed in plain English, got: %s", out)
	}
}

func TestIsPacmanNotFound(t *testing.T) {
	notFound := exitCodeErrMsg(t, 1, "error: package 'git' was not found")
	configFail := exitCodeErrMsg(t, 1, "failed to initialize alpm library")
	exit2NotFound := exitCodeErrMsg(t, 2, "error: package 'git' was not found")
	plainNotFound := errors.New("error: package 'git' was not found")

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"exit 1 was not found", notFound, true},
		{"exit 1 config failure", configFail, false},
		{"exit 2 was not found", exit2NotFound, false},
		{"plain string without exit code", plainNotFound, false},
		{"nil error", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPacmanNotFound(tc.err); got != tc.want {
				t.Errorf("isPacmanNotFound(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
	// Case-insensitivity: the check lowercases the error text.
	mixedCase := exitCodeErrMsg(t, 1, "error: package 'git' Was Not Found")
	if !isPacmanNotFound(mixedCase) {
		t.Errorf("isPacmanNotFound must match \"was not found\" case-insensitively")
	}
}

func TestWhyPacmanConfigFailureNotMisreportedAsNotInstalled(t *testing.T) {
	t.Run("json mode returns real error", func(t *testing.T) {
		setupWhyMocks(t)
		jsonFlag = true
		ui.JSONMode = true
		whyRunPacmanQi = func(string) ([]byte, error) {
			return nil, exitCodeErrMsg(t, 1, "failed to initialize alpm library")
		}
		var err error
		out := captureStdout(func() { err = why(whyCmd, []string{"bash"}) })
		if err == nil {
			t.Fatal("expected a real error for a pacman config failure, got nil")
		}
		var silent *silentExitError
		if errors.As(err, &silent) {
			t.Errorf("config failure must not return *silentExitError, got code %d (%v)", silent.ExitCode(), err)
		}
		if strings.Contains(out, `"installed": false`) {
			t.Errorf("config failure must not emit installed:false JSON, got: %s", out)
		}
		if !strings.Contains(err.Error(), "failed to initialize alpm library") {
			t.Errorf("error should preserve the pacman failure, got: %v", err)
		}
	})
	t.Run("config file failure returns real error", func(t *testing.T) {
		setupWhyMocks(t)
		jsonFlag = true
		ui.JSONMode = true
		whyRunPacmanQi = func(string) ([]byte, error) {
			return nil, exitCodeErrMsg(t, 1, "config file /etc/pacman.conf could not be read")
		}
		var err error
		out := captureStdout(func() { err = why(whyCmd, []string{"bash"}) })
		if err == nil {
			t.Fatal("expected a real error for a pacman.conf failure, got nil")
		}
		var silent *silentExitError
		if errors.As(err, &silent) {
			t.Errorf("config failure must not return *silentExitError, got code %d (%v)", silent.ExitCode(), err)
		}
		if strings.Contains(out, `"installed": false`) {
			t.Errorf("config failure must not emit installed:false JSON, got: %s", out)
		}
	})
	t.Run("human mode does not claim not installed", func(t *testing.T) {
		setupWhyMocks(t)
		whyRunPacmanQi = func(string) ([]byte, error) {
			return nil, exitCodeErrMsg(t, 1, "failed to initialize alpm library")
		}
		var err error
		captureStdout(func() { err = why(whyCmd, []string{"bash"}) })
		if err == nil {
			t.Fatal("expected a real error for a pacman config failure, got nil")
		}
		if strings.Contains(err.Error(), "is not installed") {
			t.Errorf("config failure must not be reported as not installed, got: %v", err)
		}
		if !strings.Contains(err.Error(), "failed to initialize alpm library") {
			t.Errorf("error should preserve the pacman failure, got: %v", err)
		}
	})
}
