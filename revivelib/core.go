// Package revivelib provides revive's linting functionality as a lib.
package revivelib

import (
	"flag"
	"fmt"
	"go/build"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/revive-lint/dots"

	"github.com/mgechev/revive/config"
	"github.com/mgechev/revive/internal/timing"
	"github.com/mgechev/revive/lint"
	"github.com/mgechev/revive/logging"
)

// Revive is responsible for running linters and formatters
// and returning a set of results.
type Revive struct {
	config       *lint.Config
	lintingRules []lint.Rule
	logger       *slog.Logger
	maxOpenFiles int
}

// New creates a new instance of [Revive] lint runner.
func New(
	conf *lint.Config,
	setExitStatus bool,
	maxOpenFiles int,
	extraRules ...ExtraRule,
) (*Revive, error) {
	logger, err := logging.GetLogger()
	if err != nil {
		return nil, fmt.Errorf("initializing revive - getting logger: %w", err)
	}

	if setExitStatus {
		conf.ErrorCode = 1
		conf.WarningCode = 1
	}

	extraRuleInstances := make([]lint.Rule, len(extraRules))
	for i, extraRule := range extraRules {
		extraRuleInstances[i] = extraRule.Rule

		ruleName := extraRule.Rule.Name()

		_, isRuleAlreadyConfigured := conf.Rules[ruleName]
		if !isRuleAlreadyConfigured {
			conf.Rules[ruleName] = extraRule.DefaultConfig
		}
	}

	doneRules := timing.Track(logger, "rules-setup")
	lintingRules, err := config.GetLintingRules(conf, extraRuleInstances)
	if err != nil {
		doneRules("error", err)
		return nil, fmt.Errorf("initializing revive - getting lint rules: %w", err)
	}
	doneRules("rules", len(lintingRules))

	logger.Info("Config loaded", "rules", slices.Collect(maps.Keys(conf.Rules)))

	return &Revive{
		logger:       logger,
		config:       conf,
		lintingRules: lintingRules,
		maxOpenFiles: maxOpenFiles,
	}, nil
}

// Lint the included patterns, skipping excluded ones.
func (r *Revive) Lint(patterns ...*LintPattern) (<-chan lint.Failure, error) {
	includePatterns := []string{}
	excludePatterns := []string{}

	for _, lintpkg := range patterns {
		if lintpkg.IsExclude() {
			excludePatterns = append(excludePatterns, lintpkg.Pattern())
		} else {
			includePatterns = append(includePatterns, lintpkg.Pattern())
		}
	}

	return r.lintResolved(func() ([][]string, error) {
		return getPackages(includePatterns, r.excludes(excludePatterns))
	})
}

// LintFiles lints the given Go files, skipping those the exclude patterns match. Unlike [Revive.Lint],
// which lints each file it is given alone, it lints the files of one directory together as one package,
// as [Revive.Lint] lints a directory. Given no files, it lints nothing. The files must exist.
func (r *Revive) LintFiles(files, excludePatterns []string) (<-chan lint.Failure, error) {
	if len(files) == 0 {
		failures := make(chan lint.Failure)
		close(failures)
		return failures, nil
	}

	return r.lintResolved(func() ([][]string, error) {
		// The file names are not trimmed, as patterns are: a file name may start or end with a space.
		// dots lists each file once, as cleanPaths spells it.
		resolved, err := dots.ResolvePackages(cleanPaths(files), cleanPaths(normalizeSplit(r.excludes(excludePatterns))))
		if err != nil {
			return nil, err
		}
		return groupByDir(resolved), nil
	})
}

// lintResolved lints the packages resolve returns, timing their resolution.
func (r *Revive) lintResolved(resolve func() ([][]string, error)) (<-chan lint.Failure, error) {
	donePackages := timing.Track(r.logger, "package-resolution")
	packages, err := resolve()
	if err != nil {
		donePackages("error", err)
		return nil, fmt.Errorf("linting - getting packages: %w", err)
	}
	donePackages("packages", len(packages), "files", timing.Value(func() any { return countFiles(packages) }))

	return r.lintPackages(packages)
}

// excludes returns the exclude patterns to apply: the given ones, else those of the configuration, else vendor/...
func (r *Revive) excludes(excludePatterns []string) []string {
	if len(excludePatterns) == 0 {
		excludePatterns = r.config.Exclude
	}
	if len(excludePatterns) == 0 {
		excludePatterns = []string{"vendor/..."}
	}
	return excludePatterns
}

