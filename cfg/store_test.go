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
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/testarossa"
)

func TestConfigStore_Load(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	y := `
# Comments should be ok
www.example.com:
  aaa: 111
  multiline: |-
    Line1
    Line2
example.com:
  aaa: xxx
  bbb: 222
  override: 2
com:
  CCC: 333
  override: 1
www.another.com:
  aaa: xxx
empty:
all:
  ddd: 444
  override: 0
`

	r, err := LoadConfigStore([]byte(y))
	if !assert.NoError(err) {
		return
	}

	cases := map[string]string{
		"aaa":       "111",
		"bbb":       "222",
		"CCC":       "333",
		"ddd":       "444",
		"override":  "2",
		"multiline": "Line1\nLine2",
	}
	for name, expected := range cases {
		value, ok := r.Value("www.example.com", name)
		assert.True(ok)
		assert.Equal(expected, value)
	}

	cases = map[string]string{
		"aaa":      "xxx",
		"bbb":      "222",
		"CCC":      "333",
		"ddd":      "444",
		"override": "2",
	}
	for name, expected := range cases {
		value, ok := r.Value("EXAMPLE.com", name)
		assert.True(ok)
		assert.Equal(expected, value)
	}

	_, ok := r.Value("www.EXAMPLE.com", "foo")
	assert.False(ok)
	_, ok = r.Value("example.com", "multiLINE")
	assert.False(ok)
}

func TestConfigStore_LoadNested(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	y := `
my.service:
  thresholds:
    - 123
    - 456
  limits:
    write: 4
    read: 8
  quoted: '[1,2]'
  deep:
    outer:
      flag: true
      name: x
`

	r, err := LoadConfigStore([]byte(y))
	if !assert.NoError(err) {
		return
	}

	cases := map[string]string{
		"thresholds": `[123,456]`,
		"limits":     `{"read":8,"write":4}`, // JSON canonicalization sorts keys
		"quoted":     `[1,2]`,                // a quoted JSON string is stored verbatim
		"deep":       `{"outer":{"flag":true,"name":"x"}}`,
	}
	for name, expected := range cases {
		value, ok := r.Value("my.service", name)
		assert.True(ok)
		assert.Equal(expected, value)
	}
}

// TestConfigStore_LoadAlias pins that a YAML alias has the same value as the node it refers to.
func TestConfigStore_LoadAlias(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, written := range []string{"01234", "1.10", "2026-12-12", "yes", "hello", `""`, "~", "[1, 2]", "{a: 1}"} {
		s, err := LoadConfigStore([]byte("all:\n  A: &a " + written + "\n  B: *a\n"))
		if !assert.NoError(err, written) {
			continue
		}
		a, aOK := s.Value("my.host", "A")
		b, bOK := s.Value("my.host", "B")
		assert.Expect(
			b, a,
			bOK, aOK,
		)
	}
	s, err := LoadConfigStore([]byte("all:\n  A: &a 01234\n  B: *a\n"))
	assert.NoError(err)
	b, _ := s.Value("my.host", "B")
	assert.Equal("01234", b)
}

func TestConfigStore_Read(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	root := t.TempDir()
	dir := filepath.Join(root, "a", "b")
	err := os.MkdirAll(dir, 0o700)
	if !assert.NoError(err) {
		return
	}
	write := func(name string, content string) {
		err := os.WriteFile(name, []byte(content), 0o600)
		assert.NoError(err)
	}
	write(filepath.Join(root, "config.yaml"), `
all:
  Kept: root
  Removed: root
  Overridden: root
My.Service:
  List: [1, 2]
`)
	write(filepath.Join(root, "a", "config.yaml"), "not: [valid")
	write(filepath.Join(dir, "config.yaml"), `
all:
  Removed:
  Overridden: dir
`)
	write(filepath.Join(dir, "config.local.yaml"), `
all:
  Overridden: local
`)

	// A file that does not parse fails the read, naming the file
	_, err = ReadConfigStore(dir, false)
	if assert.Error(err) {
		assert.Contains(err.Error(), filepath.Join(root, "a", "config.yaml"))
	}

	// The files from the root down to the directory apply in order
	write(filepath.Join(root, "a", "config.yaml"), "")
	s, err := ReadConfigStore(dir, false)
	if !assert.NoError(err) {
		return
	}
	value, ok := s.Value("my.service", "Kept")
	assert.Expect(value, "root", ok, true)
	_, ok = s.Value("my.service", "Removed")
	assert.False(ok)
	value, ok = s.Value("my.service", "Overridden")
	assert.Expect(value, "local", ok, true)
	value, ok = s.Value("MY.SERVICE", "List")
	assert.Expect(value, "[1,2]", ok, true)

	// A directory without files yields no store, and one with an empty file an empty store
	empty := t.TempDir()
	s, err = ReadConfigStore(empty, false)
	assert.NoError(err)
	assert.Nil(s)
	_, ok = s.Value("my.service", "Kept")
	assert.False(ok)
	write(filepath.Join(empty, "config.yaml"), "")
	s, err = ReadConfigStore(empty, false)
	if assert.NoError(err) && assert.NotNil(s) {
		assert.Zero(len(s.Values()))
	}
}

