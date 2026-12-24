package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/abhigyan-chatterjee/aurora/internal/ui"
)

func setupOwnsMocks(t *testing.T) {
	t.Helper()
	origRun := ownsRunPacmanQo
	origJSON, origConcise, origQuiet := jsonFlag, conciseFlag, quietFlag
	origUIQuiet, origUIJSON := ui.Quiet, ui.JSONMode
	t.Cleanup(func() {
		ownsRunPacmanQo = origRun
		jsonFlag, conciseFlag, quietFlag = origJSON, origConcise, origQuiet
		ui.Quiet, ui.JSONMode = origUIQuiet, origUIJSON
	})
	jsonFlag, conciseFlag, quietFlag = false, false, false
	ui.Quiet, ui.JSONMode = false, false
}

func TestParsePacmanQoSingle(t *testing.T) {
	got := parsePacmanQo("/usr/bin/git is owned by git 2.52.0-1\n")
	want := []ownedEntry{{Path: "/usr/bin/git", Package: "git", Version: "2.52.0-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parsePacmanQo = %+v, want %+v", got, want)
	}
}

func TestParsePacmanQoPathWithSpaces(t *testing.T) {
	got := parsePacmanQo("/home/user/My Documents/report.txt is owned by mypkg 1.0-1\n")
	want := []ownedEntry{{Path: "/home/user/My Documents/report.txt", Package: "mypkg", Version: "1.0-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parsePacmanQo = %+v, want %+v", got, want)
	}
}

func TestParsePacmanQoMultipleAndBlankLines(t *testing.T) {
	out := "\n/usr/bin/git is owned by git 2.52.0-1\n\n/etc/pacman.conf is owned by pacman 7.0.0-1\n\n"
	got := parsePacmanQo(out)
	want := []ownedEntry{
		{Path: "/usr/bin/git", Package: "git", Version: "2.52.0-1"},
		{Path: "/etc/pacman.conf", Package: "pacman", Version: "7.0.0-1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parsePacmanQo = %+v, want %+v", got, want)
	}
	if got := parsePacmanQo("\n\n"); got == nil || len(got) != 0 {
		t.Errorf("parsePacmanQo(blank) = %v, want non-nil empty slice", got)
	}
}

func TestOwnsHelp(t *testing.T) {
	out := captureStdout(func() { _ = ownsCmd.Help() })
	for _, want := range []string{"aurora owns /usr/bin/git", "aurora owns git pacman", "--json"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in owns help, got: %s", want, out)
		}
	}
}

func TestOwnsSinglePath(t *testing.T) {
	setupOwnsMocks(t)
	var gotArgs []string
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		gotArgs = append([]string{}, args...)
		return []byte("/usr/bin/git is owned by git 2.52.0-1\n"), nil
	}
	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"/usr/bin/git"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(gotArgs, []string{"/usr/bin/git"}) {
		t.Errorf("pacman -Qo args = %v, want [/usr/bin/git]", gotArgs)
	}
	if !strings.Contains(out, "/usr/bin/git is owned by git (2.52.0-1)") {
		t.Errorf("expected owned line, got: %s", out)
	}
}

func TestOwnsMultiplePaths(t *testing.T) {
	setupOwnsMocks(t)
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		return []byte("/usr/bin/git is owned by git 2.52.0-1\n/usr/bin/pacman is owned by pacman 7.0.0-1\n"), nil
	}
	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"/usr/bin/git", "/usr/bin/pacman"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"/usr/bin/git is owned by git (2.52.0-1)",
		"/usr/bin/pacman is owned by pacman (7.0.0-1)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got: %s", want, out)
		}
	}
}

func TestOwnsBareCommandNamePassedThrough(t *testing.T) {
	setupOwnsMocks(t)
	var gotArgs []string
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		gotArgs = append([]string{}, args...)
		return []byte("/usr/bin/git is owned by git 2.52.0-1\n/usr/bin/pacman is owned by pacman 7.0.0-1\n"), nil
	}
	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"git", "pacman"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Bare names must reach pacman -Qo intact so its $PATH resolution works.
	if !reflect.DeepEqual(gotArgs, []string{"git", "pacman"}) {
		t.Errorf("bare command names not passed through intact: got %v", gotArgs)
	}
	if !strings.Contains(out, "is owned by git") {
		t.Errorf("expected owned output, got: %s", out)
	}
}

func TestOwnsUnownedReturnsError(t *testing.T) {
	setupOwnsMocks(t)
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		return []byte(""), errors.New("exit status 1: error: No package owns /nope")
	}
	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"/nope"}) })
	if err == nil {
		t.Fatal("expected non-zero error for unowned path")
	}
	if strings.Contains(out, "is owned by") {
		t.Errorf("did not expect owned output, got: %s", out)
	}
}

