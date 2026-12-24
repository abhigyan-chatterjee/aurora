package pacman

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParsePacdiffOutput(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "empty",
			in:   "",
			want: nil,
		},
		{
			name: "whitespace only",
			in:   "   \n\t\n  ",
			want: nil,
		},
		{
			name: "sorts deduplicates and cleans",
			in:   "  /etc/systemd/journald.conf.pacnew  \n/etc//pacman.conf.pacnew\n\n/etc/locale.gen.pacsave\n/etc/pacman.conf.pacnew\n",
			want: []string{
				"/etc/locale.gen.pacsave",
				"/etc/pacman.conf.pacnew",
				"/etc/systemd/journald.conf.pacnew",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParsePacdiffOutput(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParsePacdiffOutput() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWalkPacnewDir(t *testing.T) {
	root := t.TempDir()

	// Files that must be collected.
	wantFiles := []string{
		filepath.Join(root, "a.pacnew"),
		filepath.Join(root, "sub", "b.pacsave"),
		filepath.Join(root, "sub", "nested", "c.pacnew"),
	}
	for _, f := range wantFiles {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("test"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Regular files that must be ignored.
	regular := filepath.Join(root, "pacman.conf")
	if err := os.WriteFile(regular, []byte("regular"), 0o644); err != nil {
		t.Fatal(err)
	}
	notSuffix := filepath.Join(root, "foo.pacnew.bak")
	if err := os.WriteFile(notSuffix, []byte("bak"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A directory ending in .pacnew must NOT be collected.
	dirPacnew := filepath.Join(root, "dir.pacnew")
	if err := os.Mkdir(dirPacnew, 0o755); err != nil {
		t.Fatal(err)
	}

	// Unreadable subdirectory (skipped non-fatally for non-root users).
	if os.Geteuid() != 0 {
		unreadable := filepath.Join(root, "secret")
		if err := os.Mkdir(unreadable, 0o755); err != nil {
			t.Fatal(err)
		}
		hidden := filepath.Join(unreadable, "hidden.pacnew")
		if err := os.WriteFile(hidden, []byte("hidden"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unreadable, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(unreadable, 0o755)
		})
	}

	got, err := WalkPacnewDir(root)
	if err != nil {
		t.Fatalf("WalkPacnewDir() unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, wantFiles) {
		t.Errorf("WalkPacnewDir() = %v, want %v", got, wantFiles)
	}
}

func TestWalkPacnewDir_MissingRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := WalkPacnewDir(missing); err == nil {
		t.Fatal("expected error for missing root directory")
	}
}

func TestFindPacnewFiles_PrefersPacdiff(t *testing.T) {
	origExists, origRun, origRoot := pacdiffExists, runPacdiff, etcRoot
	t.Cleanup(func() {
		pacdiffExists = origExists
		runPacdiff = origRun
		etcRoot = origRoot
	})

	pacdiffExists = func() bool { return true }
	runPacdiff = func() ([]byte, error) {
		return []byte("/etc/z.pacnew\n/etc/a.pacsave\n/etc/z.pacnew\n"), nil
	}
	etcRoot = filepath.Join(t.TempDir(), "should-not-be-walked")

	got, err := FindPacnewFiles()
	if err != nil {
		t.Fatalf("FindPacnewFiles() unexpected error: %v", err)
	}
	want := []string{"/etc/a.pacsave", "/etc/z.pacnew"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FindPacnewFiles() = %v, want %v", got, want)
	}
}

func TestFindPacnewFiles_PacdiffError(t *testing.T) {
	origExists, origRun := pacdiffExists, runPacdiff
	t.Cleanup(func() {
		pacdiffExists = origExists
		runPacdiff = origRun
	})

	sentinel := errors.New("pacdiff failed")
	pacdiffExists = func() bool { return true }
	runPacdiff = func() ([]byte, error) { return nil, sentinel }

	if _, err := FindPacnewFiles(); !errors.Is(err, sentinel) {
		t.Fatalf("FindPacnewFiles() error = %v, want %v", err, sentinel)
	}
}

func TestFindPacnewFiles_FallbackToWalk(t *testing.T) {
	origExists, origRun, origRoot := pacdiffExists, runPacdiff, etcRoot
	t.Cleanup(func() {
		pacdiffExists = origExists
		runPacdiff = origRun
		etcRoot = origRoot
	})

	root := t.TempDir()
	f := filepath.Join(root, "pacman.conf.pacnew")
	if err := os.WriteFile(f, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}

	pacdiffExists = func() bool { return false }
	runPacdiff = func() ([]byte, error) {
		t.Fatal("runPacdiff must not be called when pacdiff is unavailable")
		return nil, nil
	}
	etcRoot = root

	got, err := FindPacnewFiles()
	if err != nil {
		t.Fatalf("FindPacnewFiles() unexpected error: %v", err)
	}
	want := []string{f}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FindPacnewFiles() = %v, want %v", got, want)
	}
}

func TestDiffNewPacnewFiles(t *testing.T) {
	before := []string{"/etc/a.pacnew", "/etc/b.pacsave"}
	after := []string{"/etc/c.pacnew", "/etc//a.pacnew", "/etc/d.pacsave", "/etc/c.pacnew"}

	got := DiffNewPacnewFiles(before, after)
	want := []string{"/etc/c.pacnew", "/etc/d.pacsave"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DiffNewPacnewFiles() = %v, want %v", got, want)
	}

	if empty := DiffNewPacnewFiles(before, before); len(empty) != 0 {
		t.Errorf("expected no diff when slices match, got %v", empty)
	}
}
