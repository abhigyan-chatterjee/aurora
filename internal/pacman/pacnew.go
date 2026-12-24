package pacman

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/abhigyan-chatterjee/aurora/internal/run"
)

// Testable hooks so unit tests can exercise both pacdiff and /etc fallback paths
// without invoking host tools or scanning the real /etc directory.
var (
	pacdiffExists = func() bool { return run.Exists("pacdiff") }
	runPacdiff    = func() ([]byte, error) { return run.Output(run.QueryTimeout, "pacdiff", "-o") }
	etcRoot       = "/etc"
)

// FindPacnewFiles returns sorted, deduplicated absolute paths to .pacnew and
// .pacsave files. It prefers `pacdiff -o` when pacman-contrib is installed and
// falls back to walking /etc otherwise.
func FindPacnewFiles() ([]string, error) {
	if pacdiffExists() {
		out, err := runPacdiff()
		if err == nil {
			return ParsePacdiffOutput(string(out)), nil
		}
		// A failing pacdiff must not hide .pacnew files: fall back to
		// walking the config tree directly.
	}
	return WalkPacnewDir(etcRoot)
}

// ParsePacdiffOutput parses line-delimited output from `pacdiff -o`, returning
// sorted, deduplicated, cleaned absolute paths. Only .pacnew and .pacsave
// files are kept; other extensions pacdiff can emit (e.g. .pacorig) are
// rejected.
func ParsePacdiffOutput(out string) []string {
	seen := make(map[string]struct{})
	var files []string

	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cleaned := filepath.Clean(line)
		if !strings.HasSuffix(cleaned, ".pacnew") && !strings.HasSuffix(cleaned, ".pacsave") {
			continue
		}
		if !filepath.IsAbs(cleaned) {
			abs, err := filepath.Abs(cleaned)
			if err != nil {
				continue
			}
			cleaned = abs
		}
		if _, exists := seen[cleaned]; exists {
			continue
		}
		seen[cleaned] = struct{}{}
		files = append(files, cleaned)
	}

	sort.Strings(files)
	return files
}

// WalkPacnewDir recursively walks root collecting non-directory entries ending
// in .pacnew or .pacsave. Permission-denied entries and unreadable
// subdirectories are skipped without failing the walk. Returns sorted,
// deduplicated absolute paths.
func WalkPacnewDir(root string) ([]string, error) {
	seen := make(map[string]struct{})

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			if os.IsPermission(err) || errors.Is(err, fs.ErrPermission) ||
				os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist) {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			return err
		}

		if d.IsDir() {
			return nil
		}

		if d.Type()&fs.ModeSymlink != 0 {
			fi, err := os.Stat(path)
			if err != nil || fi.IsDir() {
				// Broken symlink (target vanished) or a symlink to a
				// directory: never collected as a .pacnew file.
				return nil
			}
		}

		name := d.Name()
		if !strings.HasSuffix(name, ".pacnew") && !strings.HasSuffix(name, ".pacsave") {
			return nil
		}

		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		seen[abs] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if len(seen) == 0 {
		return nil, nil
	}

	files := make([]string, 0, len(seen))
	for f := range seen {
		files = append(files, f)
	}
	sort.Strings(files)
	return files, nil
}

// DiffNewPacnewFiles returns sorted paths present in after that were not in before.
func DiffNewPacnewFiles(before, after []string) []string {
	beforeSet := make(map[string]struct{}, len(before))
	for _, p := range before {
		beforeSet[filepath.Clean(p)] = struct{}{}
	}

	seen := make(map[string]struct{})
	var added []string
	for _, p := range after {
		cleaned := filepath.Clean(p)
		if _, existed := beforeSet[cleaned]; existed {
			continue
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		added = append(added, cleaned)
	}

	sort.Strings(added)
	return added
}
