// Package cli implements the revive command line application.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/fatih/color"
	"github.com/spf13/afero"

	"github.com/mgechev/revive/config"
	"github.com/mgechev/revive/internal/timing"
	"github.com/mgechev/revive/lint"
	"github.com/mgechev/revive/logging"
	"github.com/mgechev/revive/revivelib"
)

const (
	defaultVersion = "dev"
	defaultCommit  = "none"
	defaultDate    = "unknown"
	defaultBuilder = "unknown"

	// gcPercent is the garbage collection target revive runs with unless GOGC is set. Parsing and type checking
	// allocate most of what a run keeps until it ends: with Go's default of 100, the collector uses about a third
	// of the CPU. Measured on the standard library's net, os and sync packages, 200 takes 3-8% less time
	// and 5-40% more memory at its peak.
	gcPercent = 200
)

var (
	version = defaultVersion
	commit  = defaultCommit
	date    = defaultDate
	builtBy = defaultBuilder
	// AppFs is used for operations related to user config files.
	AppFs = afero.NewOsFs()
)

// RunRevive runs the CLI for revive.
//
// It sets the garbage collection target of the process unless the GOGC environment variable is set.
func RunRevive(extraRules ...revivelib.ExtraRule) {
	tuneGC()

	// Move parsing flags outside of init(); otherwise, tests don't work properly.
	// More info: https://github.com/golang/go/issues/46869#issuecomment-865695953
	if err := initConfig(); err != nil {
		// Same exit codes as flag.ExitOnError.
		exitCode := 2
		if errors.Is(err, flag.ErrHelp) {
			exitCode = 0
		}
		os.Exit(exitCode) //revive:disable-line:deep-exit
	}

	if versionFlag {
		fmt.Print(getVersion(builtBy, date, commit, version))
		return
	}

	logger, err := logging.GetLogger()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1) //revive:disable-line:deep-exit
	}

	doneTotal := timing.Track(logger, "total")
	exitCode, err := runRevive(logger, extraRules...)
	doneTotal("error", err)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		exitCode = 1
	}

	os.Exit(exitCode) //revive:disable-line:deep-exit
}

func runRevive(logger *slog.Logger, extraRules ...revivelib.ExtraRule) (int, error) {
	doneConfig := timing.Track(logger, "config-load", "config", configPath)
	conf, err := config.GetConfig(configPath)
	if err != nil {
		doneConfig("error", err)
		return 0, err
	}
	doneConfig("rules", len(conf.Rules))

	newRevive := func() (*revivelib.Revive, error) {
		return revivelib.New(
			conf,
			setExitStatus,
			maxOpenFiles,
			extraRules...,
		)
	}
	revive, err := newRevive()
	if err != nil {
		return 0, err
	}
	if err := checkFixRules(conf); err != nil {
		return 0, err
	}
	// Fail before -fix edits files whose remaining failures could then not be reported.
	if _, err := config.GetFormatter(formatterName); err != nil {
		return 0, err
	}

	// -fix lints several times, but a paths file that is a pipe, such as /dev/stdin, can be read only once.
	targets, err := targetsToLint()
	if err != nil {
		return 0, err
	}
	failures, err := lintTargets(revive, targets)
	if err != nil {
		return 0, err
	}
	var fixErr error
	if fixFlag {
		failures, fixErr = fixFailures(logger, failures, func() (<-chan lint.Failure, error) {
			// This configures the rules again: package-naming checks each directory once per configuration.
			revive, err := newRevive()
			if err != nil {
				return nil, err
			}
			return lintTargets(revive, targets)
		})
		if failures == nil {
			return 0, fixErr
		}
	}

	output, exitCode, err := revive.Format(formatterName, failures)
	if err != nil {
		return 0, err
	}

	if output != "" {
		fmt.Println(output)
	}

	return exitCode, fixErr
}

// targetsToLint returns the files -paths-file lists, or else the files and packages given as arguments.
func targetsToLint() ([]string, error) {
	args := flag.Args()
	if pathsFile == nil {
		return args, nil
	}
	if len(args) > 0 {
		return nil, errors.New("-paths-file cannot be combined with files or packages to lint")
	}
	return readPathsFile(*pathsFile)
}

// lintTargets lints what targetsToLint returned.
func lintTargets(revive *revivelib.Revive, targets []string) (<-chan lint.Failure, error) {
	if pathsFile != nil {
		return revive.LintFiles(targets, excludePatterns)
	}

	packages := []*revivelib.LintPattern{}
	for _, file := range targets {
		packages = append(packages, revivelib.Include(file))
	}
	for _, file := range excludePatterns {
		packages = append(packages, revivelib.Exclude(file))
	}
	return revive.Lint(packages...)
}

