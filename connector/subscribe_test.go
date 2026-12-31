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
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/microbus-io/boolexp"
	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/keystore"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestConnector_DirectorySubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	var count int
	var appendix string
	con := New("directory.subscription.connector")
	con.Subscribe("Directory",
		func(w http.ResponseWriter, r *http.Request) error {
			count++
			_, appendix, _ = strings.Cut(r.URL.Path, "/directory/")
			return nil
		},
		sub.At("GET", "directory/{appendix...}"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send messages to various locations under the directory
	_, err = con.GET(ctx, "https://directory.subscription.connector/directory/1.html")
	assert.NoError(err)
	assert.Equal("1.html", appendix)
	_, err = con.GET(ctx, "https://directory.subscription.connector/directory/2.html")
	assert.NoError(err)
	assert.Equal("2.html", appendix)
	_, err = con.GET(ctx, "https://directory.subscription.connector/directory/sub/3.html")
	assert.NoError(err)
	assert.Equal("sub/3.html", appendix)
	_, err = con.GET(ctx, "https://directory.subscription.connector/directory/")
	assert.NoError(err)
	assert.Equal("", appendix)

	assert.Equal(4, count)

	// The path of the directory should not be captured
	_, err = con.GET(ctx, "https://directory.subscription.connector/directory")
	assert.Error(err)
}

func TestConnector_HyphenInHostname(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice. Hyphens are valid in service identity hostnames, and underscores are not
	entered := false
	con := New("hyphen-in-host-name.connector")
	con.Subscribe("Path",
		func(w http.ResponseWriter, r *http.Request) error {
			entered = true
			return nil
		},
		sub.At("GET", "path"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	_, err = con.GET(ctx, "https://hyphen-in-host-name.connector/path")
	assert.NoError(err)
	assert.True(entered)
}

func TestConnector_PathArgumentsInSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	alphaCount := 0
	betaCount := 0
	rootCount := 0
	parentCount := 0
	detected := map[string]string{}
	con := New("path.arguments.in.subscription.connector")
	con.Subscribe("Alpha",
		func(w http.ResponseWriter, r *http.Request) error {
			alphaCount++
			parts := strings.Split(r.URL.Path, "/")
			detected[r.URL.Path] = parts[2]
			return nil
		},
		sub.At("GET", "/obj/{id}/alpha"),
		sub.Web(),
	)
	con.Subscribe("Beta",
		func(w http.ResponseWriter, r *http.Request) error {
			betaCount++
			parts := strings.Split(r.URL.Path, "/")
			detected[r.URL.Path] = parts[2]
			return nil
		},
		sub.At("GET", "/obj/{id}/beta"),
		sub.Web(),
	)
	con.Subscribe("ObjID",
		func(w http.ResponseWriter, r *http.Request) error {
			rootCount++
			parts := strings.Split(r.URL.Path, "/")
			detected[r.URL.Path] = parts[2]
			return nil
		},
		sub.At("GET", "/obj/{id}"),
		sub.Web(),
	)
	con.Subscribe("Obj",
		func(w http.ResponseWriter, r *http.Request) error {
			parentCount++
			detected[r.URL.Path] = ""
			return nil
		},
		sub.At("GET", "/obj"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send messages
	_, err = con.GET(ctx, "https://path.arguments.in.subscription.connector/obj/1234/alpha")
	assert.NoError(err)
	assert.Equal(1, alphaCount)
	_, err = con.GET(ctx, "https://path.arguments.in.subscription.connector/obj/2345/alpha")
	assert.NoError(err)
	assert.Equal(2, alphaCount)
	_, err = con.GET(ctx, "https://path.arguments.in.subscription.connector/obj/1111/beta")
	assert.NoError(err)
	assert.Equal(1, betaCount)
	_, err = con.GET(ctx, "https://path.arguments.in.subscription.connector/obj/2222/beta")
	assert.NoError(err)
	assert.Equal(2, betaCount)
	_, err = con.GET(ctx, "https://path.arguments.in.subscription.connector/obj/8000")
	assert.NoError(err)
	assert.Equal(1, rootCount)
	_, err = con.GET(ctx, "https://path.arguments.in.subscription.connector/obj")
	assert.NoError(err)
	assert.Equal(1, parentCount)

	assert.Len(detected, 6)
	assert.Equal("1234", detected["/obj/1234/alpha"])
	assert.Equal("2345", detected["/obj/2345/alpha"])
	assert.Equal("1111", detected["/obj/1111/beta"])
	assert.Equal("2222", detected["/obj/2222/beta"])
	assert.Equal("8000", detected["/obj/8000"])
	assert.Equal("", detected["/obj"])
}

func TestConnector_MixedAsteriskSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	detected := map[string]bool{}
	con := New("mixed.asterisk.subscription.connector")
	con.Subscribe("Gamma",
		func(w http.ResponseWriter, r *http.Request) error {
			detected[r.URL.Path] = true
			return nil
		},
		sub.At("GET", "/obj/x*x/gamma"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	_, err = con.GET(ctx, "https://mixed.asterisk.subscription.connector/obj/2222/gamma")
	assert.Error(err)
	_, err = con.GET(ctx, "https://mixed.asterisk.subscription.connector/obj/x2x/gamma")
	assert.Error(err)
	_, err = con.GET(ctx, "https://mixed.asterisk.subscription.connector/obj/x*x/gamma")
	assert.NoError(err)
}

func TestConnector_OverlappingGreedySubscriptions(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Two versions of a microservice have overlapping greedy routes in the default queue
	var broad, narrow atomic.Int32
	v1 := New("overlapping.greedy.subscriptions.connector")
	v1.Subscribe("Broad",
		func(w http.ResponseWriter, r *http.Request) error {
			broad.Add(1)
			return nil
		},
		sub.At("GET", "/{p...}"),
		sub.Web(),
	)
	v2 := New("overlapping.greedy.subscriptions.connector")
	v2.Subscribe("Narrow",
		func(w http.ResponseWriter, r *http.Request) error {
			narrow.Add(1)
			return nil
		},
		sub.At("GET", "/orders/{p...}"),
		sub.Web(),
	)
	for _, con := range []*Connector{v1, v2} {
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)
	}

	// Each request runs exactly one of the handlers
	n := 32
	for range n {
		_, err := v1.GET(ctx, "https://overlapping.greedy.subscriptions.connector/orders/1")
		assert.NoError(err)
	}
	time.Sleep(100 * time.Millisecond) // Let any duplicate delivery finish running
	assert.Equal(int32(n), broad.Load()+narrow.Load())

	// Only the broad route matches outside the narrow prefix
	broad.Store(0)
	narrow.Store(0)
	_, err := v1.GET(ctx, "https://overlapping.greedy.subscriptions.connector/customers/1")
	assert.NoError(err)
	assert.Expect(
		broad.Load(), int32(1),
		narrow.Load(), int32(0),
	)
}

func TestConnector_SubscribeOverlap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	noop := func(w http.ResponseWriter, r *http.Request) error {
		return nil
	}

	t.Run("any_queue", func(t *testing.T) {
		assert := testarossa.For(t)
		for name, opt := range map[string]sub.Option{"default": sub.DefaultQueue(), "named": sub.Queue("other"), "none": sub.NoQueue()} {
			con := New("any.queue.subscribe.overlap.connector")
			assert.NoError(con.Subscribe("Load", noop, sub.At("GET", "/orders/{id}"), sub.Web()))
			err := con.Subscribe("Search", noop, sub.At("GET", "/orders/search"), sub.Web(), opt)
			if assert.Error(err, name) {
				assert.Contains(err.Error(), "'Search' overlaps with that of 'Load'")
			}
			assert.NoError(con.Subscribe("Create", noop, sub.At("POST", "/orders/search"), sub.Web(), opt))
			assert.Len(con.Subscriptions(), 2)
			assert.Error(con.Startup(ctx))
		}
	})

	t.Run("wildcard_port", func(t *testing.T) {
		assert := testarossa.For(t)
		con := New("wildcard.port.subscribe.overlap.connector")
		assert.NoError(con.Subscribe("CatchAll", noop, sub.At("ANY", ":0/{path...}"), sub.Web()))
		err := con.Startup(ctx)
		if assert.Error(err) {
			assert.Contains(err.Error(), "overlaps with that of 'CatchAll'")
		}

		con = New("wildcard.port.subscribe.overlap.connector")
		assert.NoError(con.Subscribe("CatchAll", noop, sub.At("ANY", ":443/{path...}"), sub.Web()))
		assert.NoError(con.Subscribe("AnyPort", noop, sub.At("ANY", "//other.host:0/{path...}"), sub.Web()))
		assert.NoError(con.Startup(ctx))
		assert.NoError(con.Shutdown(ctx))
	})

	t.Run("renamed_host", func(t *testing.T) {
		assert := testarossa.For(t)
		con := New("before.subscribe.overlap.connector")
		assert.NoError(con.Subscribe("One", noop, sub.At("GET", "/x"), sub.Web()))
		assert.NoError(con.SetHostname("after.subscribe.overlap.connector"))
		assert.Error(con.Subscribe("Two", noop, sub.At("GET", "/x"), sub.Web()))
	})

	t.Run("renamed_host_onto_another", func(t *testing.T) {
		assert := testarossa.For(t)
		con := New("before.onto.subscribe.overlap.connector")
		assert.NoError(con.Subscribe("Relative", noop, sub.At("GET", "/x"), sub.Web()))
		assert.NoError(con.Subscribe("Absolute", noop, sub.At("GET", "//after.onto.subscribe.overlap.connector/x"), sub.Web()))
		err := con.SetHostname("after.onto.subscribe.overlap.connector")
		if assert.Error(err) {
			assert.Contains(err.Error(), "overlaps with that of")
		}
		assert.Error(con.Startup(ctx))
	})

	t.Run("while_running", func(t *testing.T) {
		assert := testarossa.For(t)
		con := New("while.running.subscribe.overlap.connector")
		assert.NoError(con.Startup(ctx))
		defer con.Shutdown(ctx)
		assert.NoError(con.Subscribe("One", noop, sub.At("GET", "/x"), sub.Web()))
		assert.Error(con.Subscribe("Two", noop, sub.At("GET", "/x"), sub.Web()))
		assert.NoError(con.Unsubscribe("One"))
		assert.NoError(con.Subscribe("Two", noop, sub.At("GET", "/x"), sub.Web()))
		_, err := con.GET(ctx, "https://while.running.subscribe.overlap.connector/x")
		assert.NoError(err)
	})
}

func TestConnector_ErrorAndPanic(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("error.and.panic.connector")
	con.Subscribe("UserErr",
		func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("bad input", http.StatusBadRequest)
		},
		sub.At("GET", "usererr"),
		sub.Web(),
	)
	con.Subscribe("Err",
		func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("it's bad")
		},
		sub.At("GET", "err"),
		sub.Web(),
	)
	con.Subscribe("Panic",
		func(w http.ResponseWriter, r *http.Request) error {
			panic("it's really bad")
		},
		sub.At("GET", "panic"),
		sub.Web(),
	)
	con.Subscribe("OsErr",
		func(w http.ResponseWriter, r *http.Request) error {
			err := errors.Trace(os.ErrNotExist)
			assert.True(errors.Is(err, os.ErrNotExist))
			return err
		},
		sub.At("GET", "oserr"),
		sub.Web(),
	)
	con.Subscribe("StillAlive",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "stillalive"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send messages
	_, err = con.GET(ctx, "https://error.and.panic.connector/usererr")
	assert.Error(err)
	assert.Equal("bad input", err.Error())
	assert.Equal(http.StatusBadRequest, errors.Convert(err).StatusCode)

	_, err = con.GET(ctx, "https://error.and.panic.connector/err")
	assert.Error(err)
	assert.Equal("it's bad", err.Error())
	assert.Equal(http.StatusInternalServerError, errors.Convert(err).StatusCode)

	_, err = con.GET(ctx, "https://error.and.panic.connector/panic")
	assert.Error(err)
	assert.Equal("it's really bad", err.Error())

	_, err = con.GET(ctx, "https://error.and.panic.connector/oserr")
	assert.Error(err)
	assert.Equal("file does not exist", err.Error())
	assert.False(errors.Is(err, os.ErrNotExist)) // Cannot reconstitute error type

	_, err = con.GET(ctx, "https://error.and.panic.connector/stillalive")
	assert.NoError(err)
}

func TestConnector_DifferentPlanes(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("different.planes.connector")
	alpha.SetPlane("alpha")
	alpha.Subscribe("ID",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("alpha"))
			return nil
		},
		sub.At("GET", "id"),
		sub.Web(),
	)

	beta := New("different.planes.connector")
	beta.SetPlane("beta")
	beta.Subscribe("ID",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("beta"))
			return nil
		},
		sub.At("GET", "id"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Alpha should never see beta
	for range 32 {
		response, err := alpha.GET(ctx, "https://different.planes.connector/id")
		if assert.NoError(err) {
			body, err := io.ReadAll(response.Body)
			if assert.NoError(err) {
				assert.Equal("alpha", string(body))
			}
		}
	}

	// Beta should never see alpha
	for range 32 {
		response, err := beta.GET(ctx, "https://different.planes.connector/id")
		if assert.NoError(err) {
			body, err := io.ReadAll(response.Body)
			if assert.NoError(err) {
				assert.Equal("beta", string(body))
			}
		}
	}
}

func TestConnector_SubscribeBeforeAndAfterStartup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	var beforeCalled, afterCalled bool
	con := New("subscribe.before.and.after.startup.connector")

	// Subscribe before beta is started
	con.Subscribe("Before",
		func(w http.ResponseWriter, r *http.Request) error {
			beforeCalled = true
			return nil
		},
		sub.At("GET", "before"),
		sub.Web(),
	)

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Subscribe after beta is started
	con.Subscribe("After",
		func(w http.ResponseWriter, r *http.Request) error {
			afterCalled = true
			return nil
		},
		sub.At("GET", "after"),
		sub.Web(),
	)

	// Send requests to both handlers
	_, err = con.GET(ctx, "https://subscribe.before.and.after.startup.connector/before")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://subscribe.before.and.after.startup.connector/after")
	assert.NoError(err)

	assert.True(beforeCalled)
	assert.True(afterCalled)
}

func TestConnector_Unsubscribe(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("unsubscribe.connector")

	// Subscribe
	con.Subscribe("Sub1",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "sub1"),
		sub.Web(),
	)
	unsub1 := func() error { return con.Unsubscribe("Sub1") }
	con.Subscribe("Sub2",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "sub2"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send requests
	_, err = con.GET(ctx, "https://unsubscribe.connector/sub1")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://unsubscribe.connector/sub2")
	assert.NoError(err)

	// Unsubscribe sub1
	err = unsub1()
	assert.NoError(err)

	// Send requests
	_, err = con.GET(ctx, "https://unsubscribe.connector/sub1")
	assert.Error(err)
	_, err = con.GET(ctx, "https://unsubscribe.connector/sub2")
	assert.NoError(err)

	// Deactivate all
	err = con.deactivateAutoSubs(ctx)
	assert.NoError(err)

	// Send requests
	_, err = con.GET(ctx, "https://unsubscribe.connector/sub1")
	assert.Error(err)
	_, err = con.GET(ctx, "https://unsubscribe.connector/sub2")
	assert.Error(err)
}

func TestConnector_AnotherHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.another.host.connector")
	alpha.Subscribe("Empty",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://alternative.host.connector/empty"),
		sub.Web(),
	)

	beta1 := New("beta.another.host.connector")
	beta1.Subscribe("Empty",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://alternative.host.connector/empty"),
		sub.Web(),
	)

	beta2 := New("beta.another.host.connector")
	beta2.Subscribe("Empty",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://alternative.host.connector/empty"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta1.Startup(ctx)
	assert.NoError(err)
	defer beta1.Shutdown(ctx)
	err = beta2.Startup(ctx)
	assert.NoError(err)
	defer beta2.Shutdown(ctx)

	// Send message
	responded := 0
	ch := alpha.Publish(ctx, pub.GET("https://alternative.host.connector/empty"), pub.Multicast())
	for i := range ch {
		_, err := i.Get()
		assert.NoError(err)
		responded++
	}
	// Even though the microservices subscribe to the same alternative host, their queues should be different
	assert.Equal(2, responded)
}

func TestConnector_DirectAddressing(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("direct.addressing.connector")
	con.Subscribe("Hello",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("Hello"))
			return nil
		},
		sub.At("GET", "/hello"),
		sub.Web(),
	)
	unsub := func() error { return con.Unsubscribe("Hello") }

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send messages
	_, err = con.GET(ctx, "https://direct.addressing.connector/hello")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://"+con.id+".direct.addressing.connector/hello")
	assert.NoError(err)

	err = unsub()
	assert.NoError(err)

	// Both subscriptions should be deactivated
	_, err = con.GET(ctx, "https://direct.addressing.connector/hello")
	assert.Error(err)
	_, err = con.GET(ctx, "https://"+con.id+".direct.addressing.connector/hello")
	assert.Error(err)
}