// cleanPaths returns the paths cleaned, as dots gives the files of a directory it resolves, so that dots matches
// a file to an exclude pattern however both are spelled: sub/a.go, ./sub/a.go and, on Windows, sub\a.go.
// Patterns with ... are left alone, as dots recognizes them by their forward slashes.
func cleanPaths(paths []string) []string {
	cleaned := make([]string, len(paths))
	for i, p := range paths {
		cleaned[i] = p
		if !strings.Contains(p, "...") {
			cleaned[i] = filepath.Clean(p)
		}
	}
	return cleaned
}

// groupByDir merges the files of packages into one package per directory, in the order the directories first appear.
// As in a directory, it drops files that build constraints exclude: a //go:build ignore generator in package main
// would make the whole package a main package, and files for other platforms would redeclare each other's declarations.
func groupByDir(packages [][]string) [][]string {
	index := map[string]int{}
	var grouped [][]string
	for _, files := range packages {
		for _, file := range files {
			dir := filepath.Dir(file)
			// A file that cannot be read is kept, so that linting it reports why.
			if match, err := build.Default.MatchFile(dir, filepath.Base(file)); err == nil && !match {
				continue
			}
			n, ok := index[dir]
			if !ok {
				n = len(grouped)
				index[dir] = n
				grouped = append(grouped, nil)
			}
			grouped[n] = append(grouped[n], file)
		}
	}
	return grouped
}

func (r *Revive) lintPackages(packages [][]string) (<-chan lint.Failure, error) {
	revive := lint.New(func(file string) ([]byte, error) {
		contents, err := os.ReadFile(file) //nolint:gosec // ignore G304: potential file inclusion via variable
		if err != nil {
			return nil, fmt.Errorf("reading file %v: %w", file, err)
		}

		return contents, nil
	}, r.maxOpenFiles)
	revive.SetLogger(r.logger)

	failures, err := revive.Lint(packages, r.lintingRules, *r.config)
	if err != nil {
		return nil, fmt.Errorf("linting - retrieving failures channel: %w", err)
	}

	return failures, nil
}

// Format gets the output for a given failures channel from [Revive.Lint].
func (r *Revive) Format(
	formatterName string,
	failuresChan <-chan lint.Failure,
) (output string, exitCode int, err error) { //nolint:nonamedreturns // named return values are used for clarity
	conf := r.config
	reportedFailures := 0

	formatChan := make(chan lint.Failure)
	exitChan := make(chan bool)

	formatter, err := config.GetFormatter(formatterName)
	if err != nil {
		return "", 0, fmt.Errorf("formatting - getting formatter: %w", err)
	}

	var (
		out       string
		formatErr error
	)

	go func() {
		out, formatErr = formatter.Format(formatChan, *conf)

		exitChan <- true
	}()

	for failure := range failuresChan {
		if failure.Confidence < conf.Confidence {
			continue
		}

		if exitCode == 0 {
			exitCode = conf.WarningCode
		}

		if failure.SeverityFor(conf) == lint.SeverityError {
			exitCode = conf.ErrorCode
		}

		reportedFailures++
		formatChan <- failure
	}

	// The formatter runs concurrently with linting, draining failuresChan above is what drives it:
	// measure only the work left once every failure has been delivered.
	doneFormat := timing.Track(r.logger, "format", "formatter", formatter.Name())
	close(formatChan)
	<-exitChan
	doneFormat("failures", reportedFailures)

	if formatErr != nil {
		return "", exitCode, fmt.Errorf("formatting: %w", formatErr)
	}

	return out, exitCode, nil
}

func getPackages(includePatterns []string, excludePatterns ArrayFlags) ([][]string, error) {
	globs := normalizeSplit(includePatterns)
	if len(globs) == 0 {
		globs = append(globs, ".")
	}

	packages, err := dots.ResolvePackages(globs, normalizeSplit(excludePatterns))
	if err != nil {
		return nil, fmt.Errorf("getting packages - resolving packages in dots: %w", err)
	}

	return packages, nil
}

func countFiles(packages [][]string) int {
	count := 0
	for _, files := range packages {
		count += len(files)
	}
	return count
}

func normalizeSplit(strs []string) []string {
	res := []string{}

	for _, s := range strs {
		t := strings.Trim(s, " \t")
		if t != "" {
			res = append(res, t)
		}
	}

	return res
}

// ArrayFlags type for string list.
// Implements [flag.Value] interface, to be used in command line arguments.
type ArrayFlags []string

var _ flag.Value = (*ArrayFlags)(nil)

// String returns the space-separated representation of the ArrayFlags.
func (i *ArrayFlags) String() string {
	return strings.Join([]string(*i), " ")
}

// Set value for array flags.
func (i *ArrayFlags) Set(value string) error {
	*i = append(*i, value)

	return nil
}
