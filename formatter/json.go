package formatter

import (
	"encoding/json"

	"github.com/mgechev/revive/lint"
)

// JSON is an implementation of the [lint.Formatter] interface
// which formats the errors to JSON.
type JSON struct {
	Metadata lint.FormatterMetadata
}

// Name returns the name of the formatter.
func (*JSON) Name() string {
	return "json"
}

// jsonObject defines a JSON object of an failure.
type jsonObject struct {
	Severity lint.Severity `json:"Severity"`
	//nolint:embeddedstructfieldcheck // backward compatibility
	lint.Failure `json:",inline"`
	// Fixable reports whether revive -fix resolves the failure.
	Fixable bool `json:"Fixable"`
}

func newJSONObject(failure lint.Failure, config *lint.Config) jsonObject {
	return jsonObject{
		Severity: failure.SeverityFor(config),
		Failure:  failure,
		Fixable:  failure.Fix != nil,
	}
}

// Format formats the failures gotten from the lint.
func (*JSON) Format(failures <-chan lint.Failure, config lint.Config) (string, error) {
	var slice []jsonObject
	for failure := range failures {
		slice = append(slice, newJSONObject(failure, &config))
	}
	result, err := json.Marshal(slice)
	if err != nil {
		return "", err
	}
	return string(result), err
}