func TestConnector_SubPendingOps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	con := New("sub.pending.ops.connector")

	start := make(chan bool)
	hold := make(chan bool)
	end := make(chan bool)
	con.Subscribe("Op",
		func(w http.ResponseWriter, r *http.Request) error {
			start <- true
			hold <- true
			return nil
		},
		sub.At("GET", "/op"),
		sub.Web(),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	assert.Zero(con.lifetimeOps.Load())

	// First call
	go func() {
		con.GET(con.Lifetime(), "https://sub.pending.ops.connector/op")
		end <- true
	}()
	<-start
	assert.Equal(int32(1), con.lifetimeOps.Load())

	// Second call
	go func() {
		con.GET(con.Lifetime(), "https://sub.pending.ops.connector/op")
		end <- true
	}()
	<-start
	assert.Equal(int32(2), con.lifetimeOps.Load())

	// The handler goroutine's deferred c.lifetimeOps.Add(-1) runs after the response is
	// published on the transport, so under heavy parallel test load the caller's GET can
	// return (and unblock end) before the decrement is observed. Poll briefly.
	waitForPending := func(want int32) {
		deadline := time.Now().Add(2 * time.Second)
		for con.lifetimeOps.Load() != want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	<-hold
	<-end
	waitForPending(1)
	assert.Equal(int32(1), con.lifetimeOps.Load())
	<-hold
	<-end
	waitForPending(0)
	assert.Zero(con.lifetimeOps.Load())
}

func TestConnector_SubscriptionMethods(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	var get int
	var post int
	var star int
	con := New("subscription.methods.connector")
	con.Subscribe("SingleGet",
		func(w http.ResponseWriter, r *http.Request) error {
			get++
			return nil
		},
		sub.At("GET", "single"),
		sub.Web(),
	)
	con.Subscribe("SinglePost",
		func(w http.ResponseWriter, r *http.Request) error {
			post++
			return nil
		},
		sub.At("POST", "single"),
		sub.Web(),
	)
	con.Subscribe("Star",
		func(w http.ResponseWriter, r *http.Request) error {
			star++
			return nil
		},
		sub.At("ANY", "star"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send messages to various locations under the directory
	_, err = con.Request(ctx, pub.GET("https://subscription.methods.connector/single"))
	assert.NoError(err)
	assert.Equal(1, get)
	assert.Zero(post)

	_, err = con.Request(ctx, pub.POST("https://subscription.methods.connector/single"))
	assert.NoError(err)
	assert.Equal(1, get)
	assert.Equal(1, post)

	_, err = con.Request(ctx, pub.PATCH("https://subscription.methods.connector/single"))
	assert.Error(err)
	assert.Equal(http.StatusNotFound, errors.Convert(err).StatusCode)
	assert.Equal(1, get)
	assert.Equal(1, post)

	_, err = con.Request(ctx, pub.PATCH("https://subscription.methods.connector/star"))
	assert.NoError(err)
	assert.Equal(1, get)
	assert.Equal(1, post)
	assert.Equal(1, star)

	_, err = con.Request(ctx, pub.GET("https://subscription.methods.connector/star"))
	assert.NoError(err)
	assert.Equal(1, get)
	assert.Equal(1, post)
	assert.Equal(2, star)

	// A method that the bus does not carry is answered with an error, rather than left to time out
	for _, method := range []string{"FOO", "CONNECT"} {
		_, err = con.Request(ctx, pub.Method(method), pub.URL("https://subscription.methods.connector/star"))
		assert.Error(err)
		assert.Equal(http.StatusNotImplemented, errors.Convert(err).StatusCode)
		assert.Equal(2, star)
	}

	// The refusal of a fragmented request comes before its transfer is admitted
	con.maxFragmentSize = 128
	_, err = con.Request(ctx,
		pub.Method("FOO"),
		pub.URL("https://subscription.methods.connector/star"),
		pub.Body(bytes.Repeat([]byte("x"), 1024)),
	)
	assert.Error(err)
	assert.Equal(http.StatusNotImplemented, errors.Convert(err).StatusCode)
	assert.Equal(2, star)
	assert.Zero(con.requestDefrags.len())
}

func TestConnector_SubscriptionPorts(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	var p123 int
	var p234 int
	var star int
	con := New("subscription.ports.connector")
	con.Subscribe("Single123",
		func(w http.ResponseWriter, r *http.Request) error {
			p123++
			return nil
		},
		sub.At("GET", ":123/single"),
		sub.Web(),
	)
	con.Subscribe("Single234",
		func(w http.ResponseWriter, r *http.Request) error {
			p234++
			return nil
		},
		sub.At("GET", ":234/single"),
		sub.Web(),
	)
	con.Subscribe("Any",
		func(w http.ResponseWriter, r *http.Request) error {
			star++
			return nil
		},
		sub.At("GET", ":0/any"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send messages to various locations under the directory
	_, err = con.Request(ctx, pub.GET("https://subscription.ports.connector:123/single"))
	assert.NoError(err)
	assert.Equal(1, p123)
	assert.Zero(p234)

	_, err = con.Request(ctx, pub.GET("https://subscription.ports.connector:234/single"))
	assert.NoError(err)
	assert.Equal(1, p123)
	assert.Equal(1, p234)

	_, err = con.Request(ctx, pub.GET("https://subscription.ports.connector:999/single"))
	assert.Error(err)
	assert.Equal(http.StatusNotFound, errors.Convert(err).StatusCode)
	assert.Equal(1, p123)
	assert.Equal(1, p234)

	_, err = con.Request(ctx, pub.GET("https://subscription.ports.connector:999/any"))
	assert.NoError(err)
	assert.Equal(1, p123)
	assert.Equal(1, p234)
	assert.Equal(1, star)

	_, err = con.Request(ctx, pub.GET("https://subscription.ports.connector:10000/any"))
	assert.NoError(err)
	assert.Equal(1, p123)
	assert.Equal(1, p234)
	assert.Equal(2, star)
}

func TestConnector_FrameConsistency(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("frame.consistency.connector")
	con.Subscribe("Frame",
		func(w http.ResponseWriter, r *http.Request) error {
			f1 := frame.Of(r)
			f2 := frame.Of(r.Context())
			assert.Equal(&f1, &f2)
			f1.Set("ABC", "abc")
			assert.Equal(&f1, &f2)
			assert.Equal("abc", f2.Get("ABC"))
			f2.Set("ABC", "")
			assert.Equal(&f1, &f2)
			assert.Equal("", f1.Get("ABC"))
			return nil
		},
		sub.At("GET", "/frame"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send messages to various locations under the directory
	_, err = con.Request(ctx, pub.GET("https://frame.consistency.connector/frame"))
	assert.NoError(err)
}

// TestConnector_VerifiedSourceOverwrite verifies that the receiver-side
// connector overwrites the Microbus-From-Host header with the verified source
// from the subject's <from_host_flat> segment, regardless of any value the
// publisher set on the header. The receiver also exposes the verified source
// via VerifiedSource(ctx).
func TestConnector_VerifiedSourceOverwrite(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	var observedFromHost string
	receiver := New("receiver.verified.source.connector")
	receiver.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			observedFromHost = frame.Of(r).FromHost()
			return nil
		},
		sub.At("GET", "echo"),
		sub.Web(),
	)

	sender := New("sender.verified.source.connector")
	err := sender.Startup(ctx)
	assert.NoError(err)
	defer sender.Shutdown(ctx)
	err = receiver.Startup(ctx)
	assert.NoError(err)
	defer receiver.Shutdown(ctx)

	// Honest send - From-Host header is set by the framework to the sender's
	// hostname. Receiver should observe that same hostname.
	_, err = sender.Request(ctx, pub.GET("https://receiver.verified.source.connector/echo"))
	assert.NoError(err)
	assert.Equal("sender.verified.source.connector", observedFromHost)

	// Spoof attempt - set a bogus From-Host header on the outbound request.
	// In production this would also fail at the NATS PUB ACL boundary, but
	// even on the short-circuit transport (no NATS in tests) the receiver
	// must overwrite the header with the verified source from the subject,
	// which the sender's connector built from its own hostname.
	_, err = sender.Request(ctx,
		pub.GET("https://receiver.verified.source.connector/echo"),
		pub.Header(frame.HeaderFromHost, "attacker.local"),
	)
	assert.NoError(err)
	assert.Equal("sender.verified.source.connector", observedFromHost,
		"receiver must overwrite spoofed From-Host with verified source from the subject")
}

// TestConnector_SubscriptionTimeBudget verifies that sub.TimeBudget shortens
// the inbound handler's context deadline to min(caller budget, declared budget),
// never lengthens it, and is inert when not declared.
func TestConnector_SubscriptionTimeBudget(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	var declaredBudget, undeclaredBudget, callerBudget, longBudget time.Duration
	var declaredRemaining time.Duration

	con := New("time.budget.connector")
	con.Subscribe("Declared",
		func(w http.ResponseWriter, r *http.Request) error {
			declaredBudget = frame.Of(r).TimeBudget()
			if dl, ok := r.Context().Deadline(); ok {
				declaredRemaining = time.Until(dl)
			}
			return nil
		},
		sub.At("GET", "/declared"),
		sub.Web(),
		sub.TimeBudget(2*time.Second),
	)
	con.Subscribe("Undeclared",
		func(w http.ResponseWriter, r *http.Request) error {
			undeclaredBudget = frame.Of(r).TimeBudget()
			return nil
		},
		sub.At("GET", "/undeclared"),
		sub.Web(),
	)
	con.Subscribe("Caller",
		func(w http.ResponseWriter, r *http.Request) error {
			callerBudget = frame.Of(r).TimeBudget()
			return nil
		},
		sub.At("GET", "/caller"),
		sub.Web(),
		sub.TimeBudget(2*time.Second),
	)
	con.Subscribe("Long",
		func(w http.ResponseWriter, r *http.Request) error {
			longBudget = frame.Of(r).TimeBudget()
			return nil
		},
		sub.At("GET", "/long"),
		sub.Web(),
		sub.TimeBudget(40*time.Second),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// The caller sends what remains of its budget, a little less than it began with
	within := func(budget, expected time.Duration) bool {
		return budget <= expected && budget > expected-con.networkRoundtrip
	}

	// No caller budget: the connector default is clamped down to the
	// declared 2s, and the handler's context deadline reflects it.
	_, err = con.Request(ctx, pub.GET("https://time.budget.connector/declared"))
	assert.NoError(err)
	assert.Equal(2*time.Second, declaredBudget, "declared budget should clamp the connector default")
	assert.True(declaredRemaining > 0 && declaredRemaining <= 2*time.Second,
		"handler deadline should be within the declared budget, got %v", declaredRemaining)
	assert.True(declaredRemaining < con.defaultTimeBudget,
		"declared budget must shorten below the connector default %v, got %v", con.defaultTimeBudget, declaredRemaining)

	// No declared budget: the connector default stays in force, unclamped.
	_, err = con.Request(ctx, pub.GET("https://time.budget.connector/undeclared"))
	assert.NoError(err)
	assert.True(within(undeclaredBudget, con.defaultTimeBudget),
		"absent sub.TimeBudget leaves the default in force, got %v", undeclaredBudget)

	// Caller budget smaller than the declared budget wins (min semantics);
	// the declared budget never lengthens what the caller asked for.
	_, err = con.Request(ctx,
		pub.GET("https://time.budget.connector/caller"),
		pub.Timeout(800*time.Millisecond),
	)
	assert.NoError(err)
	assert.True(within(callerBudget, 800*time.Millisecond),
		"smaller caller budget must win over the declared budget, got %v", callerBudget)

	// Declared budget longer than the caller's cannot lengthen it -
	// sub.TimeBudget only ever shortens.
	_, err = con.Request(ctx,
		pub.GET("https://time.budget.connector/long"),
		pub.Timeout(10*time.Second),
	)
	assert.NoError(err)
	assert.True(within(longBudget, 10*time.Second),
		"a declared budget above the caller's must not lengthen it, got %v", longBudget)
}

// TestConnector_SubscriptionTimeBudgetReject verifies that when sub.TimeBudget
// shortens the budget below a network round-trip, the subscriber rejects the
// request by sending a 504 error response - so the caller fails fast - rather
// than acking and then silently dropping it, which strands the caller until its
// own (possibly much larger) pub.Timeout. Reproduces the foreman/timebudgetflow
// hang where a 50ms declared budget under a 100ms NATS round-trip wedged a worker
// for the full TimeBudget ceiling.
// Not parallel - asserts an upper bound on elapsed time.
func TestConnector_SubscriptionTimeBudgetReject(t *testing.T) {
	assert := testarossa.For(t)

	ctx := t.Context()

	handlerCalled := make(chan struct{}, 1)
	con := New("time.budget.reject.connector")
	con.Subscribe("Tight",
		func(w http.ResponseWriter, r *http.Request) error {
			select {
			case handlerCalled <- struct{}{}:
			default:
			}
			return nil
		},
		sub.At("GET", "/tight"),
		sub.Web(),
		sub.TimeBudget(50*time.Millisecond),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Force the declared 50ms budget below a network round-trip, deterministically
	// and independent of the transport, so handleRequest takes the reject path.
	con.networkRoundtrip = 100 * time.Millisecond

	// The caller's own timeout is generous; only the subscriber knows the declared
	// budget is too small. Pre-fix the caller blocked here until pub.Timeout fired.
	callerTimeout := 4 * time.Second
	start := time.Now()
	_, err = con.Request(ctx,
		pub.GET("https://time.budget.reject.connector/tight"),
		pub.Timeout(callerTimeout),
	)
	elapsed := time.Since(start)

	assert.Error(err)
	assert.Equal(http.StatusGatewayTimeout, errors.Convert(err).StatusCode)
	assert.Equal("", errors.FaultCode(err))
	assert.True(elapsed < 2*time.Second,
		"caller must fail fast on a rejected budget, not block until pub.Timeout (%v); took %v",
		callerTimeout, elapsed)
	handlerRan := false
	select {
	case <-handlerCalled:
		handlerRan = true
	default:
	}
	assert.False(handlerRan, "handler must not run when the budget is too small to dispatch")
}

// TestConnector_AckHeaders checks that an ack identifies its sender and the request, and says nothing about a
// connection, which a message on the bus does not have.
func TestConnector_AckHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("ack.headers.connector")
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(context.Background())

	// Take the acks in place of the sender of the request
	acks := make(chan *transport.Msg, 1)
	subject := subjectOfResponseSub(con.plane, "sender.connector", "id-sender")
	replies, err := con.transportConn.Subscribe(subject, func(msg *transport.Msg) {
		acks <- msg
	})
	if !assert.NoError(err) {
		return
	}
	defer replies.Unsubscribe()
	err = con.transportConn.WaitForSub(ctx)
	assert.NoError(err)

	for fragments, status := range map[int]int{1: http.StatusAccepted, 2: http.StatusContinue} {
		req, err := http.NewRequest("POST", "https://ack.headers.connector/", nil)
		if !assert.NoError(err) {
			return
		}
		f := frame.Of(req)
		f.SetFromHost("sender.connector")
		f.SetFromID("id-sender")
		f.SetMessageID("123456")
		f.SetFragment(1, fragments)
		err = con.ackRequest(&transport.Msg{Request: req}, &sub.Subscription{Name: "AckHeaders", Queue: "q"}, 0)
		if !assert.NoError(err) {
			return
		}
		select {
		case msg := <-acks:
			// In-process, the ack is handed over as it is, and over NATS it is serialized
			var buf bytes.Buffer
			buf.Write(msg.Data)
			res := msg.Response
			if res == nil {
				res, err = httpx.ReadResponse(msg.Data)
				if !assert.NoError(err) {
					return
				}
			} else {
				err = httpx.WriteResponse(&buf, res)
				assert.NoError(err)
			}
			f := frame.Of(res)
			assert.Expect(
				res.StatusCode, status,
				f.OpCode(), frame.OpCodeAck,
				f.FromHost(), con.Hostname(),
				f.FromID(), con.ID(),
				f.MessageID(), "123456",
				f.Queue(), "q",
			)
			assert.NotContains(buf.String(), "Connection")
		case <-time.After(4 * time.Second):
			t.Fatal("no ack")
		}
	}
}

// TestConnector_RequestMatchesSubject checks that a request whose method or URL is not that of the subject it arrived
// on is dropped with no ack, since the broker authorized the subject and the handler acts on the request.
func TestConnector_RequestMatchesSubject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	const host = "request.matches.subject.connector"
	handled := make(chan string, 100) // Ample, so that a failure does not block
	con := New(host)
	con.Subscribe("Item",
		func(w http.ResponseWriter, r *http.Request) error {
			handled <- r.Method + " " + r.PathValue("id")
			return nil
		},
		sub.At("ANY", ":0/items/{id}"),
		sub.Web(),
	)
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(context.Background())

	// Take the replies in place of the sender of the request
	replies := make(chan *transport.Msg, 100)
	subject := subjectOfResponseSub(con.plane, "sender.connector", "id-sender")
	repliesSub, err := con.transportConn.Subscribe(subject, func(msg *transport.Msg) {
		replies <- msg
	})
	if !assert.NoError(err) {
		return
	}
	defer repliesSub.Unsubscribe()
	err = con.transportConn.WaitForSub(ctx)
	assert.NoError(err)

	item, ok := con.subs.Load("Item")
	if !assert.True(ok) {
		return
	}
	for _, tc := range []struct {
		name      string
		slot      string
		method    string
		url       string
		fragments int
		handled   string
	}{
		{"same", "", "GET", "https://" + host + "/items/42", 1, "GET 42"},
		{"same_by_id", con.ID(), "GET", "https://" + host + "/items/42", 1, "GET 42"},
		{"same_by_locality", "loc-west", "GET", "https://loc-west.ext-data." + host + ":443/items/42", 1, "GET 42"},
		{"other_method", "", "DELETE", "https://" + host + "/items/42", 1, ""},
		{"other_argument", "", "GET", "https://" + host + "/items/43", 1, ""},
		{"other_path", "", "GET", "https://" + host + "/items/42/more", 1, ""},
		{"other_port", "", "GET", "https://" + host + ":444/items/42", 1, ""},
		{"trust_root_port", "", "GET", "https://" + host + ":666/items/42", 1, ""},
		{"other_host", "", "GET", "https://other.example/items/42", 1, ""},
		{"first_fragment", "", "GET", "https://" + host + "/items/43", 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := testarossa.For(t)

			req, err := http.NewRequest(tc.method, tc.url, http.NoBody)
			if !assert.NoError(err) {
				return
			}
			f := frame.Of(req)
			f.SetFromHost("sender.connector")
			f.SetFromID("id-sender")
			f.SetMessageID(tc.name)
			f.SetTimeBudget(8 * time.Second)
			f.SetFragment(1, tc.fragments)
			var buf bytes.Buffer
			err = req.WriteProxy(&buf)
			assert.NoError(err)
			con.onRequest(&transport.Msg{
				Subject: SubjectOfRequest(con.plane, "443", "sender.connector", host, tc.slot, "GET", "/items/42"),
				Data:    buf.Bytes(),
			}, item, item.Activation.Load())

			if tc.handled == "" {
				// A request that is taken is acked by the time onRequest returns, and over NATS the ack takes a moment
				select {
				case <-replies:
					t.Error("the request was answered")
				case <-handled:
					t.Error("the request was handled")
				case <-time.After(100 * time.Millisecond):
				}
				assert.Zero(con.requestDefrags.len())
				return
			}
			for range 2 { // The ack and the response
				select {
				case <-replies:
				case <-time.After(4 * time.Second):
					t.Fatal("no reply")
				}
			}
			assert.Equal(tc.handled, <-handled)
		})
	}
}

func BenchmarkConnection_AckRequest(b *testing.B) {
	assert := testarossa.For(b)
	ctx := context.Background()
	// Startup the microservices
	con := New("ack.request.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	req, _ := http.NewRequest("POST", "https://nowhere/", strings.NewReader(utils.RandomIdentifier(16*1024)))
	f := frame.Of(req)
	f.SetFromHost("someone")
	f.SetFromID("me")
	f.SetMessageID("123456")

	b.ResetTimer()
	for b.Loop() {
		con.ackRequest(&transport.Msg{
			Request: req,
		}, &sub.Subscription{}, 0)
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnection_AckRequest-10    	  908668	      4988 ns/op	     768 B/op	      10 allocs/op
}

func TestConnector_PathArguments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	var foo string
	var bar string
	con := New("path.arguments.connector")
	con.Subscribe("FooBar",
		func(w http.ResponseWriter, r *http.Request) error {
			parts := strings.Split(r.URL.Path, "/")
			foo = parts[2]
			bar = parts[4]
			return nil
		},
		sub.At("ANY", "/foo/{foo}/bar/{bar}"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Values provided in path should be delivered
	_, err = con.Request(ctx, pub.GET("https://path.arguments.connector/foo/FOO1/bar/BAR1"))
	if assert.NoError(err) {
		assert.Equal("FOO1", foo)
		assert.Equal("BAR1", bar)
	}
	_, err = con.Request(ctx, pub.GET("https://path.arguments.connector/foo/{foo}/bar/{bar}"))
	if assert.NoError(err) {
		assert.Equal("", foo)
		assert.Equal("", bar)
	}
	_, err = con.Request(ctx, pub.GET("https://path.arguments.connector/foo//bar/BAR2"))
	if assert.NoError(err) {
		assert.Equal("", foo)
		assert.Equal("BAR2", bar)
	}
}

func TestConnector_InvalidPathArguments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	for _, path := range []string{
		"/1/x{mmm}x", "/2/{}x", "/3/x{}", "/4/x{...}", "/}{", "/{/x",
	} {
		con := New("invalid.path.arguments.connector")
		con.Subscribe("Bad",
			func(w http.ResponseWriter, r *http.Request) error {
				return nil
			},
			sub.At("GET", path),
			sub.Web(),
		)
		err := con.Startup(ctx)
		if !assert.Error(err, "%", path) {
			con.Shutdown(ctx)
		}
	}
}

func TestConnector_SubscriptionLocality(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.subscription.locality.connector")
	alpha.SetLocality("az1.dc2.west.us")

	beta1 := New("beta.subscription.locality.connector")
	beta1.SetLocality("az2.dc2.west.us")

	beta2 := New("beta.subscription.locality.connector")
	beta2.SetLocality("az1.dc3.west.us")

	beta3 := New("beta.subscription.locality.connector")
	beta3.SetLocality("az1.dc2.east.us")

	beta4 := New("beta.subscription.locality.connector")
	beta4.SetLocality("az4.dc5.north.eu")

	beta5 := New("beta.subscription.locality.connector")
	beta5.SetLocality("az1.dc1.southwest.ap")

	beta6 := New("beta.subscription.locality.connector")
	beta6.SetLocality("az4.dc2.south.ap")

	// Startup the microservices
	for _, con := range []*Connector{alpha, beta1, beta2, beta3, beta4, beta5, beta6} {
		con.Subscribe("Ok",
			func(w http.ResponseWriter, r *http.Request) error {
				return nil
			},
			sub.At("GET", "ok"),
			sub.Web(),
		)
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)
	}

	// Requests should converge to beta1 that is in the same DC as alpha
	for repeat := 0; repeat < 16; repeat++ {
		beta1Found := false
		for sticky := 0; sticky < 16; {
			localityBefore, _ := alpha.localResponder.Load("https://beta.subscription.locality.connector/ok")
			res, err := alpha.GET(ctx, "https://beta.subscription.locality.connector/ok")
			if !assert.NoError(err) {
				break
			}
			localityAfter, _ := alpha.localResponder.Load("https://beta.subscription.locality.connector/ok")
			assert.True(len(localityAfter) >= len(localityBefore))

			if beta1Found {
				// Once beta1 was found, all future requests should go there
				assert.Equal(beta1.id, frame.Of(res).FromID())
				sticky++
			}
			beta1Found = frame.Of(res).FromID() == beta1.id
		}
		alpha.localResponder.Clear() // Reset
	}

	// Shutting down beta1, requests should converge to beta2 that is in the same region as alpha
	beta1.Shutdown(ctx)

	for repeat := 0; repeat < 16; repeat++ {
		beta2Found := false
		for sticky := 0; sticky < 16; {
			res, err := alpha.GET(ctx, "https://beta.subscription.locality.connector/ok")
			if !assert.NoError(err) {
				break
			}
			assert.NotEqual(beta1.id, frame.Of(res).FromID()) // beta1 was shut down
			if beta2Found {
				// Once beta2 was found, all future requests should go there
				assert.Equal(beta2.id, frame.Of(res).FromID())
				sticky++
			}
			beta2Found = frame.Of(res).FromID() == beta2.id
		}
		alpha.localResponder.Clear() // Reset
	}
}

func TestConnector_SubscriptionNoLocalityWithID(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.subscription.no.locality.with.id.connector")
	alpha.SetLocality("az1.dc2.west.us")

	beta := New("beta.subscription.no.locality.with.id.connector")
	beta.SetLocality("az1.dc2.west.us")
	beta.Subscribe("ByID",
		func(w http.ResponseWriter, r *http.Request) error {
			// When targeting a microservice by its ID, locality-aware optimization should not kick in
			assert.Equal(beta.id+".beta.subscription.no.locality.with.id.connector", r.Host)
			return nil
		},
		sub.At("GET", "byid"),
		sub.Web(),
	)
	first := true
	beta.Subscribe("ByHost",
		func(w http.ResponseWriter, r *http.Request) error {
			// When targeting by host, locality-aware optimization should kick in after the first request
			if first {
				assert.Equal("beta.subscription.no.locality.with.id.connector", r.Host)
				first = false
			} else {
				assert.Equal("loc-us-west-dc2-az1.beta.subscription.no.locality.with.id.connector", r.Host)
			}
			return nil
		},
		sub.At("GET", "byhost"),
		sub.Web(),
	)

	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	for repeat := 0; repeat < 16; repeat++ {
		_, err := alpha.GET(ctx, "https://"+beta.ID()+".beta.subscription.no.locality.with.id.connector/byid")
		if !assert.NoError(err) {
			break
		}
	}
	for repeat := 0; repeat < 16; repeat++ {
		_, err := alpha.GET(ctx, "https://beta.subscription.no.locality.with.id.connector/byhost")
		if !assert.NoError(err) {
			break
		}
	}
}

func TestConnector_Actor(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type JWK struct {
		KTY string `json:"kty"`
		CRV string `json:"crv"`
		X   string `json:"x"`
		KID string `json:"kid"`
	}

	// Generate a key pair for the mock token issuer
	pub25519, priv25519, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	hash := sha256.Sum256(pub25519)
	kid := base64.RawURLEncoding.EncodeToString(hash[:8])
	signToken := func(claims jwt.MapClaims) (string, error) {
		claims["iss"] = "https://access.token.core"
		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
		token.Header["kid"] = kid
		signed, err := token.SignedString(priv25519)
		if err != nil {
			return "", err
		}
		return signed, nil
	}

	// Create a mock token issuer that serves JWKS
	issuer := New("access.token.core")
	issuer.Subscribe("JWKS",
		func(w http.ResponseWriter, r *http.Request) error {
			jwks := struct {
				Keys []JWK `json:"keys"`
			}{}
			jwks.Keys = append(jwks.Keys, JWK{
				KTY: "OKP",
				CRV: "Ed25519",
				X:   base64.RawURLEncoding.EncodeToString(pub25519),
				KID: kid,
			})
			w.Header().Set("Content-Type", "application/json")
			return json.MarshalWrite(w, jwks)
		},
		sub.At("GET", ":888/jwks"),
		sub.Web(),
	)

	// Create the microservice under test
	entered := 0
	con := New("con.actor.connector")
	con.Subscribe("Student",
		func(w http.ResponseWriter, r *http.Request) error {
			entered++
			return nil
		},
		sub.At("GET", "student"),
		sub.Web(),
		sub.RequiredClaims(`iss=="https://access.token.core" && (roles->'student' || roles->'professor')`),
	)
	con.Subscribe("Professor",
		func(w http.ResponseWriter, r *http.Request) error {
			entered++
			return nil
		},
		sub.At("GET", "professor"),
		sub.Web(),
		sub.RequiredClaims(`iss=="https://access.token.core" && roles->'professor'`),
	)

	// Startup both connectors
	ctx := t.Context()
	err = issuer.Startup(ctx)
	assert.NoError(err)
	defer issuer.Shutdown(ctx)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Without a token
	_, err = con.GET(ctx, "https://con.actor.connector/student")
	assert.Error(err)
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	assert.Equal(0, entered)
	_, err = con.GET(ctx, "https://con.actor.connector/professor")
	assert.Error(err)
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	assert.Equal(0, entered)

	// Create token for wizard role
	harry, err := signToken(jwt.MapClaims{
		"sub":   "harry@hogwarts.edu",
		"roles": []string{"wizard", "student"},
	})
	assert.NoError(err)
	_, err = con.Request(ctx, pub.GET("https://con.actor.connector/student"), pub.Token(harry))
	assert.NoError(err)
	assert.Equal(1, entered)
	_, err = con.Request(ctx, pub.GET("https://con.actor.connector/professor"), pub.Token(harry))
	assert.Error(err)
	assert.Equal(http.StatusForbidden, errors.StatusCode(err))
	assert.Equal(1, entered)

	// Create token for professor role
	dumbledore, err := signToken(jwt.MapClaims{
		"sub":   "dumbledore@hogwarts.edu",
		"roles": []string{"wizard", "professor", "headmaster"},
	})
	assert.NoError(err)
	_, err = con.Request(ctx, pub.GET("https://con.actor.connector/student"), pub.Token(dumbledore))
	assert.NoError(err)
	assert.Equal(2, entered)
	_, err = con.Request(ctx, pub.GET("https://con.actor.connector/professor"), pub.Token(dumbledore))
	assert.NoError(err)
	assert.Equal(3, entered)
}

// TestConnector_ActorVerifiedWithoutRequiredClaims verifies that a present actor token is
// signature-verified even on an endpoint that declares no requiredClaims. A missing token is
// still allowed through (the endpoint is public), but a token that fails verification is
// rejected with 401 rather than reaching the handler with unverified claims.
func TestConnector_ActorVerifiedWithoutRequiredClaims(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type JWK struct {
		KTY string `json:"kty"`
		CRV string `json:"crv"`
		X   string `json:"x"`
		KID string `json:"kid"`
	}

	// Generate the issuer key pair and an unrelated attacker key pair
	pub25519, priv25519, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	_, attackerPriv, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	hash := sha256.Sum256(pub25519)
	kid := base64.RawURLEncoding.EncodeToString(hash[:8])
	signWith := func(key ed25519.PrivateKey, claims jwt.MapClaims) (string, error) {
		claims["iss"] = "https://access.token.core"
		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims)
		token.Header["kid"] = kid
		return token.SignedString(key)
	}

	// Mock token issuer serving JWKS for the issuer key only
	issuer := New("access.token.core")
	issuer.Subscribe("JWKS",
		func(w http.ResponseWriter, r *http.Request) error {
			jwks := struct {
				Keys []JWK `json:"keys"`
			}{}
			jwks.Keys = append(jwks.Keys, JWK{
				KTY: "OKP",
				CRV: "Ed25519",
				X:   base64.RawURLEncoding.EncodeToString(pub25519),
				KID: kid,
			})
			w.Header().Set("Content-Type", "application/json")
			return json.MarshalWrite(w, jwks)
		},
		sub.At("GET", ":888/jwks"),
		sub.Web(),
	)

	// Endpoint with no requiredClaims that reads the actor claims
	entered := 0
	sawAdmin := false
	con := New("con.actor.noclaims.connector")
	con.Subscribe("Open",
		func(w http.ResponseWriter, r *http.Request) error {
			entered++
			var actor struct {
				Roles []string `json:"roles"`
			}
			_, _ = frame.Of(r).ParseActor(&actor)
			sawAdmin = slices.Contains(actor.Roles, "admin")
			return nil
		},
		sub.At("GET", "open"),
		sub.Web(),
	)

	ctx := t.Context()
	err = issuer.Startup(ctx)
	assert.NoError(err)
	defer issuer.Shutdown(ctx)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// No token: the endpoint is public and serves the request
	_, err = con.GET(ctx, "https://con.actor.noclaims.connector/open")
	assert.NoError(err)
	assert.Equal(1, entered)
	assert.False(sawAdmin)

	// A properly signed token is verified and its claims are readable in the handler
	valid, err := signWith(priv25519, jwt.MapClaims{"sub": "root@example.com", "roles": []string{"admin"}})
	assert.NoError(err)
	_, err = con.Request(ctx, pub.GET("https://con.actor.noclaims.connector/open"), pub.Token(valid))
	assert.NoError(err)
	assert.Equal(2, entered)
	assert.True(sawAdmin)

	// A token signed by an attacker key (same kid) fails signature verification and is rejected,
	// even though the endpoint declares no requiredClaims
	forged, err := signWith(attackerPriv, jwt.MapClaims{"sub": "mallory@example.com", "roles": []string{"admin"}})
	assert.NoError(err)
	_, err = con.Request(ctx, pub.GET("https://con.actor.noclaims.connector/open"), pub.Token(forged))
	assert.Error(err)
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	assert.Equal(2, entered)
}

// TestConnector_WithdrawnActorKeyExpires verifies that a kid the issuer has rotated out of its JWKS stops being trusted
// at its max age, or for access.token.core, once the last token of a replica that shut down has expired.
func TestConnector_WithdrawnActorKeyExpires(t *testing.T) {
	t.Parallel()

	type JWK struct {
		KTY string `json:"kty"`
		CRV string `json:"crv"`
		X   string `json:"x"`
		KID string `json:"kid"`
	}

	kidOf := func(pub ed25519.PublicKey) string {
		hash := sha256.Sum256(pub)
		return base64.RawURLEncoding.EncodeToString(hash[:8])
	}

	for _, tc := range []struct {
		host    string
		trusted time.Duration
	}{
		{"bearer.token.core", time.Minute},
		{"access.token.core", time.Minute + keystore.MaxTokenLifetime},
	} {
		t.Run(tc.host, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx := t.Context()

			// Two key pairs: the issuer serves key1 first, then rotates to key2 only.
			pub1, _, err := ed25519.GenerateKey(rand.Reader)
			assert.NoError(err)
			pub2, _, err := ed25519.GenerateKey(rand.Reader)
			assert.NoError(err)
			kid1, kid2 := kidOf(pub1), kidOf(pub2)

			var mux sync.Mutex
			served, servedKid := pub1, kid1
			askedKid := ""
			issuer := New(tc.host)
			issuer.Subscribe("JWKS",
				func(w http.ResponseWriter, r *http.Request) error {
					mux.Lock()
					askedKid = r.URL.Query().Get("kid")
					jwks := struct {
						Keys          []JWK `json:"keys"`
						MaxAgeSeconds int   `json:"maxAgeSeconds"`
					}{
						Keys: []JWK{{
							KTY: "OKP",
							CRV: "Ed25519",
							X:   base64.RawURLEncoding.EncodeToString(served),
							KID: servedKid,
						}},
						MaxAgeSeconds: 60,
					}
					mux.Unlock()
					w.Header().Set("Content-Type", "application/json")
					return json.MarshalWrite(w, jwks)
				},
				sub.At("GET", ":888/jwks"),
				sub.Web(),
			)

			now := time.Now()
			clock := func() time.Time {
				mux.Lock()
				defer mux.Unlock()
				return now
			}
			advance := func(d time.Duration) {
				mux.Lock()
				now = now.Add(d)
				mux.Unlock()
			}
			con := New("con.jwks.rotation.connector")
			con.actorKeys = keystore.New(con.fetchActorKeys, con.Go, keystore.Clock(clock))

			err = issuer.Startup(ctx)
			assert.NoError(err)
			defer issuer.Shutdown(ctx)
			err = con.Startup(ctx)
			assert.NoError(err)
			defer con.Shutdown(ctx)

			// The first fetch caches key1
			_, err = con.actorKeys.Key(ctx, tc.host, kid1)
			assert.NoError(err, "key1 should be cached after the first fetch")

			// The issuer rotates key1 out, and a token with key2 triggers a fetch
			mux.Lock()
			served, servedKid = pub2, kid2
			mux.Unlock()
			advance(30 * time.Second)
			_, err = con.actorKeys.Key(ctx, tc.host, kid2)
			assert.NoError(err, "key2 should be cached after the rotation fetch")
			mux.Lock()
			assert.Equal(kid2, askedKid, "the fetch must name the key that is missing")
			mux.Unlock()

			// The response that omits key1 may only have missed it
			advance(tc.trusted - 30*time.Second - 1)
			_, err = con.actorKeys.Key(ctx, tc.host, kid1)
			assert.NoError(err, "key1 must stay trusted until it expires")
			advance(time.Second) // Also past a refresh that the lookup started
			_, err = con.actorKeys.Key(ctx, tc.host, kid1)
			assert.True(errors.Is(err, keystore.ErrUnknownKey), "key1 must expire")
		})
	}
}

// TestConnector_CompromisedActorKey verifies that a key that the issuer reports as compromised stops being trusted when the
// connector fetches another key.
func TestConnector_CompromisedActorKey(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	pub1, _, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)

	// The response reports key1 as compromised once key2 is asked for
	issuer := New("bearer.token.core")
	issuer.Subscribe("JWKS",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			x1, x2 := base64.RawURLEncoding.EncodeToString(pub1), base64.RawURLEncoding.EncodeToString(pub2)
			if r.URL.Query().Get("kid") == "key1" {
				fmt.Fprintf(w, `{"keys":[{"kid":"key1","x":"%s"}],"maxAgeSeconds":60}`, x1)
				return nil
			}
			fmt.Fprintf(w, `{"keys":[{"kid":"key1","x":"","compromised":true},{"kid":"key2","x":"%s"}],"maxAgeSeconds":60}`, x2)
			return nil
		},
		sub.At("GET", ":888/jwks"),
		sub.Web(),
	)
	con := New("con.compromised.actor.key.connector")
	err = issuer.Startup(ctx)
	assert.NoError(err)
	defer issuer.Shutdown(ctx)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	_, err = con.actorKeys.Key(ctx, "bearer.token.core", "key1")
	assert.NoError(err)
	_, err = con.actorKeys.Key(ctx, "bearer.token.core", "key2")
	assert.NoError(err)
	_, err = con.actorKeys.Key(ctx, "bearer.token.core", "key1")
	assert.True(errors.Is(err, keystore.ErrUnknownKey))
}

// TestConnector_ActorKeyFetchDuringShutdown verifies that an actor key that is not cached can still be fetched in
// OnShutdown, while the connector is shutting down.
func TestConnector_ActorKeyFetchDuringShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	pubKey, _, err := ed25519.GenerateKey(rand.Reader)
	if !assert.NoError(err) {
		return
	}
	hash := sha256.Sum256(pubKey)
	kid := base64.RawURLEncoding.EncodeToString(hash[:8])

	issuer := New("bearer.token.core")
	issuer.Subscribe("JWKS",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "application/json")
			return json.MarshalWrite(w, map[string]any{
				"keys": []map[string]any{{
					"kty": "OKP",
					"crv": "Ed25519",
					"x":   base64.RawURLEncoding.EncodeToString(pubKey),
					"kid": kid,
				}},
				"maxAgeSeconds": 60,
			})
		},
		sub.At("GET", ":888/jwks"),
		sub.Web(),
	)
	var fetchErr error
	con := New("actor.key.fetch.during.shutdown.connector")
	con.SetOnShutdown(func(ctx context.Context) error {
		_, fetchErr = con.actorKeys.Key(ctx, "bearer.token.core", kid)
		return nil
	})

	err = issuer.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer issuer.Shutdown(ctx)
	err = con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	err = con.Shutdown(ctx)
	assert.NoError(err)
	assert.NoError(fetchErr)
}

