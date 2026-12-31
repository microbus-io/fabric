/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cfg

import (
	"bytes"
	"encoding/json/v2"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/microbus-io/errors"
	"go.yaml.in/yaml/v3"
)

/*
ConfigStore holds the values of config properties by domain, and then by property name. A domain is "all", which
applies to every host, or a hostname such as "my.example", which applies to that host and to its subdomains. A store is
not modified once built, so it is safe for concurrent use. ConfigStore is meant for the framework. A microservice reads
its configs with their getters, or with Connector.Config.

The YAML a store loads has the same shape:

	all:
	  SQL: sql.host
	hello.example:
	  Greeting: Ciao
	  Repeat: 3
	my.service:
	  Thresholds:
	    - 128
	    - 256
*/
type ConfigStore struct {
	values map[string]map[string]string
}

// NewConfigStore creates a store holding a copy of the values, by domain and then by property name, in the form in which
// [ConfigStore.Values] returns them: the domains must be in lowercase, and neither the domains nor the names may be
// surrounded by spaces. [ConfigStore.Value] does not find the values of any others.
func NewConfigStore(values map[string]map[string]string) *ConfigStore {
	s := &ConfigStore{values: map[string]map[string]string{}}
	for domain, names := range values {
		s.values[domain] = maps.Clone(names)
		if s.values[domain] == nil {
			s.values[domain] = map[string]string{}
		}
	}
	return s
}

// LoadConfigStore creates a store from the YAML of a config file. A list or a mapping is stored as JSON text, and any other
// value as it is written. A null, written as nothing, ~ or null, is left out, so that a broader domain or the default
// applies, while an empty string, written as "", sets the empty value.
//
// Quote a string that begins with ! or &, which have a meaning of their own in YAML. One that begins with ! is an error
// without the quotes, and so is a single word that begins with &. If more words follow the one that begins with &, that
// word is lost without an error.
//
// Domains are trimmed and lowercased, and property names are trimmed. A domain written two ways, such as example.com and
// EXAMPLE.COM, is an error, and so is a property name written two ways within a domain. A file with more than one YAML
// document is an error too.
func LoadConfigStore(data []byte) (*ConfigStore, error) {
	s := &ConfigStore{values: map[string]map[string]string{}}
	err := s.load(data)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return s, nil
}

