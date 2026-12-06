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
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
	natsserver "github.com/nats-io/nats-server/v2/server"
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

func TestConnector_DefaultPortOmitted(t *testing.T) {
	t.Parallel()
	exerciseDefaultPortOmitted(t, "default.port.omitted.connector")
}

func TestConnector_DefaultPortOmittedNATS(t *testing.T) {
	// No parallel - the transport is pointed at the test's own NATS server through the environment
	t.Chdir(t.TempDir())
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:   "127.0.0.1",
		Port:   -1,
		NoLog:  true,
		NoSigs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("NATS server did not become ready")
	}
	t.Setenv("MICROBUS_SHORT_CIRCUIT", "0")
	t.Setenv("MICROBUS_NATS", srv.ClientURL())
	t.Setenv("MICROBUS_NATS_USER", "")
	t.Setenv("MICROBUS_NATS_PASSWORD", "")
	t.Setenv("MICROBUS_NATS_TOKEN", "")
	t.Setenv("MICROBUS_NATS_USER_JWT", "")
	t.Setenv("MICROBUS_NATS_NKEY_SEED", "")
	exerciseDefaultPortOmitted(t, "nats.default.port.omitted.connector")
}

// exerciseDefaultPortOmitted checks the host and URL that a handler sees for a default and a non-default port.
func exerciseDefaultPortOmitted(t *testing.T, hostSuffix string) {
	assert := testarossa.For(t)
	ctx := t.Context()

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

	// With full X-Forwarded headers (proto + host + prefix)
	h := http.Header{}
	h.Set("X-Forwarded-Proto", "https")
	h.Set("X-Forwarded-Host", "www.example.com")
	h.Set("X-Forwarded-Prefix", "/app")
	ctx := frame.ContextWithFrameOf(t.Context(), h)

	// URL with scheme - remove scheme and prepend with base URL
	assert.Equal(
		"https://www.example.com/app/other.service/endpoint",
		con.ExternalizeURL(ctx, "https://other.service/endpoint"),
	)
	assert.Equal(
		"https://www.example.com/app/other.service/endpoint",
		con.ExternalizeURL(ctx, "http://other.service/endpoint"),
	)

	// URL starting with // - prepend with base URL
	assert.Equal(
		"https://www.example.com/app/other.service/path",
		con.ExternalizeURL(ctx, "//other.service/path"),
	)

	// URL starting with / - prepend with base URL and hostname
	assert.Equal(
		"https://www.example.com/app/my.service/some/resource",
		con.ExternalizeURL(ctx, "/some/resource"),
	)

	// Other URL - return as-is
	assert.Equal(
		"relative/path",
		con.ExternalizeURL(ctx, "relative/path"),
	)
	assert.Equal(
		"",
		con.ExternalizeURL(ctx, ""),
	)

	// Without X-Forwarded headers - base URL is empty, xf becomes "/"
	ctx2 := frame.ContextWithFrameOf(t.Context(), http.Header{})
	assert.Equal(
		"/other.service/endpoint",
		con.ExternalizeURL(ctx2, "https://other.service/endpoint"),
	)
	assert.Equal(
		"/other.service/endpoint",
		con.ExternalizeURL(ctx2, "//other.service/endpoint"),
	)
	assert.Equal(
		"/my.service/some/resource",
		con.ExternalizeURL(ctx2, "/some/resource"),
	)

	// Without prefix
	h2 := http.Header{}
	h2.Set("X-Forwarded-Proto", "http")
	h2.Set("X-Forwarded-Host", "proxy.local")
	ctx3 := frame.ContextWithFrameOf(t.Context(), h2)
	assert.Equal(
		"http://proxy.local/service.host/api",
		con.ExternalizeURL(ctx3, "https://service.host/api"),
	)
	assert.Equal(
		"http://proxy.local/service.host/api",
		con.ExternalizeURL(ctx3, "//service.host/api"),
	)
	assert.Equal(
		"http://proxy.local/my.service/api",
		con.ExternalizeURL(ctx3, "/api"),
	)

	// Host only, no proto
	h3 := http.Header{}
	h3.Set("X-Forwarded-Host", "proxy.local")
	h3.Set("X-Forwarded-Prefix", "/base")
	ctx4 := frame.ContextWithFrameOf(t.Context(), h3)
	assert.Equal(
		"//proxy.local/base/service.host/api",
		con.ExternalizeURL(ctx4, "https://service.host/api"),
	)
	assert.Equal(
		"//proxy.local/base/service.host/api",
		con.ExternalizeURL(ctx4, "//service.host/api"),
	)
	assert.Equal(
		"//proxy.local/base/my.service/api",
		con.ExternalizeURL(ctx4, "/api"),
	)

	// Prefix only, no host or proto
	h4 := http.Header{}
	h4.Set("X-Forwarded-Prefix", "/base")
	ctx5 := frame.ContextWithFrameOf(t.Context(), h4)
	assert.Equal(
		"/base/service.host/api",
		con.ExternalizeURL(ctx5, "https://service.host/api"),
	)
	assert.Equal(
		"/base/service.host/api",
		con.ExternalizeURL(ctx5, "//service.host/api"),
	)
	assert.Equal(
		"/base/my.service/api",
		con.ExternalizeURL(ctx5, "/api"),
	)
}