// TestConnector_ActorKeyWaitUndeliveredByShutdown verifies that a request whose actor key is still being fetched when
// its microservice shuts down is answered as undelivered, not as a token that failed to verify.
func TestConnector_ActorKeyWaitUndeliveredByShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	_, priv25519, err := ed25519.GenerateKey(rand.Reader)
	if !assert.NoError(err) {
		return
	}
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{"iss": "https://access.token.core", "sub": "alice"})
	token.Header["kid"] = "unknown"
	signed, err := token.SignedString(priv25519)
	if !assert.NoError(err) {
		return
	}

	// The issuer holds the fetch of its keys until the test ends
	fetching := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	issuer := New("access.token.core")
	issuer.Subscribe("JWKS",
		func(w http.ResponseWriter, r *http.Request) error {
			select {
			case fetching <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return errors.New("held", http.StatusServiceUnavailable)
		},
		sub.At("GET", ":888/jwks"),
		sub.Web(),
	)
	con := New("actor.key.wait.undelivered.connector")
	con.Subscribe("Who",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "who"),
		sub.Web(),
	)
	client := New("client.actor.key.wait.undelivered.connector")
	for _, c := range []*Connector{issuer, con, client} {
		err = c.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer c.Shutdown(ctx)
	}

	done := make(chan error, 1)
	go func() {
		_, err := client.Request(ctx, pub.GET("https://actor.key.wait.undelivered.connector/who"), pub.Token(signed))
		done <- err
	}()
	select {
	case <-fetching:
	case <-time.After(8 * time.Second):
		t.Fatal("the key was not fetched")
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	con.Shutdown(shutdownCtx)
	select {
	case err = <-done:
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		assert.Equal("undelivered", errors.FaultCode(err))
	case <-time.After(8 * time.Second):
		t.Fatal("the caller did not hear of the shutdown")
	}
}