// ReadConfigStore creates a store from the config files that apply to a directory: config.yaml and then
// config.local.yaml, in each directory from the root down to dir. A later file overrides the values of an earlier one, and
// a null in it removes the value that an earlier one set for the same domain. ReadConfigStore returns a nil store if no
// config file applies to the directory. If any file cannot be read or does not parse, it returns an error that names every
// such file. The reason why a file does not parse can quote the file, secrets included, so set conceal to leave it out of
// the error.
func ReadConfigStore(dir string, conceal bool) (*ConfigStore, error) {
	s := &ConfigStore{values: map[string]map[string]string{}}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, errors.Trace(err)
	}
	var dirs []string
	for {
		dirs = append(dirs, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	var errs []error
	found := false
	for i := len(dirs) - 1; i >= 0; i-- {
		for _, name := range []string{"config.yaml", "config.local.yaml"} {
			fileName := filepath.Join(dirs[i], name)
			data, err := os.ReadFile(fileName)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			found = true
			if err != nil {
				errs = append(errs, errors.New("config file '%s': %w", fileName, err, "file", fileName))
				continue
			}
			err = s.load(data)
			if err != nil && conceal {
				errs = append(errs, errors.New("cannot unmarshal YAML file '%s'", fileName, "file", fileName))
			} else if err != nil {
				errs = append(errs, errors.New("cannot unmarshal YAML file '%s': %w", fileName, err, "file", fileName))
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	if !found {
		return nil, nil
	}
	return s, nil
}

// load merges the values of a config file's YAML into the store, overriding those already set. The file holds one YAML
// document.
func (s *ConfigStore) load(data []byte) error {
	var values map[string]map[string]yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	err := decoder.Decode(&values)
	if err != nil && !errors.Is(err, io.EOF) {
		return errors.Trace(err)
	}
	for err == nil {
		var next yaml.Node
		err = decoder.Decode(&next)
		if err != nil && !errors.Is(err, io.EOF) {
			return errors.Trace(err)
		}
		if err == nil && !emptyDocument(&next) {
			return errors.New("a config file must hold one YAML document")
		}
	}
	loaded := map[string]map[string]string{}
	domainsAsWritten := map[string]string{}
	for writtenDomain, names := range values {
		domain := strings.TrimSpace(strings.ToLower(writtenDomain))
		if other, ok := domainsAsWritten[domain]; ok {
			return errors.New("domain '%s' is written both as '%s' and as '%s'", domain, other, writtenDomain)
		}
		domainsAsWritten[domain] = writtenDomain
		loaded[domain] = maps.Clone(s.values[domain])
		if loaded[domain] == nil {
			loaded[domain] = map[string]string{}
		}
		namesAsWritten := map[string]string{}
		for writtenName, node := range names {
			name := strings.TrimSpace(writtenName)
			if other, ok := namesAsWritten[name]; ok {
				return errors.New("property '%s' of domain '%s' is written both as '%s' and as '%s'", name, domain, other, writtenName)
			}
			namesAsWritten[name] = writtenName
			if misreadString(&node) {
				return errors.New("property '%s' of domain '%s' has a string that begins with ! or & and is not in quotes", name, domain)
			}
			value, null, err := stringifyNode(node)
			if err != nil {
				return errors.Trace(err, "domain", domain, "name", name)
			}
			if null {
				delete(loaded[domain], name)
			} else {
				loaded[domain][name] = value
			}
		}
	}
	maps.Copy(s.values, loaded)
	return nil
}

// misreadString returns whether the node, or a node in it, is likely a string that should have been in quotes: one that
// begins with !, which YAML reads as a tag, or a word that begins with &, which it reads as the anchor of a null.
func misreadString(node *yaml.Node) bool {
	switch node.ShortTag() {
	case "!!str", "!!int", "!!float", "!!bool", "!!null", "!!timestamp", "!!binary", "!!map", "!!seq", "!!merge":
	default:
		return true
	}
	if node.Kind == yaml.ScalarNode && node.Anchor != "" && node.Value == "" && node.ShortTag() == "!!null" {
		return true
	}
	return slices.ContainsFunc(node.Content, misreadString)
}

// stringifyNode converts a YAML value node to its string form: a scalar keeps its text as written, and a mapping or
// a sequence is canonicalized to JSON text. An alias has the value of the node it refers to. It reports a null rather
// than converting it.
func stringifyNode(node yaml.Node) (value string, null bool, err error) {
	if node.Kind == yaml.AliasNode {
		node = *node.Alias
	}
	if node.Kind == yaml.ScalarNode {
		if node.ShortTag() == "!!null" {
			return "", true, nil
		}
		return node.Value, false, nil
	}
	var v any
	err = node.Decode(&v)
	if err != nil {
		return "", false, errors.Trace(err)
	}
	switch v := v.(type) {
	case nil:
		return "", true, nil
	case string:
		return v, false, nil
	}
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return "", false, errors.Trace(err)
	}
	return string(b), false, nil
}

// emptyDocument returns whether a YAML document holds nothing, or only a null.
func emptyDocument(doc *yaml.Node) bool {
	if len(doc.Content) == 0 {
		return true
	}
	return len(doc.Content) == 1 && doc.Content[0].Kind == yaml.ScalarNode && doc.Content[0].ShortTag() == "!!null"
}

// Value returns the value of the property that is most specific to the host, and whether there is one. It looks for a value
// set for the host itself, then for each of its domains, from the longest to the shortest, and then for "all". The
// hostname is not case-sensitive, but the property name is. A nil store holds no value.
func (s *ConfigStore) Value(host string, name string) (value string, ok bool) {
	if s == nil {
		return "", false
	}
	host = strings.TrimSpace(strings.ToLower(host))
	name = strings.TrimSpace(name)
	value, ok = s.values["all"][name]
	segments := strings.Split(host, ".")
	for i := len(segments) - 1; i >= 0; i-- {
		if v, found := s.values[strings.Join(segments[i:], ".")][name]; found {
			value, ok = v, true
		}
	}
	return value, ok
}

// Values returns a copy of the values, by domain and then by property name. A nil store holds no value.
func (s *ConfigStore) Values() map[string]map[string]string {
	if s == nil {
		return map[string]map[string]string{}
	}
	values := make(map[string]map[string]string, len(s.values))
	for domain, names := range s.values {
		values[domain] = maps.Clone(names)
	}
	return values
}
