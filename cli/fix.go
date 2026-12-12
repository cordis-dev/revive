package cli

import (
	"fmt"
	"log/slog"
	"slices"

	"github.com/mgechev/revive/config"
	"github.com/mgechev/revive/internal/fix"
	"github.com/mgechev/revive/lint"
)

// maxFixRounds bounds how often the files are fixed and linted again. Two rounds are usual:
// a fix may have to wait for an overlapping one, or make another one possible.
const maxFixRounds = 10

// checkFixRules returns an error if -fix-rules names a rule that does not exist: it would fix nothing.
// A rule that is not enabled is fine. conf has the extra rules, which config does not know.
func checkFixRules(conf *lint.Config) error {
	for _, name := range fixRules {
		_, configured := conf.Rules[name]
		if !configured && !slices.ContainsFunc(config.AllRules(), func(r lint.Rule) bool { return r.Name() == name }) {
			return fmt.Errorf("cannot find rule to fix: %q", name)
		}
	}
	return nil
}

// fixFailures applies the fixes of the failures and lints again with relint, until there is nothing left to fix.
// It returns the failures that remain, also along with an error if only some files could not be fixed.
func fixFailures(logger *slog.Logger, failures <-chan lint.Failure, relint func() (<-chan lint.Failure, error)) (<-chan lint.Failure, error) {
	var fixErr error
	for range maxFixRounds {
		var found, toFix []lint.Failure
		for failure := range failures {
			found = append(found, failure)
			if fixRules == nil || slices.Contains(fixRules, failure.RuleName) {
				toFix = append(toFix, failure)
			}
		}

		var applied int
		applied, fixErr = fix.Apply(toFix)
		if applied == 0 {
			remaining := make(chan lint.Failure, len(found))
			for _, failure := range found {
				remaining <- failure
			}
			close(remaining)
			return remaining, fixErr
		}
		logger.Info("Fixes applied", "fixes", applied)

		var err error
		failures, err = relint()
		if err != nil {
			return nil, err
		}
	}
	return failures, fixErr
}