// TestConnector_ActorPinnedIssuer verifies that the JWKS-pinning gate rejects tokens
// whose iss claim points at a hostname that is not on the framework's pinned-issuer list,
// even when the token would otherwise be syntactically valid and signed correctly. The
// rejection must happen before any JWKS fetch is attempted, so an attacker that stands
// up a fake JWKS endpoint at their hostname cannot influence verification.
func TestConnector_ActorPinnedIssuer(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	type JWK struct {
		KTY string `json:"kty"`
		CRV string `json:"crv"`
		X   string `json:"x"`
		KID string `json:"kid"`
	}

	pub25519, priv25519, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	hash := sha256.Sum256(pub25519)
	kid := base64.RawURLEncoding.EncodeToString(hash[:8])

	// Stand up an attacker-controlled "issuer" at a hostname that is NOT pinned. The
	// attacker serves a JWKS at :888/jwks like a legitimate issuer would. If the
	// verifier ever fetched JWKS from this hostname, the forged token would verify.
	jwksFetched := false
	attacker := New("attacker.local")
	attacker.Subscribe("JWKS",
		func(w http.ResponseWriter, r *http.Request) error {
			jwksFetched = true
			jwks := struct {
				Keys []JWK `json:"keys"`
			}{}
			jwks.Keys = append(jwks.Keys, JWK{
				KTY: "OKP",
				CRV: "Ed25519",
				X:   base64.RawURLEncoding.EncodeToString(pub25519),
				KID: kid,
			})
			w.Header().Set("Content-Type", "application/json")
			return json.MarshalWrite(w, jwks)
		},
		sub.At("GET", ":888/jwks"),
		sub.Web(),
	)

	// Service under test gates an endpoint behind a roles claim. With pinning, no token
	// signed by the attacker can satisfy this gate regardless of the claims it carries.
	entered := 0
	con := New("con.pinned.issuer.connector")
	con.Subscribe("Admin",
		func(w http.ResponseWriter, r *http.Request) error {
			entered++
			return nil
		},
		sub.At("GET", "admin"),
		sub.Web(),
		sub.RequiredClaims(`roles->'admin'`),
	)

	ctx := t.Context()
	err = attacker.Startup(ctx)
	assert.NoError(err)
	defer attacker.Shutdown(ctx)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Forge a token claiming iss=attacker.local with an admin role. The signature is
	// valid against the attacker's published JWKS, so a naive verifier that follows
	// iss would accept it. The pinned verifier must reject it.
	forgedClaims := jwt.MapClaims{
		"iss":   "https://attacker.local",
		"sub":   "evil@attacker.local",
		"roles": []string{"admin"},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, forgedClaims)
	token.Header["kid"] = kid
	forgedToken, err := token.SignedString(priv25519)
	assert.NoError(err)

	_, err = con.Request(ctx, pub.GET("https://con.pinned.issuer.connector/admin"), pub.Token(forgedToken))
	assert.Error(err)
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	assert.Equal(0, entered)
	assert.False(jwksFetched, "verifier must not fetch JWKS from a non-pinned issuer hostname")

	// A token claiming iss=https://access.token.core (a pinned hostname) but signed by
	// the attacker's key is also rejected - the iss check passes, but the verifier
	// fetches JWKS from the real access.token.core (which has no JWKS subscription in
	// this test) and the signature verification fails.
	wrongIssuerClaims := jwt.MapClaims{
		"iss":   "https://access.token.core",
		"sub":   "evil@attacker.local",
		"roles": []string{"admin"},
	}
	token2 := jwt.NewWithClaims(jwt.SigningMethodEdDSA, wrongIssuerClaims)
	token2.Header["kid"] = kid
	mismatchedToken, err := token2.SignedString(priv25519)
	assert.NoError(err)

	_, err = con.Request(ctx, pub.GET("https://con.pinned.issuer.connector/admin"), pub.Token(mismatchedToken))
	assert.Error(err)
	assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
	assert.Equal(0, entered)
}

func TestConnector_SubscribeDefaults(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("subscribe.defaults.connector")
	noopHandler := func(w http.ResponseWriter, r *http.Request) error { return nil }

	cases := []struct {
		name    string
		feature sub.Option
		port    string
		route   string
	}{
		{"FunctionEndpoint", sub.Function(struct{}{}, struct{}{}), "443", "/function-endpoint"},
		{"WebEndpoint", sub.Web(), "443", "/web-endpoint"},
		{"InboundEventEndpoint", sub.InboundEvent(struct{}{}, struct{}{}), "417", "/inbound-event-endpoint"},
		{"TaskEndpoint", sub.Task(struct{}{}, struct{}{}), "428", "/task-endpoint"},
		{"WorkflowEndpoint", sub.Workflow(struct{}{}, struct{}{}), "428", "/workflow-endpoint"},
	}
	for _, tc := range cases {
		err := con.Subscribe(tc.name, noopHandler, tc.feature)
		assert.NoError(err)
	}

	stored := con.subs.Snapshot()
	for _, tc := range cases {
		s, ok := stored[tc.name]
		if !assert.True(ok) {
			continue
		}
		assert.Equal(tc.name, s.Name)
		assert.Equal("ANY", s.Method)
		assert.Equal(tc.port, s.Port)
		assert.Equal(tc.route, s.Path)
		assert.Equal("subscribe.defaults.connector", s.Host)
		assert.Equal(sub.DefaultQueueName, s.Queue)
	}
}

func TestConnector_SubscribeOverrides(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("subscribe.overrides.connector")
	noopHandler := func(w http.ResponseWriter, r *http.Request) error { return nil }

	err := con.Subscribe("MyEndpoint", noopHandler,
		sub.At("POST", ":1080/custom-route"),
		sub.Description("does X"),
		sub.Function(struct{}{}, struct{}{}),
		sub.NoQueue(),
	)
	assert.NoError(err)

	s, ok := con.subs.Load("MyEndpoint")
	if !assert.True(ok) {
		return
	}
	assert.Equal("MyEndpoint", s.Name)
	assert.Equal("POST", s.Method)
	assert.Equal("1080", s.Port)
	assert.Equal("/custom-route", s.Path)
	assert.Equal("does X", s.Description)
	assert.Equal(sub.TypeFunction, s.Type)
	assert.Equal("", s.Queue)
}

func TestConnector_FanOutSharesBodyBytes(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	v := env.Get("MICROBUS_SHORT_CIRCUIT")
	if v == "0" || strings.EqualFold(v, "false") {
		t.Skip("fan-out shares bytes only over the short-circuit")
	}

	type In struct {
		Data string `json:"data"`
		Q    int    `json:"q"`
	}
	data := strings.Repeat("0123456789", 1000)
	payload, err := json.Marshal(In{Data: data})
	if !assert.NoError(err) {
		return
	}

	// Both recipients decode their input the way a functional endpoint does
	type received struct {
		in   In
		body []byte
		err  error
	}
	results := make(chan received, 2)
	handler := func(w http.ResponseWriter, r *http.Request) error {
		var rcv received
		br, ok := r.Body.(*httpx.BodyReader)
		if ok {
			rcv.body = br.Bytes()
		}
		rcv.err = httpx.ReadInputPayload(r, "/fan-out", &rcv.in)
		results <- rcv
		return nil
	}
	client := New("fan.out.body.client.connector")
	cons := []*Connector{client}
	for range 2 {
		con := New("fan.out.body.connector")
		con.Subscribe("FanOut", handler, sub.At("POST", "fan-out"), sub.Web(), sub.NoQueue())
		cons = append(cons, con)
	}
	for _, con := range cons {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	// A unicast tries the short-circuit first, which serializes the request once for both recipients
	_, err = client.Request(ctx,
		pub.POST("https://fan.out.body.connector/fan-out?q=7"),
		pub.ContentType("application/json"),
		pub.Body(payload),
	)
	assert.NoError(err)
	var bodies [][]byte
	for range 2 {
		select {
		case rcv := <-results:
			if assert.NoError(rcv.err) {
				assert.Equal(In{Data: data, Q: 7}, rcv.in)
			}
			assert.Equal(payload, rcv.body)
			bodies = append(bodies, rcv.body)
		case <-time.After(5 * time.Second):
			assert.True(false, "recipient did not receive the request")
		}
	}
	// Both recipients read one backing array, so a write by either would race with the other's reads
	if assert.Len(bodies, 2) && assert.True(len(bodies[0]) > 0 && len(bodies[1]) > 0) {
		assert.True(&bodies[0][0] == &bodies[1][0])
	}
}

func TestConnector_SubscribeInvalidName(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("subscribe.invalid.name.connector")
	noopHandler := func(w http.ResponseWriter, r *http.Request) error { return nil }

	for _, bad := range []string{"", "lower", "_Underscore", "Has-Hyphen", "Has Space", "9StartsWithDigit"} {
		err := con.Subscribe(bad, noopHandler, sub.Web())
		assert.Error(err)
	}

	// Anon_<random> from legacy Subscribe must not collide with valid Listen names because
	// the underscore makes it not match IsUpperCaseIdentifier.
	err := con.Subscribe("Anon_X", noopHandler, sub.Web())
	assert.Error(err)
}

func TestConnector_SubscribeDuplicateName(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("subscribe.duplicate.connector")
	noopHandler := func(w http.ResponseWriter, r *http.Request) error { return nil }

	err := con.Subscribe("MyEndpoint", noopHandler, sub.Web())
	assert.NoError(err)

	err = con.Subscribe("MyEndpoint", noopHandler, sub.Web())
	assert.Error(err)
}

func TestConnector_SubscribeFeatureCount(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("subscribe.feature.count.connector")
	noopHandler := func(w http.ResponseWriter, r *http.Request) error { return nil }

	// Zero feature options.
	err := con.Subscribe("NoFeature", noopHandler)
	assert.Error(err)

	// Two feature options.
	err = con.Subscribe("TwoFeatures", noopHandler, sub.Web(), sub.Function(struct{}{}, struct{}{}))
	assert.Error(err)
}

func TestConnector_SubscribeNilHandler(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("subscribe.nil.handler.connector")
	err := con.Subscribe("MyEndpoint", nil, sub.Web())
	assert.Error(err)
}

func TestConnector_UnsubscribeUnknown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("unsubscribe.unknown.connector")
	err := con.Unsubscribe("DoesNotExist")
	assert.Error(err)
}

func TestConnector_SubscribeUnsubscribeRoundtrip(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	count := 0
	con := New("subscribe.roundtrip.connector")
	err := con.Subscribe("Greet",
		func(w http.ResponseWriter, r *http.Request) error {
			count++
			return nil
		},
		sub.Web(),
	)
	assert.NoError(err)

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	_, err = con.GET(ctx, "https://subscribe.roundtrip.connector/greet")
	assert.NoError(err)
	assert.Equal(1, count)

	err = con.Unsubscribe("Greet")
	assert.NoError(err)

	_, err = con.GET(ctx, "https://subscribe.roundtrip.connector/greet")
	assert.Error(err)
}

