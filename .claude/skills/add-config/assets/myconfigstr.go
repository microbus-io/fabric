package myserviceapi

import (
	"strings"

	"github.com/microbus-io/errors"
)

// MyConfigStr is the value of the MyConfig config, a X.
type MyConfigStr string

// String returns the value as a plain string.
func (s MyConfigStr) String() string {
	return string(s)
}

// Parse parses the value, a comma-separated list of entries.
func (s MyConfigStr) Parse() (parsed []string, err error) {
	// HINT: Parse the value into what the microservice uses, and name the method and its result after it. Return an
	// error for a value that does not parse. Accept the empty value, which the config takes when nothing sets it,
	// unless the config is required. Do not read files or the environment
	if string(s) == "" {
		return nil, nil
	}
	for entry := range strings.SplitSeq(string(s), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, errors.New("empty entry in '%s'", string(s))
		}
		parsed = append(parsed, entry)
	}
	return parsed, nil
}

// Validate returns an error if the value is not valid.
func (s MyConfigStr) Validate() error {
	_, err := s.Parse()
	return err // No trace
}
