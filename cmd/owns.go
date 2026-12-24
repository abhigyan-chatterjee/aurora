package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/abhigyan-chatterjee/aurora/internal/run"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/spf13/cobra"
)

// ownsBatchSize limits how many targets are passed to a single `pacman -Qo`
// invocation so pacman's 8-bit exit status cannot wrap to 0 when 256+ fail.
const ownsBatchSize = 64

func ownsPacmanQoArgs(args []string) []string {
	return append([]string{"-Qo", "--"}, args...)
}

// ownsRunPacmanQo is injectable so unit tests never need a live pacman.
var ownsRunPacmanQo = func(args []string) ([]byte, error) {
	return run.OutputC(run.QueryTimeout, "pacman", ownsPacmanQoArgs(args)...)
}

// ownedEntry is one parsed `pacman -Qo` line and the --json shape for `aurora owns`.
type ownedEntry struct {
	Path    string `json:"path"`
	Package string `json:"package"`
	Version string `json:"version"`
}

func parsePacmanQo(out string) []ownedEntry {
	entries := []ownedEntry{}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		// LastIndex so a file path containing spaces parses accurately.
		idx := strings.LastIndex(line, " is owned by ")
		if idx < 0 {
			continue
		}
		path := strings.TrimSpace(line[:idx])
		rhs := strings.TrimSpace(line[idx+len(" is owned by "):])
		fields := strings.Fields(rhs)
		if len(fields) == 0 {
			continue
		}
		version := ""
		if len(fields) > 1 {
			version = fields[1]
		}
		entries = append(entries, ownedEntry{
			Path:    path,
			Package: fields[0],
			Version: version,
		})
	}
	return entries
}

func owns(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("please provide at least one file path or command name")
	}

	// Pass args straight through: pacman -Qo resolves bare command names
	// against $PATH itself, so they must not be rejected or pre-statted here.
	entries := []ownedEntry{}
	var batchErrs []error
	for i := 0; i < len(args); i += ownsBatchSize {
		end := i + ownsBatchSize
		if end > len(args) {
			end = len(args)
		}
		out, batchErr := ownsRunPacmanQo(args[i:end])
		// Parse any owned lines even when err != nil (partial results).
		entries = append(entries, parsePacmanQo(string(out))...)
		if batchErr != nil {
			batchErrs = append(batchErrs, batchErr)
		}
	}
	err := errors.Join(batchErrs...)

	if jsonFlag {
		if emitErr := ui.EmitJSON(entries); emitErr != nil {
			return emitErr
		}
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return fmt.Errorf("unexpected empty output from 'pacman -Qo'")
		}
		return nil
	}

	for _, e := range entries {
		if e.Version != "" {
			ui.Out("%s is owned by %s (%s)\n", e.Path, e.Package, e.Version)
		} else {
			ui.Out("%s is owned by %s\n", e.Path, e.Package)
		}
	}
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return fmt.Errorf("unexpected empty output from 'pacman -Qo'")
	}
	return nil
}

var ownsCmd = &cobra.Command{
	Use:   "owns <path...>",
	Short: "Show which package owns one or more files or commands",
	Long: `Show which package owns one or more files or commands, using pacman -Qo.
Bare command names are resolved against $PATH by pacman itself.

Examples:
  aurora owns /usr/bin/git
  aurora owns git pacman
  aurora owns /etc/pacman.conf --json`,
	RunE: owns,
}

func init() {
	rootCmd.AddCommand(ownsCmd)
}
