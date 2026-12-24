package cmd

import (
	"fmt"
	"strings"

	"github.com/abhigyan-chatterjee/aurora/internal/run"
	"github.com/abhigyan-chatterjee/aurora/internal/ui"
	"github.com/spf13/cobra"
)

// Injectable runners so unit tests never need a live pacman or pactree.
var (
	whyRunPacmanQi = func(pkg string) ([]byte, error) {
		return run.OutputC(run.QueryTimeout, "pacman", "-Qi", pkg)
	}
	whyRunPactree = func(pkg string) ([]byte, error) {
		return run.OutputC(run.QueryTimeout, "pactree", "-r", "-d", "3", pkg)
	}
	whyHasPactree = func() bool {
		return run.Exists("pactree")
	}
)

// whyInfo is the portion of `pacman -Qi` output `aurora why` explains.
type whyInfo struct {
	InstallReason string
	RequiredBy    []string
	OptionalFor   []string
}

func (info whyInfo) explicit() bool {
	return strings.Contains(strings.ToLower(info.InstallReason), "explicitly")
}

func (info whyInfo) dependency() bool {
	return strings.Contains(strings.ToLower(info.InstallReason), "dependency")
}

// whyJSON is the --json shape for `aurora why`.
type whyJSON struct {
	Package     string   `json:"package"`
	Installed   bool     `json:"installed"`
	Reason      string   `json:"reason"`
	RequiredBy  []string `json:"required_by"`
	OptionalFor []string `json:"optional_for"`
}

func parsePacmanQi(out string) whyInfo {
	fields := make(map[string]string)
	currentKey := ""

	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		// Continuation lines in `pacman -Qi` output begin with whitespace
		// and belong to the previous key.
		if (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) && currentKey != "" {
			fields[currentKey] = strings.TrimSpace(fields[currentKey] + " " + strings.TrimSpace(line))
			continue
		}
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		fields[key] = strings.TrimSpace(line[idx+1:])
		currentKey = key
	}

	return whyInfo{
		InstallReason: strings.TrimSpace(fields["Install Reason"]),
		RequiredBy:    parsePacmanQiNameList(fields["Required By"]),
		OptionalFor:   parsePacmanQiNameList(fields["Optional For"]),
	}
}

// isPacmanNotFound reports whether err is pacman reporting that the package
// is not installed. Exit code 1 alone is not proof: a broken pacman.conf, a
// missing database, or a permission failure can also exit 1 with a different
// message. OutputC forces LC_ALL=C, where pacman always prints
// "error: package '<pkg>' was not found" for a missing package.
func isPacmanNotFound(err error) bool {
	if err == nil {
		return false
	}
	return run.IsExitCode(err, 1) && strings.Contains(strings.ToLower(err.Error()), "was not found")
}

func parsePacmanQiNameList(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "None") {
		return []string{}
	}
	return strings.Fields(value)
}

func why(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("please provide exactly one package name")
	}
	pkg := args[0]
	if !ui.IsValidPkgName(pkg) {
		return fmt.Errorf("invalid package name: %q", pkg)
	}

	out, err := whyRunPacmanQi(pkg)
	if err != nil {
		if isPacmanNotFound(err) {
			if jsonFlag {
				if emitErr := ui.EmitJSON(whyJSON{
					Package:     pkg,
					Installed:   false,
					Reason:      "",
					RequiredBy:  []string{},
					OptionalFor: []string{},
				}); emitErr != nil {
					return emitErr
				}
				return &silentExitError{code: 1}
			}
			return fmt.Errorf("package %q is not installed", pkg)
		}
		return fmt.Errorf("could not query package %q with pacman -Qi: %w", pkg, err)
	}

	info := parsePacmanQi(string(out))
	if strings.TrimSpace(info.InstallReason) == "" {
		return fmt.Errorf("could not parse install reason from pacman -Qi output for %q", pkg)
	}
	if info.RequiredBy == nil {
		info.RequiredBy = []string{}
	}
	if info.OptionalFor == nil {
		info.OptionalFor = []string{}
	}

	if jsonFlag {
		return ui.EmitJSON(whyJSON{
			Package:     pkg,
			Installed:   true,
			Reason:      info.InstallReason,
			RequiredBy:  info.RequiredBy,
			OptionalFor: info.OptionalFor,
		})
	}

	switch {
	case info.explicit():
		ui.Out("%s was installed explicitly by you.\n", pkg)
		if len(info.RequiredBy) > 0 {
			ui.Out("Required by: %s.\n", strings.Join(info.RequiredBy, ", "))
		}
		if len(info.OptionalFor) > 0 {
			ui.Out("Optional for: %s.\n", strings.Join(info.OptionalFor, ", "))
		}

	case info.dependency():
		if len(info.RequiredBy) == 0 && len(info.OptionalFor) == 0 {
			ui.Out("%s was installed as a dependency, and nothing currently requires it (orphan).\n", pkg)
			if !conciseFlag {
				ui.Outln("Run 'aurora autoremove' to remove unneeded orphan dependencies.")
			}
		} else if len(info.RequiredBy) == 0 && len(info.OptionalFor) > 0 {
			ui.Out("%s was installed as a dependency. Nothing strictly requires it, but it is optionally used by other installed packages.\n", pkg)
			ui.Out("Optional for: %s.\n", strings.Join(info.OptionalFor, ", "))
			if !conciseFlag {
				ui.Outln("It is not considered an orphan by 'aurora autoremove'.")
			}
		} else {
			ui.Out("%s was installed as a dependency. Required by: %s.\n", pkg, strings.Join(info.RequiredBy, ", "))
			if len(info.OptionalFor) > 0 {
				ui.Out("Optional for: %s.\n", strings.Join(info.OptionalFor, ", "))
			}
			if whyHasPactree() {
				// Fail-open: the direct Required By list above is already
				// printed, so a pactree failure must not fail the command.
				if tree, err := whyRunPactree(pkg); err == nil {
					if treeStr := string(tree); strings.TrimSpace(treeStr) != "" {
						ui.Outln("Reverse dependency chain:")
						ui.Out("%s", treeStr)
						if !strings.HasSuffix(treeStr, "\n") {
							ui.Outln("")
						}
					}
				}
			}
		}

	default:
		if info.InstallReason != "" {
			ui.Out("%s is installed. Install reason: %s.\n", pkg, info.InstallReason)
		} else {
			ui.Out("%s is installed.\n", pkg)
		}
		if len(info.RequiredBy) > 0 {
			ui.Out("Required by: %s.\n", strings.Join(info.RequiredBy, ", "))
		}
		if len(info.OptionalFor) > 0 {
			ui.Out("Optional for: %s.\n", strings.Join(info.OptionalFor, ", "))
		}
	}

	return nil
}

var whyCmd = &cobra.Command{
	Use:   "why <package>",
	Short: "Explain why a package is installed",
	Long: `Explain why a package is installed: whether you installed it explicitly or it
arrived as a dependency of something else, what currently requires it, and —
for dependencies — the reverse dependency chain when pactree is available.

Examples:
  aurora why git
  aurora why libx11
  aurora why git --json`,
	RunE:              why,
	ValidArgsFunction: completePackageNames,
}

func init() {
	rootCmd.AddCommand(whyCmd)
}