func TestOwnsPartialSuccess(t *testing.T) {
	setupOwnsMocks(t)
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		return []byte("/usr/bin/git is owned by git 2.52.0-1\n"), errors.New("exit status 1: error: No package owns /nope")
	}
	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"/usr/bin/git", "/nope"}) })
	if err == nil {
		t.Fatal("expected non-zero error on partial results")
	}
	if !strings.Contains(out, "/usr/bin/git is owned by git (2.52.0-1)") {
		t.Errorf("expected owned entry printed despite error, got: %s", out)
	}
}

func TestOwnsJSONShape(t *testing.T) {
	setupOwnsMocks(t)
	jsonFlag = true
	ui.JSONMode = true
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		return []byte("/usr/bin/git is owned by git 2.52.0-1\n/etc/pacman.conf is owned by pacman 7.0.0-1\n"), nil
	}
	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"/usr/bin/git", "/etc/pacman.conf"}) })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got []ownedEntry
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("JSON did not decode into []ownedEntry: %v (%s)", err, out)
	}
	want := []ownedEntry{
		{Path: "/usr/bin/git", Package: "git", Version: "2.52.0-1"},
		{Path: "/etc/pacman.conf", Package: "pacman", Version: "7.0.0-1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("JSON = %+v, want %+v", got, want)
	}
	for _, key := range []string{`"path"`, `"package"`, `"version"`} {
		if !strings.Contains(out, key) {
			t.Errorf("expected JSON key %s in %s", key, out)
		}
	}
}

func TestOwnsJSONPartialSuccessReturnsError(t *testing.T) {
	setupOwnsMocks(t)
	jsonFlag = true
	ui.JSONMode = true
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		return []byte("/usr/bin/git is owned by git 2.52.0-1\n"), errors.New("exit status 1")
	}
	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"/usr/bin/git", "/nope"}) })
	if err == nil {
		t.Fatal("expected non-zero error on partial JSON results")
	}
	var got []ownedEntry
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("expected JSON array of owned entries despite error: %v (%s)", err, out)
	}
	if len(got) != 1 || got[0].Package != "git" {
		t.Errorf("JSON = %+v, want one git entry", got)
	}
}

func TestOwnsNoArgsIsError(t *testing.T) {
	setupOwnsMocks(t)
	if err := owns(ownsCmd, []string{}); err == nil {
		t.Fatal("expected error with no args")
	}
}

func TestOwnsEmptyOutputIsError(t *testing.T) {
	setupOwnsMocks(t)
	ownsRunPacmanQo = func(args []string) ([]byte, error) { return []byte(""), nil }
	var err error
	captureStdout(func() { err = owns(ownsCmd, []string{"/usr/bin/git"}) })
	if err == nil {
		t.Fatal("expected error on unexpected empty output with nil runner error")
	}
}

func TestOwnsPacmanQoArgsAddsDoubleDash(t *testing.T) {
	got := ownsPacmanQoArgs([]string{"-weird-file", "/usr/bin/git"})
	want := []string{"-Qo", "--", "-weird-file", "/usr/bin/git"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ownsPacmanQoArgs = %v, want %v", got, want)
	}
}

func TestOwnsBatchesLargeArgLists(t *testing.T) {
	setupOwnsMocks(t)
	args := make([]string, ownsBatchSize+5)
	for i := range args {
		args[i] = fmt.Sprintf("/path/%d", i)
	}

	var batchSizes []int
	calls := 0
	ownsRunPacmanQo = func(batch []string) ([]byte, error) {
		calls++
		batchSizes = append(batchSizes, len(batch))
		if calls == 1 {
			return []byte("/path/0 is owned by pkg0 1.0-1\n"), errors.New("batch1 partial error")
		}
		return []byte("/path/64 is owned by pkg64 2.0-1\n"), errors.New("batch2 partial error")
	}

	var err error
	out := captureStdout(func() { err = owns(ownsCmd, args) })
	if calls != 2 {
		t.Fatalf("expected 2 batches, got %d (sizes=%v)", calls, batchSizes)
	}
	if !reflect.DeepEqual(batchSizes, []int{ownsBatchSize, 5}) {
		t.Errorf("batchSizes = %v, want [%d 5]", batchSizes, ownsBatchSize)
	}
	if !strings.Contains(out, "pkg0") || !strings.Contains(out, "pkg64") {
		t.Errorf("expected entries from both batches, got: %s", out)
	}
	if err == nil || !strings.Contains(err.Error(), "batch1 partial error") || !strings.Contains(err.Error(), "batch2 partial error") {
		t.Errorf("expected joined errors from all batches, got: %v", err)
	}
}

func TestOwnsJSONTotalFailureEmitsEmptyArrayAndReturnsError(t *testing.T) {
	setupOwnsMocks(t)
	jsonFlag = true
	ui.JSONMode = true
	ownsRunPacmanQo = func(args []string) ([]byte, error) {
		return nil, errors.New("exit status 1: No package owns /nope")
	}

	var err error
	out := captureStdout(func() { err = owns(ownsCmd, []string{"/nope"}) })
	if err == nil {
		t.Fatal("expected non-zero error on total failure")
	}
	if strings.TrimSpace(out) != "[]" {
		t.Errorf("expected [] on stdout in --json mode, got: %q", out)
	}
}
