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

package connector

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func TestConnector_HostAndID(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := NewConnector()
	assert.Equal("", con.Hostname())
	assert.NotEqual("", con.ID())
	con.SetHostname("example.com")
	assert.Equal("example.com", con.Hostname())
}

func TestConnector_NonCanonicalHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	alpha := New("alpha.non.canonical.headers.connector")
	beta := New("beta.non.canonical.headers.connector")
	beta.Subscribe("Headers", func(w http.ResponseWriter, r *http.Request) error {
		assert.Equal("v", r.Header.Get("X-Lower"))
		assert.Equal("", r.Header.Get("Host"))
		assert.Equal("beta.non.canonical.headers.connector", r.Host)
		for name := range r.Header {
			assert.Equal(http.CanonicalHeaderKey(name), name)
		}
		return nil
	}, sub.At("GET", "headers"), sub.Web())
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Header names set as given, rather than through Header or CopyHeaders, reach the handler canonical, and a Host
	// header gives way to the URL's host
	_, err = alpha.Request(ctx,
		pub.GET("https://beta.non.canonical.headers.connector/headers"),
		func(req *pub.Request) error {
			req.Header["x-lower"] = []string{"v"}
			req.Header["host"] = []string{"elsewhere.example"}
			return nil
		},
	)
	assert.NoError(err)
}

// TestConnector_DefaultPortOmitted checks the host and URL that a handler sees for a default and a non-default port. It
// runs on the transport that the environment selects.
func TestConnector_DefaultPortOmitted(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	hostSuffix := "default.port.omitted.connector"

	alpha := New("alpha." + hostSuffix)
	beta := New("beta." + hostSuffix)
	var host, url string
	handler := func(w http.ResponseWriter, r *http.Request) error {
		host = r.Host
		url = r.URL.String()
		return nil
	}
	beta.Subscribe("Default", handler, sub.At("GET", ":443/default"), sub.Web())
	beta.Subscribe("Internal", handler, sub.At("GET", ":444/internal"), sub.Web())
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// The default port is left out of the host and the URL, whether or not the caller named it
	for _, u := range []string{
		"https://beta." + hostSuffix + "/default?x=1",
		"https://beta." + hostSuffix + ":443/default?x=1",
	} {
		_, err = alpha.Request(ctx, pub.GET(u))
		if assert.NoError(err) {
			assert.Equal("beta."+hostSuffix, host)
			assert.Equal("https://beta."+hostSuffix+"/default?x=1", url)
		}
	}

	// Any other port is kept
	_, err = alpha.Request(ctx, pub.GET("https://beta."+hostSuffix+":444/internal"))
	if assert.NoError(err) {
		assert.Equal("beta."+hostSuffix+":444", host)
		assert.Equal("https://beta."+hostSuffix+":444/internal", url)
	}
}

func TestConnector_BadHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := NewConnector()
	badHosts := []string{
		"$.example.com",
		"my!example.com",
		"example..com",
		"example.com.",
		".example.com",
		".",
		"",
	}
	for _, s := range badHosts {
		err := con.SetHostname(s)
		assert.Error(err)
	}
}