func TestConnector_ManualSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	calls := 0
	con := New("manual.subscription.connector")
	err := con.Subscribe("ManualEndpoint",
		func(w http.ResponseWriter, r *http.Request) error {
			calls++
			return nil
		},
		sub.At("GET", "manual-endpoint"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Before ActivateSubscription, callers get a 404 undelivered because the sub
	// is registered but not on the bus.
	_, err = con.GET(ctx, "https://manual.subscription.connector/manual-endpoint")
	assert.Error(err)
	assert.Equal(0, calls)

	// Activate and verify traffic now reaches the handler.
	err = con.ActivateSubscription("ManualEndpoint")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://manual.subscription.connector/manual-endpoint")
	assert.NoError(err)
	assert.Equal(1, calls)

	// Second call on the same sub is a no-op.
	err = con.ActivateSubscription("ManualEndpoint")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://manual.subscription.connector/manual-endpoint")
	assert.NoError(err)
	assert.Equal(2, calls)
}

func TestConnector_ManualSubscription_RegisteredPostStartup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	calls := 0
	con := New("manual.subscription.post.startup.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Register a manual sub after startup; it should NOT activate immediately.
	err = con.Subscribe("LateManual",
		func(w http.ResponseWriter, r *http.Request) error {
			calls++
			return nil
		},
		sub.At("GET", "late-manual"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)

	_, err = con.GET(ctx, "https://manual.subscription.post.startup.connector/late-manual")
	assert.Error(err)
	assert.Equal(0, calls)

	err = con.ActivateSubscription("LateManual")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://manual.subscription.post.startup.connector/late-manual")
	assert.NoError(err)
	assert.Equal(1, calls)
}

func TestConnector_ActivateAutomaticSubscriptionsInOnStartup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("activate.subscriptions.on.startup.connector")
	err := con.Subscribe("Auto",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "auto"),
		sub.Web(),
	)
	assert.NoError(err)
	err = con.Subscribe("Manual",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "manual"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	con.SetOnStartup(func(ctx context.Context) error {
		// Not live yet
		_, err := con.GET(ctx, "https://activate.subscriptions.on.startup.connector/auto")
		assert.Error(err)

		err = con.ActivateAutomaticSubscriptions()
		if !assert.NoError(err) {
			return err
		}
		err = con.ActivateAutomaticSubscriptions()
		assert.NoError(err)

		// Live from here on, with the control subscriptions
		_, err = con.GET(ctx, "https://activate.subscriptions.on.startup.connector/auto")
		assert.NoError(err)
		_, err = con.GET(ctx, "https://activate.subscriptions.on.startup.connector:888/ping")
		assert.NoError(err)
		_, err = con.GET(ctx, "https://activate.subscriptions.on.startup.connector/manual")
		assert.Error(err)

		// A subscription registered once live activates at once
		err = con.Subscribe("Late",
			func(w http.ResponseWriter, r *http.Request) error {
				return nil
			},
			sub.At("GET", "late"),
			sub.Web(),
		)
		assert.NoError(err)
		_, err = con.GET(ctx, "https://activate.subscriptions.on.startup.connector/late")
		assert.NoError(err)
		return nil
	})

	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	_, err = con.GET(ctx, "https://activate.subscriptions.on.startup.connector/auto")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://activate.subscriptions.on.startup.connector/late")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://activate.subscriptions.on.startup.connector/manual")
	assert.Error(err)
}

func TestConnector_ActivateAutomaticSubscriptions_NotStarted(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("activate.subscriptions.not.started.connector")
	err := con.ActivateAutomaticSubscriptions()
	assert.Error(err)
	err = con.ActivateSubscription()
	assert.Error(err)
}

func TestConnector_ActivateSubscription_Variadic(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()
	con := New("activate.variadic.connector")
	for _, name := range []string{"A", "B", "C"} {
		err := con.Subscribe(name,
			func(w http.ResponseWriter, r *http.Request) error { return nil },
			sub.At("GET", strings.ToLower(name)),
			sub.Web(),
			sub.Manual(),
		)
		assert.NoError(err)
	}
	con.SetOnStartup(func(ctx context.Context) error {
		// Activating while starting up makes the subscription reachable at once
		err := con.ActivateSubscription("A")
		if !assert.NoError(err) {
			return err
		}
		_, err = con.GET(ctx, "https://activate.variadic.connector/a")
		assert.NoError(err)
		return nil
	})
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// No names activate nothing
	err = con.ActivateSubscription()
	assert.NoError(err)
	_, err = con.GET(ctx, "https://activate.variadic.connector/b")
	assert.Error(err)

	// An unknown name activates none of the others
	err = con.ActivateSubscription("B", "NoSuchSub")
	assert.Error(err)
	_, err = con.GET(ctx, "https://activate.variadic.connector/b")
	assert.Error(err)

	// Active subscriptions and repeated names are skipped
	err = con.ActivateSubscription("A", "B", "C", "B")
	assert.NoError(err)
	for _, path := range []string{"a", "b", "c"} {
		_, err = con.GET(ctx, "https://activate.variadic.connector/"+path)
		assert.NoError(err)
	}
}

func TestConnector_DeactivateSubscriptionDrains(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	entered := make(chan bool, 1)
	release := make(chan bool)
	con := New("deactivate.drains.connector")
	err := con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- true
			<-release
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	err = con.ActivateSubscription("Slow")
	assert.NoError(err)
	called := make(chan error, 1)
	go func() {
		_, err := con.GET(ctx, "https://deactivate.drains.connector/slow")
		called <- err
	}()
	<-entered

	// The request is still in flight when the context ends
	shortCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	err = con.DeactivateSubscription(shortCtx)
	assert.NoError(err)
	err = con.DeactivateSubscription(shortCtx, "Slow")
	cancel()
	if assert.Error(err) {
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	}
	_, err = con.GET(ctx, "https://deactivate.drains.connector/slow")
	assert.Error(err)

	// The drain waits for the request in flight to complete
	drained := make(chan error, 1)
	go func() {
		drained <- con.DeactivateSubscription(ctx, "Slow")
	}()
	select {
	case <-drained:
		assert.True(false, "drained while the request is in flight")
	case <-time.After(100 * time.Millisecond):
	}
	release <- true
	assert.NoError(<-called)
	assert.NoError(<-drained)

	// An unknown name deactivates none of the others
	err = con.ActivateSubscription("Slow")
	assert.NoError(err)
	err = con.DeactivateSubscription(ctx, "Slow", "NoSuchSub")
	assert.Error(err)
	go func() {
		_, err := con.GET(ctx, "https://deactivate.drains.connector/slow")
		called <- err
	}()
	<-entered
	release <- true
	assert.NoError(<-called)
}

// TestConnector_ReactivationDuringDeactivation pins that DeactivateSubscription reports that a subscription was
// activated again while it drained, rather than have its caller release what the new requests use.
func TestConnector_ReactivationDuringDeactivation(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	entered := make(chan bool, 1)
	release := make(chan bool)
	con := New("reactivation.during.deactivation.connector")
	err := con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- true
			<-release
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	err = con.ActivateSubscription("Slow")
	assert.NoError(err)
	called := make(chan error, 1)
	go func() {
		_, err := con.GET(ctx, "https://reactivation.during.deactivation.connector/slow")
		called <- err
	}()
	<-entered

	deactivated := make(chan error, 1)
	go func() {
		deactivated <- con.DeactivateSubscription(ctx, "Slow")
	}()
	for len(con.subs.Values()) > 0 { // Until the subscription is off
		s, _ := con.subs.Load("Slow")
		if s.Activation.Load() == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	err = con.ActivateSubscription("Slow")
	assert.NoError(err)

	// The deactivation ends although the first request is still in flight
	select {
	case err = <-deactivated:
		if assert.Error(err) {
			assert.Equal(http.StatusConflict, errors.StatusCode(err))
		}
	case <-time.After(5 * time.Second):
		assert.True(false, "still deactivating")
	}
	close(release)
	assert.NoError(<-called)
}

// TestConnector_HandlerOutOfTime pins that a handler that returns because its time budget ran out answers with a 504,
// unless it chose a status.
func TestConnector_HandlerOutOfTime(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("handler.out.of.time.connector")
	for name, handler := range map[string]HTTPHandler{
		"plain": func(w http.ResponseWriter, r *http.Request) error {
			<-r.Context().Done()
			return r.Context().Err()
		},
		"wrapped": func(w http.ResponseWriter, r *http.Request) error {
			<-r.Context().Done()
			return errors.New("querying", r.Context().Err())
		},
		"status": func(w http.ResponseWriter, r *http.Request) error {
			<-r.Context().Done()
			return errors.New("querying", r.Context().Err(), http.StatusBadGateway)
		},
		"other": func(w http.ResponseWriter, r *http.Request) error {
			<-r.Context().Done()
			return errors.New("oops")
		},
		"early": func(w http.ResponseWriter, r *http.Request) error {
			return context.DeadlineExceeded // Of a shorter deadline of its own
		},
	} {
		err := con.Subscribe("H"+name, handler, sub.At("GET", name), sub.Web(), sub.TimeBudget(300*time.Millisecond))
		assert.NoError(err)
	}
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	for _, tc := range []struct {
		name  string
		code  int
		fault string
	}{
		{"plain", http.StatusGatewayTimeout, ""},
		{"wrapped", http.StatusGatewayTimeout, ""},
		{"status", http.StatusBadGateway, ""},
		{"other", http.StatusInternalServerError, ""},
		{"early", http.StatusInternalServerError, ""},
	} {
		_, err = con.GET(ctx, "https://handler.out.of.time.connector/"+tc.name)
		if assert.Error(err, tc.name) {
			assert.Equal(tc.code, errors.StatusCode(err), tc.name)
			assert.Equal(tc.fault, errors.FaultCode(err), tc.name)
		}
	}
}

// TestConnector_ErrorPropertyNotEncodable pins that an error with a property that JSON cannot hold reaches the caller
// without it, rather than leave the caller to wait out its time budget.
func TestConnector_ErrorPropertyNotEncodable(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("error.property.not.encodable.connector")
	err := con.Subscribe("Fail",
		func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("bad ratio", "ratio", math.NaN(), "fn", func() {}, "count", 3, http.StatusBadRequest, "[my_fault]")
		},
		sub.At("GET", "fail"),
		sub.Web(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	_, err = con.Request(ctx, pub.GET("https://error.property.not.encodable.connector/fail"), pub.Timeout(5*time.Second))
	if assert.Error(err) {
		assert.Expect(
			err.Error(), "bad ratio",
			errors.StatusCode(err), http.StatusBadRequest,
			errors.FaultCode(err), "my_fault",
			errors.Convert(err).Properties["count"], float64(3),
			errors.Convert(err).Properties["ratio"], nil,
		)
	}
}

// TestConnector_SharedErrorNotModified pins that the connector does not write into an error that handlers share. The
// race detector catches it if it does.
func TestConnector_SharedErrorNotModified(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	shared := errors.New("shared", http.StatusNotFound)
	con := New("shared.error.not.modified.connector")
	err := con.Subscribe("Fail",
		func(w http.ResponseWriter, r *http.Request) error {
			return shared
		},
		sub.At("GET", "fail"),
		sub.Web(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			_, err := con.GET(ctx, "https://shared.error.not.modified.connector/fail")
			assert.Equal(http.StatusNotFound, errors.StatusCode(err))
		})
	}
	wg.Wait()
}

// TestConnector_DeactivationDuringShutdownLeavesTime pins that DeactivateSubscription called from OnShutdown cancels
// the requests that do not complete, rather than spend the whole budget waiting for them.
func TestConnector_DeactivationDuringShutdownLeavesTime(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	entered := make(chan bool, 1)
	con := New("deactivation.during.shutdown.connector")
	err := con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- true
			return con.Sleep(r.Context(), time.Minute)
		},
		sub.At("GET", "slow"),
		sub.Web(),
		sub.Manual(),
		sub.TimeBudget(time.Minute),
	)
	assert.NoError(err)
	err = con.Subscribe("Other",
		func(w http.ResponseWriter, r *http.Request) error {
			return r.Context().Err()
		},
		sub.At("GET", "other"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	var otherErr, deactivationErr, ctxErr error
	con.SetOnShutdown(func(ctx context.Context) error {
		deactivationErr = con.DeactivateSubscription(ctx, "Slow")
		ctxErr = ctx.Err()
		_, otherErr = con.GET(ctx, "https://deactivation.during.shutdown.connector/other")
		return con.DeactivateSubscription(ctx, "Other")
	})
	err = con.Startup(ctx)
	assert.NoError(err)
	err = con.ActivateSubscription("Slow", "Other")
	assert.NoError(err)
	called := make(chan error, 1)
	go func() {
		_, err := con.Request(ctx, pub.GET("https://deactivation.during.shutdown.connector/slow"), pub.Timeout(time.Minute))
		called <- err
	}()
	<-entered

	// A budget of which the drain of the manual subscription takes three quarters at most
	shutdownCtx, cancel := context.WithTimeout(ctx, teardownBudget+2*time.Second)
	defer cancel()
	err = con.Shutdown(shutdownCtx)
	assert.NoError(err)
	assert.NoError(deactivationErr)
	assert.NoError(ctxErr)
	assert.NoError(otherErr) // Another subscription is not affected
	if err = <-called; assert.Error(err) {
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		assert.Equal("severed", errors.FaultCode(err))
	}
}

// TestConnector_DeactivationWaitsWhileRunning pins that DeactivateSubscription does not cancel requests while the
// microservice is running.
func TestConnector_DeactivationWaitsWhileRunning(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	entered := make(chan bool, 1)
	con := New("deactivation.waits.while.running.connector")
	err := con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- true
			return con.Sleep(r.Context(), time.Second)
		},
		sub.At("GET", "slow"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	err = con.ActivateSubscription("Slow")
	assert.NoError(err)
	called := make(chan error, 1)
	go func() {
		_, err := con.GET(ctx, "https://deactivation.waits.while.running.connector/slow")
		called <- err
	}()
	<-entered

	// As short a budget as would have the request cancelled during shutdown
	shortCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	err = con.DeactivateSubscription(shortCtx, "Slow")
	assert.Error(err)
	assert.NoError(<-called)
}

// TestConnector_PartialRequestRejected pins that the sender of a request whose fragments are still arriving is told at
// once when the subscription goes off the bus, rather than wait out its time budget, and that the handler never runs.
func TestConnector_PartialRequestRejected(t *testing.T) {
	t.Parallel()

	for name, takeOff := range map[string]func(ctx context.Context, con *Connector) error{
		"deactivate":  func(ctx context.Context, con *Connector) error { return con.DeactivateSubscription(ctx, "Big") },
		"unsubscribe": func(ctx context.Context, con *Connector) error { return con.Unsubscribe("Big") },
		"shutdown":    func(ctx context.Context, con *Connector) error { return con.deactivateAutoSubs(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx := t.Context()

			var calls atomic.Int32
			con := New(name + ".partial.request.rejected.connector")
			err := con.Subscribe("Big",
				func(w http.ResponseWriter, r *http.Request) error {
					calls.Add(1)
					return nil
				},
				sub.At("POST", "big"),
				sub.Web(),
			)
			assert.NoError(err)
			err = con.Startup(ctx)
			assert.NoError(err)
			defer con.Shutdown(ctx)
			client := New(name + ".partial.request.rejected.client")
			err = client.Startup(ctx)
			assert.NoError(err)
			defer client.Shutdown(ctx)

			// The first fragment arrives, and the client is held up before it sends the second
			client.maxFragmentSize = 1024
			client.seams.Break(checkpointAwaitingResponses)
			defer client.seams.Resume(checkpointAwaitingResponses)
			called := make(chan error, 1)
			go func() {
				_, err := client.Request(ctx,
					pub.POST("https://"+name+".partial.request.rejected.connector/big"),
					pub.Body(bytes.Repeat([]byte("x"), 4096)),
					pub.Timeout(20*time.Second),
				)
				called <- err
			}()
			for range 500 {
				if con.requestDefrags.len() == 1 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			assert.Equal(1, con.requestDefrags.len())
			err = takeOff(ctx, con)
			assert.NoError(err)
			assert.Zero(con.requestDefrags.len())
			client.seams.Resume(checkpointAwaitingResponses)
			select {
			case err = <-called:
				if assert.Error(err) {
					assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
					assert.Equal("undelivered", errors.FaultCode(err))
				}
			case <-time.After(10 * time.Second):
				assert.True(false, "still waiting")
			}
			assert.Zero(calls.Load())
		})
	}
}

// TestConnector_PartialRequestOvertaken pins that a first fragment that the transport dispatched before the
// subscription was taken off is rejected, since the other fragments cannot arrive.
func TestConnector_PartialRequestOvertaken(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("partial.request.overtaken.connector")
	err := con.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	con.maxFragmentSize = 1024

	con.seams.Break(checkpointBeforeRequestCounted("Big"))
	defer con.seams.Resume(checkpointBeforeRequestCounted("Big"))
	called := make(chan error, 1)
	go func() {
		_, err := con.Request(ctx,
			pub.POST("https://partial.request.overtaken.connector/big"),
			pub.Body(bytes.Repeat([]byte("x"), 4096)),
			pub.Timeout(5*time.Second),
		)
		called <- err
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointBeforeRequestCounted("Big"), 5*time.Second))
	err = con.Unsubscribe("Big")
	assert.NoError(err)
	con.seams.Resume(checkpointBeforeRequestCounted("Big"))

	// The sender hears of it, or has given up on an ack, rather than run out of time
	if err = <-called; assert.Error(err) {
		assert.NotEqual(http.StatusGatewayTimeout, errors.StatusCode(err))
	}
	assert.Zero(con.requestDefrags.len())
}

// TestConnector_PartialRequestOfReactivation pins that a deactivation does not reject a request that started to arrive
// after the subscription was activated again.
func TestConnector_PartialRequestOfReactivation(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("partial.request.of.reactivation.connector")
	err := con.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	err = con.ActivateSubscription("Big")
	assert.NoError(err)
	client := New("partial.request.of.reactivation.client")
	err = client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)
	client.maxFragmentSize = 1024

	// The deactivation is held up before it rejects the requests still arriving
	con.seams.Break(checkpointSubsOff)
	defer con.seams.Resume(checkpointSubsOff)
	deactivated := make(chan error, 1)
	go func() {
		deactivated <- con.DeactivateSubscription(ctx, "Big")
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointSubsOff, 5*time.Second))
	err = con.ActivateSubscription("Big")
	assert.NoError(err)

	// The client is held up before it sends the second fragment
	client.seams.Break(checkpointAwaitingResponses)
	defer client.seams.Resume(checkpointAwaitingResponses)
	called := make(chan error, 1)
	go func() {
		_, err := client.Request(ctx,
			pub.POST("https://partial.request.of.reactivation.connector/big"),
			pub.Body(bytes.Repeat([]byte("x"), 4096)),
			pub.Timeout(20*time.Second),
		)
		called <- err
	}()
	for range 500 {
		if con.requestDefrags.len() == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	assert.Equal(1, con.requestDefrags.len())
	con.seams.Resume(checkpointSubsOff)
	assert.Equal(http.StatusConflict, errors.StatusCode(<-deactivated))
	client.seams.Resume(checkpointAwaitingResponses)
	assert.NoError(<-called)
}

func TestConnector_DeliveryAfterDeactivationIsDropped(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	var calls atomic.Int32
	con := New("delivery.after.deactivation.connector")
	err := con.Subscribe("Late",
		func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			return nil
		},
		sub.At("GET", "late"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	err = con.ActivateSubscription("Late")
	assert.NoError(err)

	// The transport dispatches a request, which reaches the connector only after the deactivation's drain
	con.seams.Break(checkpointBeforeRequestCounted("Late"))
	defer con.seams.Resume(checkpointBeforeRequestCounted("Late"))
	called := make(chan error, 1)
	go func() {
		_, err := con.GET(ctx, "https://delivery.after.deactivation.connector/late")
		called <- err
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointBeforeRequestCounted("Late"), 5*time.Second))
	err = con.DeactivateSubscription(ctx, "Late")
	assert.NoError(err)
	con.seams.Resume(checkpointBeforeRequestCounted("Late"))

	// The request is dropped rather than handled
	assert.Error(<-called)
	assert.Zero(calls.Load())
}

// TestConnector_DeliveryOvertakenIsHandled pins that a request that the transport dispatched before shutdown or
// Unsubscribe took its subscription off is handled, rather than lost although another replica could have taken it.
func TestConnector_DeliveryOvertakenIsHandled(t *testing.T) {
	t.Parallel()

	for name, takeOff := range map[string]func(ctx context.Context, con *Connector) error{
		"unsubscribe": func(ctx context.Context, con *Connector) error { return con.Unsubscribe("Late") },
		"shutdown":    func(ctx context.Context, con *Connector) error { return con.deactivateAutoSubs(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx := t.Context()

			handled := make(chan bool, 10)
			con := New(name + ".delivery.overtaken.connector")
			err := con.Subscribe("Late",
				func(w http.ResponseWriter, r *http.Request) error {
					handled <- true
					return nil
				},
				sub.At("GET", "late"),
				sub.Web(),
			)
			assert.NoError(err)
			err = con.Startup(ctx)
			assert.NoError(err)
			defer con.Shutdown(ctx)

			con.seams.Break(checkpointBeforeRequestCounted("Late"))
			defer con.seams.Resume(checkpointBeforeRequestCounted("Late"))
			go con.GET(ctx, "https://"+name+".delivery.overtaken.connector/late")
			assert.True(con.seams.WaitTimeout(ctx, checkpointBeforeRequestCounted("Late"), 5*time.Second))
			err = takeOff(ctx, con)
			assert.NoError(err)
			con.seams.Resume(checkpointBeforeRequestCounted("Late"))
			select {
			case <-handled:
			case <-time.After(5 * time.Second):
				assert.True(false, "not handled")
			}
		})
	}
}

// TestConnector_ErrorStatusWithoutBody pins that an error arrives whole also when its status is one that a response
// cannot have a body with, or cannot have at all.
func TestConnector_ErrorStatusWithoutBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("error.status.without.body.connector")
	err := con.Subscribe("Fail",
		func(w http.ResponseWriter, r *http.Request) error {
			status, _ := strconv.Atoi(r.URL.Query().Get("status"))
			return errors.New("my message", status, "[my_fault]")
		},
		sub.At("GET", "fail"),
		sub.Web(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	for _, status := range []int{101, 204, 304, 404, 500, 1234} {
		_, err = con.GET(ctx, "https://error.status.without.body.connector/fail?status="+strconv.Itoa(status))
		if assert.Error(err, status) {
			assert.Expect(
				err.Error(), "my message",
				errors.StatusCode(err), status,
				errors.FaultCode(err), "my_fault",
			)
		}
	}
}

func TestConnector_DeliveryAcrossReactivationIsDropped(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	var calls atomic.Int32
	con := New("delivery.across.reactivation.connector")
	err := con.Subscribe("Late",
		func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			return nil
		},
		sub.At("GET", "late"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	err = con.ActivateSubscription("Late")
	assert.NoError(err)

	// A delivery dispatched before the deactivation reaches the connector only after the reactivation
	con.seams.Break(checkpointBeforeRequestCounted("Late"))
	defer con.seams.Resume(checkpointBeforeRequestCounted("Late"))
	called := make(chan error, 1)
	go func() {
		_, err := con.GET(ctx, "https://delivery.across.reactivation.connector/late")
		called <- err
	}()
	assert.True(con.seams.WaitTimeout(ctx, checkpointBeforeRequestCounted("Late"), 5*time.Second))
	err = con.DeactivateSubscription(ctx, "Late")
	assert.NoError(err)
	err = con.ActivateSubscription("Late")
	assert.NoError(err)
	con.seams.Resume(checkpointBeforeRequestCounted("Late"))

	// The stale delivery is dropped, and a new one is handled
	assert.Error(<-called)
	assert.Zero(calls.Load())
	_, err = con.GET(ctx, "https://delivery.across.reactivation.connector/late")
	assert.NoError(err)
	assert.Equal(int32(1), calls.Load())
}

func TestConnector_NoActivationDuringShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("no.activation.during.shutdown.connector")
	err := con.Subscribe("Manual",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "manual"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	var activateErr error
	con.SetOnShutdown(func(ctx context.Context) error {
		activateErr = con.ActivateSubscription("Manual")
		return nil
	})
	err = con.Startup(ctx)
	assert.NoError(err)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	assert.Error(activateErr)
}

func TestConnector_ConcurrentActivateAutomaticSubscriptions(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("concurrent.activate.subscriptions.connector")
	errs := make(chan error, 2)
	con.SetOnStartup(func(ctx context.Context) error {
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				errs <- con.ActivateAutomaticSubscriptions()
			})
		}
		wg.Wait()
		return nil
	})
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	assert.NoError(<-errs)
	assert.NoError(<-errs)
	_, err = con.GET(ctx, "https://concurrent.activate.subscriptions.connector:888/ping")
	assert.NoError(err)
}