func TestConfigStore_LoadOneDocument(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	_, err := LoadConfigStore([]byte(`
all:
  A: 1
---
not: [valid
`))
	assert.Error(err)
	_, err = LoadConfigStore([]byte(`
all:
  A: 1
---
all:
  A: 2
`))
	if assert.Error(err) {
		assert.Contains(err.Error(), "one YAML document")
	}
	s, err := LoadConfigStore([]byte("---\nall:\n  A: 1\n"))
	if assert.NoError(err) {
		value, _ := s.Value("x.example", "A")
		assert.Equal("1", value)
	}

	// An empty trailing document loses nothing
	s, err = LoadConfigStore([]byte("all:\n  A: 1\n---\n"))
	if assert.NoError(err) {
		value, _ := s.Value("x.example", "A")
		assert.Equal("1", value)
	}
	_, err = LoadConfigStore([]byte("all:\n  A: 1\n---\n~\n---\n"))
	assert.NoError(err)
}

func TestConfigStore_NullIsEmpty(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	s, err := LoadConfigStore([]byte(`
all:
  Nothing: all
  Tilde: all
  Word: all
  QuotedWord: all
x.example:
  Nothing:
  Tilde: ~
  Word: null
  QuotedWord: "null"
`))
	if !assert.NoError(err) {
		return
	}
	for _, name := range []string{"Nothing", "Tilde", "Word"} {
		value, ok := s.Value("x.example", name)
		assert.Expect(value, "all", ok, true)
	}
	value, ok := s.Value("x.example", "QuotedWord")
	assert.Expect(value, "null", ok, true)
}

func TestConfigStore_EmptyStringIsAValue(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	s, err := LoadConfigStore([]byte(`
all:
  Double: all
  Single: all
x.example:
  Double: ""
  Single: ''
`))
	if !assert.NoError(err) {
		return
	}
	for _, name := range []string{"Double", "Single"} {
		value, ok := s.Value("x.example", name)
		assert.Expect(value, "", ok, true)
	}
	value, ok := s.Value("y.example", "Double")
	assert.Expect(value, "all", ok, true)

	// A later file's null removes the empty value of an earlier one
	err = s.load([]byte(`
x.example:
  Double:
`))
	if assert.NoError(err) {
		value, ok = s.Value("x.example", "Double")
		assert.Expect(value, "all", ok, true)
	}
}

func TestConfigStore_LoadRejectsKeysWrittenTwoWays(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	_, err := LoadConfigStore([]byte(`
example.com:
  A: 1
EXAMPLE.COM:
  A: 2
`))
	if assert.Error(err) {
		assert.Contains(err.Error(), "domain 'example.com' is written both as")
	}
	_, err = LoadConfigStore([]byte(`
example.com:
  A: 1
  " A": 2
`))
	if assert.Error(err) {
		assert.Contains(err.Error(), "property 'A' of domain 'example.com' is written both as")
	}
}

func TestConfigStore_Copies(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	values := map[string]map[string]string{"all": {"A": "1"}}
	s := NewConfigStore(values)
	values["all"]["A"] = "2"
	value, _ := s.Value("x.example", "A")
	assert.Equal("1", value)

	copied := s.Values()
	copied["all"]["A"] = "3"
	value, _ = s.Value("x.example", "A")
	assert.Equal("1", value)
}

func TestConfigStore_ConcealParseErrors(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	dir := t.TempDir()
	fileName := filepath.Join(dir, "config.yaml")
	for _, content := range []string{
		"my.service:\n  Password: *hunter22\n",
		"Password: hunter22\n",
		"Password: !hunter22\n",
		"my.service:\n  Password: [!!int hunter22]\n",
	} {
		err := os.WriteFile(fileName, []byte(content), 0o600)
		assert.NoError(err)

		_, err = ReadConfigStore(dir, false)
		if assert.Error(err, content) {
			assert.Contains(err.Error(), fileName)
			assert.Contains(err.Error(), "hunter2")
		}
		_, err = ReadConfigStore(dir, true)
		if assert.Error(err, content) {
			assert.Contains(err.Error(), fileName)
			assert.NotContains(fmt.Sprintf("%+v", err), "hunter2")
		}
	}
}

func TestConfigStore_RefusesMisreadStrings(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, written := range []string{
		"!hunter22", "!hunter22 rest", "!!hunter22", "&hunter22", "[!hunter22 ]", "{a: !hunter22 }", "{a: [1, &hunter22 ]}",
	} {
		_, err := LoadConfigStore([]byte("my.service:\n  Password: " + written + "\n"))
		if assert.Error(err, written) {
			assert.Contains(err.Error(), "Password")
			assert.NotContains(err.Error(), "hunter22")
		}
	}
	for written, expected := range map[string]string{
		"'!hunter22'":   "!hunter22",
		`"&hunter22"`:   "&hunter22",
		"hunter!&22":    "hunter!&22",
		"!!str 22":      "22",
		"&a hunter22":   "hunter22",
		"['!hunter22']": `["!hunter22"]`,
	} {
		s, err := LoadConfigStore([]byte("my.service:\n  Password: " + written + "\n"))
		if assert.NoError(err, written) {
			value, ok := s.Value("my.service", "Password")
			assert.Expect(value, expected, ok, true)
		}
	}
}