func TestConnector_Plane(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	randomPlane := utils.RandomIdentifier(12)

	// Before starting
	con := New("plane.connector")
	assert.Equal("", con.Plane())
	err := con.SetPlane("bad.plane.name")
	assert.Error(err)
	err = con.SetPlane(randomPlane)
	assert.NoError(err)
	assert.Equal(randomPlane, con.Plane())
	err = con.SetPlane("")
	assert.NoError(err)
	assert.Equal("", con.Plane())

	// After starting
	con = New("plane.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.NotEqual("", con.Plane())
	assert.NotEqual("microbus", con.Plane())
	assert.True(regexp.MustCompile(`\w{12,}`).MatchString(con.Plane())) // Hash of test name
	err = con.SetPlane("123plane456")
	assert.Error(err)
}

func TestConnector_PlaneEnv(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	// Bad plane name
	env.Push("MICROBUS_PLANE", "bad.plane.name")
	defer env.Pop("MICROBUS_PLANE")

	con := New("plane.env.connector")
	err := con.Startup(ctx)
	assert.Error(err)

	// Good plane name
	randomPlane := utils.RandomIdentifier(12)
	env.Push("MICROBUS_PLANE", randomPlane)
	defer env.Pop("MICROBUS_PLANE")

	con = New("plane.env.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Equal(randomPlane, con.Plane())
}

func TestConnector_PlaneOfProject(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	root := t.TempDir()
	mkdir := func(dir string) string {
		dir = filepath.Join(root, dir)
		err := os.MkdirAll(dir, 0o755)
		assert.NoError(err)
		return dir
	}
	project := func(dir string) string {
		dir = mkdir(dir)
		err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example\n"), 0o644)
		assert.NoError(err)
		return dir
	}

	// The directory that contains go.mod names the plane, from it or any directory below it
	shop := project("Shop")
	assert.Equal("shop", planeOfProject(shop))
	assert.Equal("shop", planeOfProject(mkdir("Shop/main/sub")))

	// A name with characters a plane cannot hold is hashed, regardless of case
	hashed := planeOfProject(project("a/My-Shop"))
	assert.True(regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(hashed), hashed)
	assert.Equal(hashed, planeOfProject(project("b/my-shop")))

	// A directory named go.mod does not count, and no go.mod above yields no plane
	mkdir("odd/go.mod")
	assert.Equal("", planeOfProject(mkdir("odd/sub")))
}

func TestConnector_Deployment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Before starting
	con := New("deployment.connector")
	assert.Equal("", con.Deployment())
	err := con.SetDeployment("NOGOOD")
	assert.Error(err)
	err = con.SetDeployment("lAb")
	assert.NoError(err)
	assert.Equal(LAB, con.Deployment())
	err = con.SetDeployment("")
	assert.NoError(err)
	assert.Equal("", con.Deployment())

	// After starting
	con = New("deployment.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.Equal(TESTING, con.Deployment())
	err = con.SetDeployment(LAB)
	assert.Error(err)
}

func TestConnector_DeploymentEnv(t *testing.T) {
	// No parallel - Setting envars
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("deployment.env.connector")

	env.Push("MICROBUS_DEPLOYMENT", "lAb")
	defer env.Pop("MICROBUS_DEPLOYMENT")

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Equal(LAB, con.Deployment())
}

func TestConnector_CloudLocality(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	for _, provider := range []string{"AWS", "aws", "GCP", "gcp"} {
		con := New("cloud.locality.connector")
		err := con.SetLocality(provider)
		assert.NoError(err, provider)
	}
	for _, tc := range []struct{ provider, zone, locality string }{
		{"aws", "us-east-1a", "us-east-1-a"},
		{"AWS", "ap-southeast-2b\n", "ap-southeast-2-b"},
		{"gcp", "projects/415104041262/zones/us-east1-a", "us-east-1-a"},
		{"GCP", "projects/415104041262/zones/europe-west12-c", "europe-west-12-c"},
		{"aws", "", ""},
		{"gcp", "projects/415104041262/zones/", ""},
	} {
		assert.Equal(tc.locality, localityOfZone(tc.provider, tc.zone), tc.zone)
	}
}

// TestConnector_IdentitySetBeforeStartup pins that OnStartup cannot change what identifies the microservice, with which
// it has connected by then.
func TestConnector_IdentitySetBeforeStartup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("identity.set.before.startup.connector")
	var plane string
	con.SetOnStartup(func(ctx context.Context) error {
		plane = con.Plane()
		assert.Error(con.SetPlane("another"))
		assert.Error(con.SetDeployment(PROD))
		assert.Error(con.SetLocality("us-west"))
		assert.Error(con.SetVersion(5))
		return nil
	})
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.Expect(
		con.Plane(), plane,
		con.Deployment(), TESTING,
		con.Locality(), "",
		con.Version(), 0,
	)
}

func TestConnector_Version(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Before starting
	con := New("version.connector")
	err := con.SetVersion(-1)
	assert.Error(err)
	err = con.SetVersion(123)
	assert.NoError(err)
	assert.Equal(123, con.Version())
	err = con.SetVersion(0)
	assert.NoError(err)
	assert.Zero(con.Version())

	// After starting
	con = New("version.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	err = con.SetVersion(123)
	assert.Error(err)
}

func TestConnector_ExternalizeURL(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := NewConnector()
	con.hostname = "my.service"
	ctx := t.Context()

	// URL with scheme - replace the scheme with a root-relative path
	assert.Equal("/other.service/endpoint", con.ExternalizeURL(ctx, "https://other.service/endpoint"))
	assert.Equal("/other.service/endpoint", con.ExternalizeURL(ctx, "http://other.service/endpoint"))
	assert.Equal("/other.service:444/endpoint", con.ExternalizeURL(ctx, "https://other.service:444/endpoint"))

	// URL starting with // - root-relative path to the other host
	assert.Equal("/other.service/path", con.ExternalizeURL(ctx, "//other.service/path"))

	// URL starting with / - root-relative path to this host
	assert.Equal("/my.service/some/resource", con.ExternalizeURL(ctx, "/some/resource"))

	// Other URL - return as-is
	assert.Equal("relative/path", con.ExternalizeURL(ctx, "relative/path"))
	assert.Equal("", con.ExternalizeURL(ctx, ""))

	// A host that starts with a slash or backslash never yields a protocol-relative URL
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, "///evil.example/x"))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, "https:///evil.example/x"))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, `https://\evil.example/x`))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, `//\evil.example/x`))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, `https:///\/evil.example/x`))

	// Tabs and newlines, which a browser drops, and leading spaces cannot hide a protocol-relative URL either
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, "https://\t/evil.example/x"))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, "/\n/evil.example/x"))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, " //evil.example/x"))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, `\\evil.example/x`))
	assert.Equal("/evil.example/x", con.ExternalizeURL(ctx, "https:evil.example/x"))

	// A scheme is recognized only at the start, so a URL in the query is kept
	assert.Equal(
		"/my.service/login?return=https://my.service/welcome",
		con.ExternalizeURL(ctx, "/login?return=https://my.service/welcome"),
	)
	assert.Equal(
		"/other.service/x?next=https://a.example/b",
		con.ExternalizeURL(ctx, "https://other.service/x?next=https://a.example/b"),
	)

	// Forwarding headers on the request do not make the URL absolute
	h := http.Header{}
	h.Set("X-Forwarded-Proto", "https")
	h.Set("X-Forwarded-Host", "www.example.com")
	h.Set("X-Forwarded-Prefix", "/app")
	ctxForwarded := frame.ContextWithFrameOf(t.Context(), h)
	assert.Equal("/my.service/some/resource", con.ExternalizeURL(ctxForwarded, "/some/resource"))
}