func TestConnector_QueuedActivationDuringShutdown(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("queued.activation.during.shutdown.connector")
	err := con.Subscribe("Manual",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "manual"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)

	// An activation waits for the subscription lock while shutdown begins
	con.subsLock.Lock()
	activated := make(chan error, 1)
	go func() {
		activated <- con.ActivateSubscription("Manual")
	}()
	time.Sleep(50 * time.Millisecond)
	shutDown := make(chan error, 1)
	go func() {
		shutDown <- con.Shutdown(ctx)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !con.isPhase(shuttingDown) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	con.subsLock.Unlock()

	// It finds the connector shutting down and refuses
	assert.Error(<-activated)
	assert.NoError(<-shutDown)
	s, _ := con.subs.Load("Manual")
	assert.Len(s.Subs, 0)
}

func TestConnector_LeftoverManualSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("leftover.manual.subscription.connector")
	err := con.Subscribe("Manual",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "manual"),
		sub.Web(),
		sub.Manual(),
	)
	assert.NoError(err)
	con.SetOnStartup(func(ctx context.Context) error {
		return con.ActivateSubscription("Manual")
	})

	// OnShutdown leaves the manual subscription active, so shutdown takes it off
	err = con.Startup(ctx)
	assert.NoError(err)
	_, err = con.GET(ctx, "https://leftover.manual.subscription.connector/manual")
	assert.NoError(err)
	err = con.Shutdown(ctx)
	assert.NoError(err)
	s, _ := con.subs.Load("Manual")
	assert.Len(s.Subs, 0)
}

func TestConnector_ActivateSubscription_UnknownName(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()
	con := New("activate.unknown.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	err = con.ActivateSubscription("NoSuchSub")
	assert.Error(err)
	err = con.DeactivateSubscription(ctx, "NoSuchSub")
	assert.Error(err)
}

func TestConnector_ActivateSubscription_IteratesByTag(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()
	con := New("activate.by.tag.connector")
	callsA, callsB, callsC := 0, 0, 0
	con.Subscribe("A",
		func(w http.ResponseWriter, r *http.Request) error { callsA++; return nil },
		sub.At("GET", "a"), sub.Web(), sub.Manual(), sub.Tag("python"),
	)
	con.Subscribe("B",
		func(w http.ResponseWriter, r *http.Request) error { callsB++; return nil },
		sub.At("GET", "b"), sub.Web(), sub.Manual(), sub.Tag("python"),
	)
	con.Subscribe("C",
		func(w http.ResponseWriter, r *http.Request) error { callsC++; return nil },
		sub.At("GET", "c"), sub.Web(), sub.Manual(),
	)
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Activate only python-tagged subs by iterating Subscriptions().
	activated := 0
	for _, s := range con.Subscriptions() {
		for _, t := range s.Tags {
			if t == "python" {
				assert.NoError(con.ActivateSubscription(s.Name))
				activated++
				break
			}
		}
	}
	assert.Equal(2, activated)

	_, err = con.GET(ctx, "https://activate.by.tag.connector/a")
	assert.NoError(err)
	_, err = con.GET(ctx, "https://activate.by.tag.connector/b")
	assert.NoError(err)
	// C is still manual and off-bus.
	_, err = con.GET(ctx, "https://activate.by.tag.connector/c")
	assert.Error(err)
	assert.Equal(1, callsA)
	assert.Equal(1, callsB)
	assert.Equal(0, callsC)

	// Deactivate one by name; the other stays active.
	assert.NoError(con.DeactivateSubscription(ctx, "A"))
	_, err = con.GET(ctx, "https://activate.by.tag.connector/a")
	assert.Error(err)
	_, err = con.GET(ctx, "https://activate.by.tag.connector/b")
	assert.NoError(err)
}

func TestConnector_ManualSubscriptionAnnouncedInStartupBatch(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// A responder on an alias host, and a publisher that caches it as the only responder
	responder := New("responder.startup.batch.announce.connector")
	responder.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://alias.startup.batch.announce.connector/cast"),
		sub.Web(),
		sub.NoQueue(),
	)
	err := responder.Startup(ctx)
	assert.NoError(err)
	defer responder.Shutdown(ctx)

	publisher := New("publisher.startup.batch.announce.connector")
	err = publisher.Startup(ctx)
	assert.NoError(err)
	defer publisher.Shutdown(ctx)

	host, idOrLocality := routingHost("alias.startup.batch.announce.connector")
	subject := SubjectOfRequest(publisher.plane, "443", publisher.hostname, host, idOrLocality, "GET", "/cast")
	cast := func() (count int) {
		for i := range publisher.Publish(ctx, pub.GET("https://alias.startup.batch.announce.connector/cast"), pub.Multicast()) {
			_, err := i.Get()
			assert.NoError(err)
			count++
		}
		return count
	}
	assert.Equal(1, cast())
	assert.True(publisher.knownResponders.Exists(subject))

	// A newcomer activates a manual subscription on the alias host in OnStartup
	newcomer := New("newcomer.startup.batch.announce.connector")
	newcomer.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://alias.startup.batch.announce.connector/cast"),
		sub.Web(),
		sub.NoQueue(),
		sub.Manual(),
	)
	newcomer.SetOnStartup(func(ctx context.Context) error {
		return newcomer.ActivateSubscription("Cast")
	})
	err = newcomer.Startup(ctx)
	assert.NoError(err)
	defer newcomer.Shutdown(ctx)

	// The startup announcement covers the alias host, so the publisher relearns its responders
	assert.False(publisher.knownResponders.Exists(subject))
	assert.Equal(2, cast())
}

/*
TestConnector_ConcurrentSubscriptionChanges activates, deactivates, adds, removes and lists subscriptions
concurrently, the same routes included, then checks that the transport holds exactly the registrations of the
subscriptions reported active, and that only those answer. It runs on the transport that the environment selects.
*/
func TestConnector_ConcurrentSubscriptionChanges(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	hostname := "concurrent.changes.connector"

	con := New(hostname)
	handler := func(w http.ResponseWriter, r *http.Request) error {
		return nil
	}
	names := []string{"A", "B", "C", "D"}
	subscribe := func(name string) error {
		return con.Subscribe(name, handler, sub.At("GET", strings.ToLower(name)), sub.Web(), sub.Manual())
	}
	for _, name := range names {
		subscribe(name)
	}
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	ping, _ := con.subs.Load("Ctrl888Ping")
	fullSet := len(ping.Subs)

	// Activate, deactivate and list A to D, while A is removed and added back, and E is added and removed
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				name := names[(g*3+i)%len(names)]
				var err error
				switch i % 3 {
				case 0:
					err = con.ActivateSubscription(name)
				case 1:
					err = con.DeactivateSubscription(ctx, name)
				case 2:
					con.Subscriptions()
				}
				switch {
				case name == "A" && err != nil && strings.Contains(err.Error(), "unknown subscription name"):
				case i%3 == 1 && errors.StatusCode(err) == http.StatusConflict: // Another goroutine activated it meanwhile
				default:
					assert.NoError(err)
				}
			}
		})
	}
	wg.Go(func() {
		for range 50 {
			assert.NoError(con.Unsubscribe("A"))
			assert.NoError(subscribe("A"))
			assert.NoError(con.Subscribe("E", handler, sub.At("GET", "e"), sub.Web()))
			assert.NoError(con.Unsubscribe("E"))
		}
	})
	wg.Go(func() {
		for range 10 {
			_, err := con.GET(ctx, "https://"+hostname+":888/openapi.json")
			assert.NoError(err)
		}
	})
	wg.Wait()

	// The transport holds a full set of registrations for each active subscription, and the response subscription
	registrations := 1
	con.subsLock.Lock()
	for _, s := range con.subs.Values() {
		assert.True(len(s.Subs) == 0 || len(s.Subs) == fullSet, "%s holds %d registrations", s.Name, len(s.Subs))
		registrations += len(s.Subs)
	}
	con.subsLock.Unlock()
	assert.Equal(registrations, con.transportConn.NumSubscriptions())

	// A subscription answers if and only if it is reported active
	active := map[string]bool{}
	for _, info := range con.Subscriptions() {
		active[info.Name] = info.Active
	}
	for _, name := range names {
		_, err := con.GET(ctx, "https://"+hostname+"/"+strings.ToLower(name))
		assert.Equal(active[name], err == nil, "%s", name)
	}
}

func TestConnector_Subscriptions_Snapshot(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()
	con := New("subscriptions.snapshot.connector")
	err := con.Subscribe("Tagged",
		func(w http.ResponseWriter, r *http.Request) error { return nil },
		sub.At("GET", "tagged"), sub.Web(), sub.Manual(), sub.Tag("a", "b"),
	)
	assert.NoError(err)
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	var info SubscriptionInfo
	for _, s := range con.Subscriptions() {
		if s.Name == "Tagged" {
			info = s
			break
		}
	}
	assert.Equal("Tagged", info.Name)
	assert.Equal(true, info.Manual)
	assert.Equal(false, info.Active)
	assert.Equal([]string{"a", "b"}, info.Tags)

	// Mutating the snapshot doesn't affect the live sub.
	info.Tags[0] = "mutated"
	for _, s := range con.Subscriptions() {
		if s.Name == "Tagged" {
			assert.Equal([]string{"a", "b"}, s.Tags)
			break
		}
	}
}

// TestConnector_UnsignedTokenDeploymentGate pins the alg=none carve-out: an unsigned actor token
// (as minted by pub.Actor) is accepted only in the TESTING deployment, where its claims are still
// evaluated against requiredClaims, and is rejected outright everywhere else. This guards against a
// future change silently widening the carve-out to LAB/PROD.
func TestConnector_UnsignedTokenDeploymentGate(t *testing.T) {
	t.Parallel()

	newGated := func(hostname, deployment string) (*Connector, *int) {
		entered := 0
		con := New(hostname)
		con.SetDeployment(deployment)
		con.Subscribe("Admin",
			func(w http.ResponseWriter, r *http.Request) error {
				entered++
				return nil
			},
			sub.At("GET", "admin"),
			sub.Web(),
			sub.RequiredClaims(`roles->'admin'`),
		)
		return con, &entered
	}

	t.Run("accepted_in_testing", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx := t.Context()
		con, entered := newGated("unsigned.testing.connector", TESTING)
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)

		// An unsigned token with the required claim is accepted and reaches the handler.
		_, err = con.Request(ctx, pub.GET("https://unsigned.testing.connector/admin"),
			pub.Actor(jwt.MapClaims{"roles": []string{"admin"}}))
		assert.NoError(err)
		assert.Equal(1, *entered)

		// An unsigned token that fails the claim is rejected 403 - the claims are still evaluated.
		_, err = con.Request(ctx, pub.GET("https://unsigned.testing.connector/admin"),
			pub.Actor(jwt.MapClaims{"roles": []string{"viewer"}}))
		assert.Error(err)
		assert.Equal(http.StatusForbidden, errors.StatusCode(err))
		assert.Equal(1, *entered)
	})

	t.Run("rejected_outside_testing", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx := t.Context()
		con, entered := newGated("unsigned.lab.connector", LAB)
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)

		// The same unsigned token, claim and all, is rejected 401 outside TESTING - the signature
		// (absent) is never trusted, so claims are not even reached.
		_, err = con.Request(ctx, pub.GET("https://unsigned.lab.connector/admin"),
			pub.Actor(jwt.MapClaims{"roles": []string{"admin"}}))
		assert.Error(err)
		assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
		assert.Equal(0, *entered)
	})
}

