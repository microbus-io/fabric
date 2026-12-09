package myserviceapi

import (
	"github.com/microbus-io/errors"
)

// MyConfigStr is the value of the MyConfig config, a X.
type MyConfigStr string

// String returns the value as a plain string.
func (s MyConfigStr) String() string {
	return string(s)
}

// Parse parses the value.
func (s MyConfigStr) Parse() (parsed any, err error) {
	// HINT: Parse the value into what the microservice uses, such as a list of entries, and name the method and its
	// result after it. Return an error for a value that does not parse. Do not read files or the environment
	if string(s) == "" {
		return nil, errors.New("MyConfig is required")
	}
	return string(s), nil
}

// Validate returns an error if the value is not valid.
func (s MyConfigStr) Validate() error {
	_, err := s.Parse()
	return err // No trace
}