// TestConnector_InvalidHostnameFailsStartup checks that a startup that fails for an invalid hostname says so.
func TestConnector_InvalidHostnameFailsStartup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	err := New("BAD_HOST").Startup(t.Context())
	if assert.Error(err) {
		assert.Contains(err.Error(), "BAD_HOST")
	}
	err = NewConnector().Startup(t.Context())
	assert.Contains(err, "hostname is not set")
}

func TestConnector_ClearLocality(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("clear.locality.connector")
	assert.NoError(con.SetLocality("us-west"))
	assert.Equal("us-west", con.Locality())
	assert.NoError(con.SetLocality(""))
	assert.Equal("", con.Locality())
	assert.Error(con.SetLocality("us_west"))
	assert.NoError(con.SetLocality("us-east"))
}

// TestConnector_PlaneOfTestRun checks that the connectors of a test share a plane, but not with another run of the test.
func TestConnector_PlaneOfTestRun(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	assert.Equal(planeOfTest("TestFoo", "run1"), planeOfTest("TestFoo", "run1"))
	assert.NotEqual(planeOfTest("TestFoo", "run1"), planeOfTest("TestBar", "run1"))
	assert.NotEqual(planeOfTest("TestFoo", "run1"), planeOfTest("TestFoo", "run2"))

	alpha, beta := New("alpha.plane.of.test.run.connector"), New("beta.plane.of.test.run.connector")
	for _, con := range []*Connector{alpha, beta} {
		err := con.Startup(t.Context())
		if assert.NoError(err) {
			defer con.Shutdown(t.Context())
		}
	}
	assert.Equal(alpha.Plane(), beta.Plane())
}