var (
	configPath      string
	excludePatterns revivelib.ArrayFlags
	formatterName   string
	fixFlag         bool
	// fixRules are the rules whose failures -fix resolves, nil for all.
	fixRules      []string
	versionFlag   bool
	setExitStatus bool
	maxOpenFiles  int
	// pathsFile is the -paths-file value, nil if the flag is not set. Set, even to an empty name
	// (as an unset shell variable gives), the flag must name a paths file.
	pathsFile *string
)

var originalUsage = flag.Usage

func logo() string {
	return color.YellowString(` _ __ _____   _(_)__  _____
| '__/ _ \ \ / / \ \ / / _ \
| | |  __/\ V /| |\ V /  __/
|_|  \___| \_/ |_| \_/ \___|`)
}

func call() string {
	return color.MagentaString("revive -config c.toml -formatter friendly -exclude a.go -exclude b.go ./...")
}

func banner() string {
	return fmt.Sprintf(`
%s

Example:
  %s
`, logo(), call())
}

func buildDefaultConfigPath() string {
	var result string
	var homeDirFile string
	configFileName := "revive.toml"
	configDirFile := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), configFileName)

	if homeDir, err := os.UserHomeDir(); err == nil {
		homeDirFile = filepath.Join(homeDir, configFileName)
	}

	switch {
	case fileExist(configDirFile):
		result = configDirFile
	case fileExist(homeDirFile):
		result = homeDirFile
	default:
		result = ""
	}

	return result
}

func initConfig() error {
	if os.Getenv("REVIVE_FORCE_COLOR") == "1" {
		color.NoColor = false //nolint:reassign // We want to reassign the default value of NoColor to force colorizing for non-TTY environments.
	}

	flag.Usage = func() { //nolint:reassign // We want to reassign the default usage function to print our banner.
		fmt.Println(banner())
		originalUsage()
	}

	// command line help strings
	const (
		configUsage       = "path to the configuration TOML file, defaults to $XDG_CONFIG_HOME/revive.toml or $HOME/revive.toml, if present (i.e. -config myconf.toml)"
		excludeUsage      = "list of globs which specify files to be excluded (i.e. -exclude foo/...)"
		fixUsage          = "fix in place the failures that have a safe fix, and report only the others"
		fixRulesUsage     = "comma-separated `rules` whose failures to fix, instead of those of all rules; implies -fix (e.g. -fix-rules range,use-any)"
		formatterUsage    = "formatter to be used for the output (i.e. -formatter stylish)"
		versionUsage      = "get revive version"
		exitStatusUsage   = "set exit status to 1 if any issues are found, overwrites error-code and warning-code in config"
		maxOpenFilesUsage = "maximum number of open files at the same time"
		pathsFileUsage    = "`file` listing the Go files to lint as NUL-separated paths relative to the working directory, " +
			"instead of files or packages as arguments; missing files are skipped (e.g. -paths-file paths.bin)"
	)

	defaultConfigPath := buildDefaultConfigPath()

	flag.StringVar(&configPath, "config", defaultConfigPath, configUsage)
	flag.Var(&excludePatterns, "exclude", excludeUsage)
	flag.BoolVar(&fixFlag, "fix", false, fixUsage)
	flag.Func("fix-rules", fixRulesUsage, func(names string) error {
		fixFlag = true
		for name := range strings.SplitSeq(names, ",") {
			fixRules = append(fixRules, strings.TrimSpace(name))
		}
		return nil
	})
	flag.StringVar(&formatterName, "formatter", "", formatterUsage)
	flag.BoolVar(&versionFlag, "version", false, versionUsage)
	flag.BoolVar(&setExitStatus, "set_exit_status", false, exitStatusUsage)
	flag.IntVar(&maxOpenFiles, "max_open_files", 0, maxOpenFilesUsage)
	flag.Func("paths-file", pathsFileUsage, func(name string) error {
		pathsFile = &name
		return nil
	})

	flag.CommandLine.Init(os.Args[0], flag.ContinueOnError)
	return flag.CommandLine.Parse(os.Args[1:])
}

// tuneGC sets the garbage collection target to gcPercent, unless GOGC sets it. An empty GOGC sets nothing,
// as the runtime reads it.
func tuneGC() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(gcPercent)
	}
}

// getVersion returns build info (version, commit, date, and builtBy).
func getVersion(builtBy, date, commit, version string) string {
	var buildInfo string
	if date != defaultDate && builtBy != defaultBuilder {
		buildInfo = fmt.Sprintf("Built\t\t%s by %s\n", date, builtBy)
	}

	if commit != defaultCommit {
		buildInfo = fmt.Sprintf("Commit:\t\t%s\n%s", commit, buildInfo)
	}

	if version == defaultVersion {
		bi, ok := debug.ReadBuildInfo()
		if ok {
			version = strings.TrimPrefix(bi.Main.Version, "v")
			if buildInfo == "" {
				return fmt.Sprintf("version %s\n", version)
			}
		}
	}

	return fmt.Sprintf("Version:\t%s\n%s", version, buildInfo)
}

func fileExist(path string) bool {
	_, err := AppFs.Stat(path)
	return err == nil
}
