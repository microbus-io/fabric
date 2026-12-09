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

package configurator

import (
	"testing"

	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/testarossa"
)

// loadRepository creates a repository from the YAML of a config file.
func loadRepository(y string) (*repository, error) {
	store, err := cfg.LoadConfigStore([]byte(y))
	if err != nil {
		return nil, err
	}
	return &repository{store: store}, nil
}

func TestRepository_Equals(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	r, err := loadRepository(`
www.example.com:
  aaa: 111
example.com:
  bbb: 222
  bbbb: 2222
com:
  ccc: 333
all:
  ddd: 444
`)
	assert.NoError(err)

	rr, err := loadRepository(`
# Comment
example.com:
  bbbb: 2222
  bbb: 222
com:
  ccc: 333
all:
  ddd: 444
www.example.com:
  aaa: 111
`)
	assert.NoError(err)

	assert.True(r.Equals(rr))
	assert.True(rr.Equals(r))

	rrr, err := loadRepository(`
example.com:
  b: 2
  bbb: 222
com:
  CCC: 333
all:
  ddd: 444
www.example.com:
  aaa: 111
`)
	assert.NoError(err)

	assert.False(r.Equals(rrr))
	assert.False(rrr.Equals(r))

	// The digest agrees with Equals
	assert.Equal(r.digest(), rr.digest())
	assert.NotEqual(r.digest(), rrr.digest())
	empty := repository{store: cfg.NewConfigStore(map[string]map[string]string{})}
	emptyDomain := repository{store: cfg.NewConfigStore(map[string]map[string]string{"all": {}})}
	assert.False(empty.Equals(&emptyDomain))
	assert.NotEqual(empty.digest(), emptyDomain.digest())
	assert.Equal(empty.digest(), (&repository{}).digest())
}