// TestConnector_VerifyTokenRejections verifies that verifyToken rejects invalid, expired and not yet valid tokens
// and tokens signed with an algorithm other than EdDSA in every deployment, and accepts an unsigned token only in
// TESTING.
func TestConnector_VerifyTokenRejections(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	pub25519, priv25519, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	signedWithKid := func(method jwt.SigningMethod, key any, kid string, claims jwt.MapClaims) string {
		claims["iss"] = "https://access.token.core"
		token := jwt.NewWithClaims(method, claims)
		if kid != "" {
			token.Header["kid"] = kid
		}
		s, err := token.SignedString(key)
		assert.NoError(err)
		return s
	}
	signed := func(method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
		return signedWithKid(method, key, "kid1", claims)
	}
	unsigned := func(claims jwt.MapClaims) string {
		s, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
		assert.NoError(err)
		return s
	}
	past := time.Now().Add(-time.Minute).Unix()
	future := time.Now().Add(time.Hour).Unix()

	for _, deployment := range []string{TESTING, LAB} {
		t.Run(deployment, func(t *testing.T) {
			assert := testarossa.For(t)
			ctx := t.Context()
			con := New("verify.token.connector")
			err := con.SetDeployment(deployment)
			assert.NoError(err)
			var mux sync.Mutex
			now := time.Now()
			con.actorKeys = keystore.New(
				func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
					if con.seams.IsFault(faultJWKSFetchErr(issuer)) {
						return nil, 0, false, errors.New("injected JWKS fetch failure")
					}
					return map[string]ed25519.PublicKey{"kid1": pub25519}, 0, false, nil
				},
				func(ctx context.Context, f func(ctx context.Context) error) error {
					go f(ctx)
					return nil
				},
				keystore.Clock(func() time.Time {
					mux.Lock()
					defer mux.Unlock()
					return now
				}),
			)

			// A valid token is accepted with or without requiredClaims, which are evaluated when present
			isAdmin, err := boolexp.Parse("roles->'admin'")
			assert.NoError(err)
			isViewer, err := boolexp.Parse("roles->'viewer'")
			assert.NoError(err)
			token := signed(jwt.SigningMethodEdDSA, priv25519, jwt.MapClaims{"roles": []string{"admin"}, "exp": future})
			claims, err := con.verifyToken(ctx, token, nil)
			if assert.NoError(err) {
				assert.Equal("https://access.token.core", claims["iss"])
			}
			_, err = con.verifyToken(ctx, token, isAdmin)
			assert.NoError(err)
			_, err = con.verifyToken(ctx, token, isViewer)
			assert.Equal(http.StatusForbidden, errors.StatusCode(err))

			// Expired and not yet valid tokens are rejected
			token = signed(jwt.SigningMethodEdDSA, priv25519, jwt.MapClaims{"exp": past})
			_, err = con.verifyToken(ctx, token, nil)
			assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
			token = signed(jwt.SigningMethodEdDSA, priv25519, jwt.MapClaims{"nbf": future})
			_, err = con.verifyToken(ctx, token, nil)
			assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))

			// A token with an unknown kid triggers a JWKS fetch, whose failure is wrapped into the 401. A kid-less
			// token, or one signed with another algorithm, is rejected before any fetch. A second must pass since
			// the last fetch.
			mux.Lock()
			now = now.Add(keystore.MinFetchInterval)
			mux.Unlock()
			fault := faultJWKSFetchErr("access.token.core")
			con.seams.Inject(fault)
			trips := con.seams.Trips(fault)
			for _, token := range []string{
				signedWithKid(jwt.SigningMethodEdDSA, priv25519, "", jwt.MapClaims{}),
				signedWithKid(jwt.SigningMethodHS256, []byte(pub25519), "unknown", jwt.MapClaims{}),
			} {
				_, err = con.verifyToken(ctx, token, nil)
				if assert.Equal(http.StatusUnauthorized, errors.StatusCode(err)) {
					assert.NotContains(err.Error(), "injected JWKS fetch failure")
				}
			}
			assert.Equal(trips, con.seams.Trips(fault))
			token = signedWithKid(jwt.SigningMethodEdDSA, priv25519, "unknown", jwt.MapClaims{})
			_, err = con.verifyToken(ctx, token, nil)
			if assert.Equal(http.StatusUnauthorized, errors.StatusCode(err)) {
				assert.Contains(err.Error(), "injected JWKS fetch failure")
			}
			assert.Equal(trips+1, con.seams.Trips(fault))

			// An unsigned token is accepted only in TESTING, only with an empty signature, and only until it expires
			token = unsigned(jwt.MapClaims{"roles": []string{"admin"}})
			_, err = con.verifyToken(ctx, token, isAdmin)
			if deployment == TESTING {
				assert.NoError(err)
			} else {
				assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
			}
			_, err = con.verifyToken(ctx, token+"c2lnbmVk", isAdmin)
			assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
			_, err = con.verifyToken(ctx, unsigned(jwt.MapClaims{"exp": past}), nil)
			assert.Equal(http.StatusUnauthorized, errors.StatusCode(err))
		})
	}
}

func BenchmarkConnector_VerifyToken(b *testing.B) {
	assert := testarossa.For(b)
	pub25519, priv25519, err := ed25519.GenerateKey(rand.Reader)
	assert.NoError(err)
	con := New("verify.token.connector")
	con.actorKeys = keystore.New(
		func(ctx context.Context, issuer string, kid string) (map[string]ed25519.PublicKey, int, bool, error) {
			return map[string]ed25519.PublicKey{"kid1": pub25519}, 0, false, nil
		},
		func(ctx context.Context, f func(ctx context.Context) error) error {
			go f(ctx)
			return nil
		},
	)
	ctx := b.Context()
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss":   "https://access.token.core",
		"sub":   "harry@hogwarts.edu",
		"roles": []string{"wizard", "student"},
		"exp":   time.Now().Add(time.Hour).Unix(),
	})
	token.Header["kid"] = "kid1"
	signed, err := token.SignedString(priv25519)
	assert.NoError(err)

	cases := []struct {
		name           string
		requiredClaims string
	}{
		{"none", ""},
		{"roles", "roles->'student'"},
		{"regexp", `sub=~"@hogwarts\.edu$"`},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			var requiredClaims *boolexp.Expr
			if tc.requiredClaims != "" {
				requiredClaims, err = boolexp.Parse(tc.requiredClaims)
				assert.NoError(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				_, err := con.verifyToken(ctx, signed, requiredClaims)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_VerifyToken/none-10      	   26160	     45680 ns/op	    2255 B/op	      46 allocs/op
	// BenchmarkConnector_VerifyToken/roles-10     	   26248	     45846 ns/op	    2254 B/op	      46 allocs/op
	// BenchmarkConnector_VerifyToken/regexp-10    	   26205	     45892 ns/op	    2293 B/op	      46 allocs/op
}

// TestConnector_DeclaredContentLength checks that a response without a body keeps the Content-Length its handler
// declares across the bus, and that a response with a body declares the length of its body. It runs on the transport
// that the environment selects.
func TestConnector_DeclaredContentLength(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	hostname := "declared.content.length.connector"

	server := New(hostname)
	server.Subscribe("File",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Length", "1234")
			if r.Method != http.MethodHead {
				w.Write([]byte("hello"))
			}
			return nil
		},
		sub.At("ANY", "file"), sub.Web(),
	)
	server.Subscribe("Unsized",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("HEAD", "unsized"), sub.Web(),
	)
	server.Subscribe("NoContent",
		func(w http.ResponseWriter, r *http.Request) error {
			w.WriteHeader(http.StatusNoContent)
			w.Write([]byte("{}\n"))
			return nil
		},
		sub.At("GET", "no-content"), sub.Web(),
	)
	client := New("client." + hostname)
	err := server.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer server.Shutdown(ctx)
	err = client.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer client.Shutdown(ctx)

	res, err := client.Request(ctx, pub.HEAD("https://"+hostname+"/file"))
	if assert.NoError(err) {
		body, _ := io.ReadAll(res.Body)
		assert.Expect(
			res.Header.Get("Content-Length"), "1234",
			res.ContentLength, int64(0),
			len(body), 0,
		)
	}

	res, err = client.Request(ctx, pub.GET("https://"+hostname+"/file"))
	if assert.NoError(err) {
		body, _ := io.ReadAll(res.Body)
		assert.Expect(
			res.Header.Get("Content-Length"), "5",
			res.ContentLength, int64(5),
			string(body), "hello",
		)
	}

	// A response without a body that declares no length has no Content-Length
	res, err = client.Request(ctx, pub.HEAD("https://"+hostname+"/unsized"))
	if assert.NoError(err) {
		assert.Expect(
			res.Header.Values("Content-Length"), []string(nil),
			res.ContentLength, int64(0),
		)
	}

	// A status that has no body has none, whatever its handler wrote
	res, err = client.Request(ctx, pub.GET("https://"+hostname+"/no-content"))
	if assert.NoError(err) {
		body, _ := io.ReadAll(res.Body)
		assert.Expect(
			res.StatusCode, http.StatusNoContent,
			len(body), 0,
			res.Header.Values("Content-Length"), []string(nil),
		)
	}
}

// everyHostProxy starts a replica of a proxy that owns port :435 on every host, and answers with its ID and the host
// that a request was sent to.
func everyHostProxy(t *testing.T, hostname string, options ...sub.Option) *Connector {
	con := New(hostname)
	options = append([]sub.Option{sub.At("ANY", "//*:435/{path...}"), sub.Web()}, options...)
	err := con.Subscribe("Proxy", func(w http.ResponseWriter, r *http.Request) error {
		w.Write([]byte(con.ID() + " " + r.Host))
		return nil
	}, options...)
	testarossa.For(t).NoError(err)
	return con
}

// answers returns the answers to a multicast, sorted.
func answers(t *testing.T, responses func(yield func(*pub.Response) bool)) []string {
	var out []string
	for r := range responses {
		res, err := r.Get()
		if testarossa.For(t).NoError(err) {
			body, _ := io.ReadAll(res.Body)
			out = append(out, string(body))
		}
	}
	slices.Sort(out)
	return out
}

func TestConnector_EveryHostWithoutQueue(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	proxy1 := everyHostProxy(t, "proxy.every.host.without.queue.connector", sub.NoQueue())
	proxy2 := everyHostProxy(t, "proxy.every.host.without.queue.connector", sub.NoQueue())
	caller := New("caller.every.host.without.queue.connector")
	for _, con := range []*Connector{proxy1, proxy2, caller} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	// Every replica receives a request to any host on the port
	got := answers(t, caller.Publish(ctx, pub.GET("https://wrapper.every.host.without.queue.connector:435/x")))
	want := []string{
		proxy1.ID() + " wrapper.every.host.without.queue.connector:435",
		proxy2.ID() + " wrapper.every.host.without.queue.connector:435",
	}
	slices.Sort(want)
	assert.Equal(want, got)

	// A replica is addressed alone by its instance ID
	got = answers(t, caller.Publish(ctx, pub.GET("https://"+proxy2.ID()+".another.every.host.connector:435/x")))
	assert.Equal([]string{proxy2.ID() + " " + proxy2.ID() + ".another.every.host.connector:435"}, got)

	// The port is the proxy's alone
	_, err := caller.GET(ctx, "https://wrapper.every.host.without.queue.connector:436/x")
	assert.Equal(http.StatusNotFound, errors.StatusCode(err))
}

func TestConnector_EveryHostWithQueue(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	proxy1 := everyHostProxy(t, "proxy.every.host.with.queue.connector")
	proxy2 := everyHostProxy(t, "proxy.every.host.with.queue.connector")
	caller := New("caller.every.host.with.queue.connector")
	for _, con := range []*Connector{proxy1, proxy2, caller} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	// One replica receives a request to any host on the port
	got := answers(t, caller.Publish(ctx, pub.GET("https://wrapper.every.host.with.queue.connector:435/x")))
	if assert.Len(got, 1) {
		assert.Contains(got[0], " wrapper.every.host.with.queue.connector:435")
	}
	res, err := caller.GET(ctx, "https://other.every.host.with.queue.connector:435/y")
	if assert.NoError(err) {
		body, _ := io.ReadAll(res.Body)
		assert.Contains(string(body), " other.every.host.with.queue.connector:435")
	}
}

func TestConnector_EveryHostBesideEndpoint(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	proxy := everyHostProxy(t, "proxy.every.host.beside.endpoint.connector")
	wrapper := New("wrapper.every.host.beside.endpoint.connector")
	err := wrapper.Subscribe("X", func(w http.ResponseWriter, r *http.Request) error {
		w.Write([]byte("wrapper"))
		return nil
	}, sub.At("GET", ":435/x"), sub.Web())
	assert.NoError(err)
	caller := New("caller.every.host.beside.endpoint.connector")
	for _, con := range []*Connector{proxy, wrapper, caller} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	// An ordinary endpoint on the proxy's port receives the request too
	got := answers(t, caller.Publish(ctx, pub.GET("https://wrapper.every.host.beside.endpoint.connector:435/x")))
	assert.Equal([]string{proxy.ID() + " wrapper.every.host.beside.endpoint.connector:435", "wrapper"}, got)
}

func TestConnector_EveryHostOverlap(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// A route on every host overlaps with the connector's own routes on its port
	con := everyHostProxy(t, "every.host.overlap.connector")
	noop := func(w http.ResponseWriter, r *http.Request) error { return nil }
	err := con.Subscribe("Own", noop, sub.At("GET", ":435/own"), sub.Web())
	assert.Error(err)
	err = con.Subscribe("Other", noop, sub.At("GET", "//other.every.host.overlap.connector:435/other"), sub.Web())
	assert.Error(err)
	err = con.Subscribe("OtherPort", noop, sub.At("GET", ":436/own"), sub.Web())
	assert.NoError(err)
}

func TestConnector_EveryHostInOpenAPI(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	proxy := everyHostProxy(t, "proxy.every.host.in.openapi.connector")
	err := proxy.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer proxy.Shutdown(ctx)

	// The endpoint is shown on the microservice's own host, as a route without a host is
	res, err := proxy.GET(ctx, "https://proxy.every.host.in.openapi.connector:888/openapi.json")
	if !assert.NoError(err) {
		return
	}
	var doc struct {
		Paths map[string]any `json:"paths"`
	}
	err = json.UnmarshalRead(res.Body, &doc)
	if assert.NoError(err) {
		_, ok := doc.Paths["/proxy.every.host.in.openapi.connector:435/{path}"]
		assert.True(ok, "%v", doc.Paths)
	}
}

// answersPair starts a server with the endpoint /answers, and a client.
func answersPair(t *testing.T, hostname string, handler HTTPHandler) (server *Connector, client *Connector) {
	server = New(hostname)
	err := server.Subscribe("Answers", handler, sub.At("GET", "answers"), sub.Web(), sub.NoQueue())
	testarossa.For(t).NoError(err)
	client = New("client." + hostname)
	for _, con := range []*Connector{server, client} {
		err := con.Startup(t.Context())
		if !testarossa.For(t).NoError(err) {
			t.FailNow()
		}
		t.Cleanup(func() {
			con.Shutdown(context.Background())
		})
	}
	return server, client
}

// textAnswer is an answer with a body and an op code, if any.
func textAnswer(body string, opCode string) *http.Response {
	rr := httpx.NewResponseRecorder()
	rr.Write([]byte(body))
	if opCode != "" {
		frame.Of(rr).SetOpCode(opCode)
	}
	return rr.Result()
}

func TestConnector_Answers(t *testing.T) {
	t.Parallel()
	const hostname = "answers.connector"
	server, client := answersPair(t, hostname, func(w http.ResponseWriter, r *http.Request) error {
		assert := testarossa.For(t)
		answerer := w.(httpx.Answerer)
		write := func(body string) {
			w.Header().Set("X-"+body, "true")
			w.Write([]byte(body))
		}
		answer := func(body string) {
			write(body)
			assert.NoError(answerer.Answer())
		}
		var err error
		switch r.URL.Query().Get("mode") {
		case "none":
			write("ignored")
			answerer.AnswerNothing()
		case "three_in_parallel":
			var mux sync.Mutex
			var wg sync.WaitGroup
			for _, body := range []string{"1", "2", "3"} {
				wg.Go(func() {
					res := textAnswer(body, "")
					res.Header.Set("X-"+body, "true")
					mux.Lock()
					defer mux.Unlock()
					assert.NoError(httpx.Copy(w, res))
					assert.NoError(answerer.Answer())
				})
			}
			wg.Wait()
		case "last_not_sent":
			answer("1")
			write("2")
		case "last_is_empty":
			answer("1")
			w.WriteHeader(http.StatusOK)
		case "none_then_one":
			answerer.AnswerNothing()
			write("1")
		case "two_and_error":
			answer("1")
			answer("2")
			write("ignored")
			err = errors.New("failed", http.StatusConflict)
		case "none_and_error":
			answerer.AnswerNothing()
			err = errors.New("failed", http.StatusConflict)
		case "one_and_panic":
			answer("1")
			panic("failed")
		case "nop_and_one":
			frame.Of(w).SetOpCode(frame.OpCodeNop)
			answer("")
			answer("1")
		case "only_nops":
			frame.Of(w).SetOpCode(frame.OpCodeNop)
			answer("")
			frame.Of(w).SetOpCode(frame.OpCodeNop)
			answer("")
		case "error_and_one":
			write("ignored")
			assert.NoError(answerer.AnswerError(errors.New("failed", http.StatusConflict)))
			answer("1")
		case "too_large_and_one":
			w.Header().Set("X-Large", strings.Repeat("x", maxHeaderSize))
			assert.Contains(answerer.Answer(), "response headers too large")
			answer("1")
		}
		return err
	})

	for _, test := range []struct {
		mode  string
		want  []string // The results of a multicast
		first []string // Those that a unicast can return
	}{
		{"none", nil, nil},
		{"three_in_parallel", []string{"1", "2", "3"}, []string{"1", "2", "3"}},
		{"last_not_sent", []string{"1", "2"}, []string{"1"}},
		{"last_is_empty", []string{"", "1"}, []string{"1"}},
		{"none_then_one", []string{"1"}, []string{"1"}},
		{"two_and_error", []string{"1", "2", "failed"}, []string{"1"}},
		{"none_and_error", []string{"failed"}, []string{"failed"}},
		{"one_and_panic", []string{"1", "failed"}, []string{"1"}},
		{"nop_and_one", []string{"1"}, []string{"1"}},
		{"only_nops", nil, nil},
		{"error_and_one", []string{"1", "failed"}, []string{"failed"}},
		{"too_large_and_one", []string{"1", "response headers too large"}, []string{"response headers too large"}},
	} {
		t.Run(test.mode, func(t *testing.T) {
			assert := testarossa.For(t)
			options := []pub.Option{
				pub.GET("https://" + hostname + "/answers"),
				pub.QueryArg("mode", test.mode),
				pub.Timeout(8 * time.Second),
			}
			result := func(res *http.Response, err error) string {
				assert.Equal(server.ID(), frame.Of(res).FromID())
				if err != nil {
					message, _, _ := strings.Cut(err.Error(), " at ")
					return message
				}
				body, _ := io.ReadAll(res.Body)
				for _, other := range []string{"1", "2", "3"} {
					// An answer has its own headers only
					assert.Equal(other == string(body), res.Header.Get("X-"+other) != "")
				}
				clear(res.Header) // The consumer owns the response
				return string(body)
			}
			t0 := time.Now()
			var got []string
			for r := range client.Publish(t.Context(), options...) {
				got = append(got, result(r.Get()))
			}
			slices.Sort(got)
			assert.Equal(test.want, got)

			res, err := client.Request(t.Context(), options...)
			if test.first != nil {
				assert.Contains(test.first, result(res, err))
			} else {
				assert.Equal("undelivered", errors.FaultCode(err))
			}
			assert.True(time.Since(t0) < 4*time.Second, "took %v", time.Since(t0)) // No reply was awaited in vain
		})
	}
}

func TestConnector_AnswersInFragments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	const n = 16
	body := func(i int) string {
		return strings.Repeat(string(rune('a'+i)), 1000*(i+1))
	}
	server, client := answersPair(t, "answers.in.fragments.connector", func(w http.ResponseWriter, r *http.Request) error {
		for i := range n {
			w.Write([]byte(body(i)))
			assert.NoError(w.(httpx.Answerer).Answer())
		}
		return nil
	})
	server.maxFragmentSize = 1024

	for range 4 {
		got := answers(t, client.Publish(t.Context(), pub.GET("https://answers.in.fragments.connector/answers")))
		if assert.Len(got, n) {
			for i := range n {
				assert.True(got[i] == body(i), "answer %d of %d bytes", i, len(got[i]))
			}
		}
	}
	assert.Zero(client.responseDefrags.len())
}

// TestConnector_AnswerAfterReturn checks that an answer is refused once the handler returned.
func TestConnector_AnswerAfterReturn(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	answerers := make(chan httpx.Answerer, 1)
	_, client := answersPair(t, "answer.after.return.connector", func(w http.ResponseWriter, r *http.Request) error {
		answerers <- w.(httpx.Answerer)
		return nil
	})
	_, err := client.GET(t.Context(), "https://answer.after.return.connector/answers")
	assert.NoError(err)
	answerer := <-answerers
	assert.Error(answerer.Answer())
	assert.Error(answerer.AnswerError(errors.New("late")))
}

// TestConnector_AnswerCopiedToReply checks that a handler that copies one of several answers of another microservice to
// its response sends an only reply.
func TestConnector_AnswerCopiedToReply(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	var server *Connector
	server, client := answersPair(t, "answer.copied.to.reply.connector", func(w http.ResponseWriter, r *http.Request) error {
		if r.URL.Query().Get("copy") == "" {
			w.Write([]byte("1"))
			w.(httpx.Answerer).Answer()
			w.Write([]byte("2"))
			return w.(httpx.Answerer).Answer()
		}
		res, err := server.GET(r.Context(), "https://answer.copied.to.reply.connector/answers")
		if err != nil {
			return errors.Trace(err)
		}
		index, count := frame.Of(res).Answer()
		assert.Equal(1, index)
		assert.Equal(-1, count)
		return errors.Trace(httpx.Copy(w, res))
	})
	t0 := time.Now()
	got := answers(t, client.Publish(t.Context(),
		pub.GET("https://answer.copied.to.reply.connector/answers?copy=1"),
		pub.Timeout(8*time.Second),
	))
	assert.Equal([]string{"1"}, got)
	assert.True(time.Since(t0) < 4*time.Second, "took %v", time.Since(t0))
}

// TestConnector_AnswerErrorHeaders checks that an error keeps the headers of its answer, such as one that tells which of
// the clients of a proxy it is from, and nothing else of it.
func TestConnector_AnswerErrorHeaders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	_, client := answersPair(t, "answer.error.headers.connector", func(w http.ResponseWriter, r *http.Request) error {
		answerer := w.(httpx.Answerer)
		w.Header().Set("X-Client", "1")
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte("partial"))
		assert.NoError(answerer.AnswerError(errors.New("failed", http.StatusConflict)))
		w.Header().Set("X-Client", "2")
		assert.NoError(answerer.Answer())
		// The error goes out also if the headers cannot
		w.Header().Set("X-Client", strings.Repeat("3", maxHeaderSize))
		assert.Contains(answerer.AnswerError(errors.New("failed", http.StatusConflict)), "response headers too large")
		answerer.AnswerError(errors.New("failed", http.StatusConflict))
		return nil
	})
	var got []string
	for r := range client.Publish(t.Context(), pub.GET("https://answer.error.headers.connector/answers")) {
		res, err := r.Get()
		if err != nil {
			assert.Contains(err, "failed")
			assert.NotContains(err, "partial")
			assert.Equal(http.StatusConflict, errors.StatusCode(err))
			assert.Equal("application/json", res.Header.Get("Content-Type"))
			got = append(got, "error "+res.Header.Get("X-Client"))
		} else {
			got = append(got, "answer "+res.Header.Get("X-Client"))
		}
	}
	assert.Equal([]string{"error 1", "answer 2", "error ", "error "}, got)
}

// TestConnector_AnswerWithHeadersOfFragment checks that a handler can pass on the error of a reply that stalled along with
// the headers of its fragment.
func TestConnector_AnswerWithHeadersOfFragment(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	_, client := answersPair(t, "answer.with.headers.of.fragment.connector", func(w http.ResponseWriter, r *http.Request) error {
		answerer := w.(httpx.Answerer)
		for _, err := range []error{nil, errors.New("stalled", http.StatusBadGateway)} {
			w.Header().Set("X-Client", "1")
			frame.Of(w).SetFragment(1, 3)
			if err != nil {
				answerer.AnswerError(err)
			} else {
				answerer.Answer()
			}
		}
		w.Header().Set("X-Client", "1")
		frame.Of(w).SetFragment(1, 3)
		return nil
	})
	var got []int
	for r := range client.Publish(t.Context(), pub.GET("https://answer.with.headers.of.fragment.connector/answers")) {
		res, err := r.Get()
		assert.Equal("1", res.Header.Get("X-Client"))
		if err != nil {
			got = append(got, errors.StatusCode(err))
		} else {
			got = append(got, res.StatusCode)
		}
	}
	assert.Equal([]int{http.StatusOK, http.StatusBadGateway, http.StatusOK}, got)
}

// TestConnector_SpanOfFailedAnswer checks that the span of a request keeps the error of an answer, though its handler
// returned none.
func TestConnector_SpanOfFailedAnswer(t *testing.T) {
	t.Parallel()
	server, client := answersPair(t, "span.of.failed.answer.connector", func(w http.ResponseWriter, r *http.Request) error {
		answerer := w.(httpx.Answerer)
		if r.URL.Query().Get("fail") != "" {
			answerer.AnswerError(errors.New("failed", http.StatusBadGateway))
		}
		w.WriteHeader(http.StatusAccepted)
		return answerer.Answer()
	})
	recorder := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("")
	server.tracer.Store(&tracer)

	for _, test := range []struct {
		query      string
		status     codes.Code
		statusCode int64
	}{
		{"", codes.Ok, http.StatusOK},
		{"?fail=1", codes.Error, http.StatusBadGateway},
	} {
		assert := testarossa.For(t)
		for range client.Publish(t.Context(), pub.GET("https://span.of.failed.answer.connector/answers"+test.query)) {
		}
		spans := recorder.Ended()
		if !assert.True(len(spans) > 0) {
			return
		}
		span := spans[len(spans)-1]
		assert.Equal(test.status, span.Status().Code)
		var statusCode int64
		for _, attr := range span.Attributes() {
			if attr.Key == "http.status_code" {
				statusCode = attr.Value.AsInt64()
			}
		}
		assert.Equal(test.statusCode, statusCode)
	}
}

// TestConnector_ErrorGrading checks at which level the error of a handler is logged, and whether it forces its trace.
func TestConnector_ErrorGrading(t *testing.T) {
	t.Parallel()
	var server *Connector
	var traceID string
	server, client := answersPair(t, "error.grading.connector", func(w http.ResponseWriter, r *http.Request) error {
		traceID = server.Span(r.Context()).TraceID()
		statusCode, _ := strconv.Atoi(r.URL.Query().Get("status"))
		return errors.New("failed", statusCode)
	})
	// As in PROD, only the traces that are selected are exported
	server.traceProcessor = newSelectiveProcessor(tracetest.NewInMemoryExporter(), 128)
	tracer := sdktrace.NewTracerProvider().Tracer("")
	server.tracer.Store(&tracer)
	var logged bytes.Buffer
	server.logger.Store(slog.New(slog.NewTextHandler(&logged, nil)))

	for _, test := range []struct {
		statusCode int
		level      string
		forced     bool
	}{
		{http.StatusBadRequest, "INFO", false},
		{http.StatusUnauthorized, "INFO", false},
		{http.StatusForbidden, "INFO", false},
		{http.StatusNotFound, "INFO", false},
		{http.StatusInternalServerError, "ERROR", true},
		{http.StatusBadGateway, "ERROR", true},
		{http.StatusServiceUnavailable, "ERROR", false},
		{http.StatusGatewayTimeout, "ERROR", true},
	} {
		assert := testarossa.For(t)
		_, err := client.Request(t.Context(), pub.GET("https://error.grading.connector/answers"),
			pub.QueryArg("status", test.statusCode))
		assert.Equal(test.statusCode, errors.StatusCode(err))

		// The error is logged and its trace selected before the reply is sent
		assert.Contains(logged.String(), "level="+test.level+" msg=\"Handling request\"", test.statusCode)
		assert.Contains(logged.String(), "code="+strconv.Itoa(test.statusCode))
		logged.Reset()
		processor := server.traceProcessor
		processor.mux.Lock()
		forced := processor.selected1[traceID]
		processor.mux.Unlock()
		assert.NotEqual("", traceID)
		assert.Equal(test.forced, forced, test.statusCode)
	}
}

// TestConnector_PrivatePort checks that only the replicas of a microservice may call its endpoints on the private port.
func TestConnector_PrivatePort(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	const hostname = "private.port.connector"
	var handled atomic.Int32
	start := func(hostname string, serves bool) *Connector {
		con := New(hostname)
		if serves {
			count := func(w http.ResponseWriter, r *http.Request) error {
				handled.Add(1)
				return nil
			}
			err := con.Subscribe("One", count, sub.At("GET", ":127/one"), sub.Web())
			assert.NoError(err)
			err = con.Subscribe("All", count, sub.At("GET", ":127/all"), sub.Web(), sub.NoQueue())
			assert.NoError(err)
			err = con.Subscribe("AnyPort", count, sub.At("GET", ":0/any-port"), sub.Web())
			assert.NoError(err)
		}
		err := con.Startup(ctx)
		assert.NoError(err)
		t.Cleanup(func() { con.Shutdown(context.Background()) })
		return con
	}
	alpha, beta := start(hostname, true), start(hostname, true)
	stranger := start("stranger."+hostname, false)

	// The replicas, themselves included
	for _, u := range []string{"https://" + hostname + ":127/one", "https://" + beta.ID() + "." + hostname + ":127/one"} {
		handled.Store(0)
		_, err := alpha.Request(ctx, pub.GET(u))
		assert.NoError(err, u)
		assert.Equal(int32(1), handled.Load(), u)
	}
	handled.Store(0)
	for r := range alpha.Publish(ctx, pub.GET("https://"+hostname+":127/all")) {
		_, err := r.Get()
		assert.NoError(err)
	}
	assert.Equal(int32(2), handled.Load())

	// Another microservice, also if it claims to be a replica
	handled.Store(0)
	for _, u := range []string{"https://" + hostname + ":127/one", "https://" + beta.ID() + "." + hostname + ":127/one"} {
		_, err := stranger.Request(ctx, pub.GET(u), pub.Header(frame.HeaderFromHost, hostname))
		if assert.Error(err, u) {
			assert.Equal(http.StatusInternalServerError, errors.StatusCode(err), u)
			assert.Contains(err.Error(), "port 127 of '"+hostname+"' is private to its replicas")
			assert.Contains(err.Error(), stranger.Hostname())
		}
	}
	refused := 0
	for r := range stranger.Publish(ctx, pub.GET("https://"+hostname+":127/all")) {
		_, err := r.Get()
		assert.Equal(http.StatusInternalServerError, errors.StatusCode(err))
		refused++
	}
	assert.Equal(2, refused)
	assert.Zero(handled.Load())

	// A route on any port does not include it
	_, err := stranger.Request(ctx, pub.GET("https://"+hostname+":444/any-port"))
	assert.NoError(err)
	_, err = alpha.Request(ctx, pub.GET("https://"+hostname+":127/any-port"))
	assert.Equal(http.StatusNotFound, errors.StatusCode(err))

	// Nor is it in the OpenAPI document
	res, err := stranger.Request(ctx, pub.GET("https://"+hostname+":888/openapi.json"))
	if assert.NoError(err) {
		body, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Contains(string(body), "any-port")
		assert.NotContains(string(body), ":127")
	}
}

// TestConnector_PrivatePortOfAnotherHost checks that a microservice cannot subscribe to the private port of any host but
// its own.
func TestConnector_PrivatePortOfAnotherHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	handler := func(w http.ResponseWriter, r *http.Request) error { return nil }
	for _, route := range []string{"//other.host:127/sync", "//*:127/sync", "//all:127/sync"} {
		con := New("private.port.of.another.host.connector")
		err := con.Subscribe("Sync", handler, sub.At("POST", route), sub.Web())
		if assert.Error(err, route) {
			assert.Contains(err.Error(), "127")
		}
		assert.Error(con.Startup(t.Context()), route)
	}

	con := New("private.port.of.another.host.connector")
	assert.NoError(con.Subscribe("Relative", handler, sub.At("POST", ":127/relative"), sub.Web()))
	assert.NoError(con.Subscribe("OtherPort", handler, sub.At("POST", "//other.host:444/sync"), sub.Web()))
	assert.NoError(con.SetHostname("renamed.private.port.connector"))
	assert.NoError(con.Subscribe("Absolute", handler, sub.At("POST", "//renamed.private.port.connector:127/absolute"), sub.Web()))
	assert.Error(con.SetHostname("private.port.of.another.host.connector")) // An absolute route does not move along
}

func TestConnector_RenamedDefaultQueue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	// Two microservices that were created under the same hostname, and renamed after they subscribed
	plane := utils.RandomIdentifier(12)
	var counts [2]atomic.Int32
	for i := range counts {
		con := New("same.renamed.queue.connector")
		con.SetDeployment(TESTING)
		con.SetPlane(plane)
		err := con.Subscribe("OnEvent", func(w http.ResponseWriter, r *http.Request) error {
			counts[i].Add(1)
			return nil
		}, sub.At("POST", "//source.renamed.queue.connector:417/on-event"), sub.InboundEvent(struct{}{}, struct{}{}))
		assert.NoError(err)
		hostname := fmt.Sprintf("renamed%d.queue.connector", i)
		err = con.SetHostname(hostname)
		assert.NoError(err)
		for _, s := range con.Subscriptions() {
			assert.Equal(hostname, s.Queue)
		}
		err = con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}
	source := New("source.renamed.queue.connector")
	source.SetDeployment(TESTING)
	source.SetPlane(plane)
	err := source.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer source.Shutdown(ctx)

	// Each of them gets every event
	for range 10 {
		for r := range source.Publish(ctx, pub.POST("https://source.renamed.queue.connector:417/on-event")) {
			_, err := r.Get()
			assert.NoError(err)
		}
	}
	assert.Equal(int32(10), counts[0].Load())
	assert.Equal(int32(10), counts[1].Load())
}
