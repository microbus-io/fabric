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
	"fmt"
	"io"
	"iter"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/env"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/pub"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/testarossa"
)

func TestConnector_DecodeResponseError(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	const traceID = "0123456789abcdef0123456789abcdef"
	for _, test := range []struct {
		body      io.Reader
		code      int
		faultCode string
	}{
		{body: nil, code: http.StatusInternalServerError},
		{body: strings.NewReader("{}"), code: http.StatusInternalServerError},
		{body: strings.NewReader(`{"err":{"error":"failure"}}`), code: http.StatusInternalServerError},
		{body: strings.NewReader(`{"err":{"error":"failure","statusCode":409}}`), code: http.StatusConflict},
		{body: strings.NewReader(`{"err":{"error":"failure","statusCode":503,"faultCode":"severed"}}`), code: http.StatusServiceUnavailable, faultCode: "severed"},
		{body: strings.NewReader(`{"err":{"error":"failure","statusCode":404,"faultCode":"undelivered"}}`), code: http.StatusNotFound, faultCode: "undelivered"},
	} {
		err := errors.Convert(decodeResponseError(test.body, "GET /example", traceID))
		assert.Equal(test.code, err.StatusCode)
		assert.Equal(traceID, err.Trace)
		assert.Equal(test.faultCode, err.FaultCode)
	}

	// An error with a bad byte, half a surrogate pair or a name given twice is kept, rather than lost to the decoding
	for _, body := range []string{
		"{\"err\":{\"error\":\"bad \xff byte\",\"statusCode\":409}}",
		`{"err":{"error":"half \ud83d pair","statusCode":409}}`,
		`{"err":{"error":"first","error":"second","statusCode":409}}`,
	} {
		err := errors.Convert(decodeResponseError(strings.NewReader(body), "GET /example", traceID))
		assert.Equal(http.StatusConflict, err.StatusCode, body)
		assert.NotContains(err.Error(), "unparsable", body)
	}
}

func TestConnector_Echo(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.echo.connector")

	beta := New("beta.echo.connector")
	beta.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			body, err := io.ReadAll(r.Body)
			assert.NoError(err)
			_, err = w.Write(body)
			assert.NoError(err)
			return nil
		},
		sub.At("ANY", "echo"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Send message without a body
	response, err := alpha.GET(ctx, "https://beta.echo.connector/echo")
	assert.NoError(err)
	body, err := io.ReadAll(response.Body)
	assert.NoError(err)
	assert.Len(body, 0)

	// Send message and validate that it's echoed back
	response, err = alpha.POST(ctx, "https://beta.echo.connector/echo", []byte("Hello"))
	assert.NoError(err)
	body, err = io.ReadAll(response.Body)
	assert.NoError(err)
	assert.Equal([]byte("Hello"), body)

	// Send message to self and validate that it's echoed back
	response, err = beta.POST(ctx, "https://beta.echo.connector/echo", []byte("Hello"))
	assert.NoError(err)
	body, err = io.ReadAll(response.Body)
	assert.NoError(err)
	assert.Equal([]byte("Hello"), body)
}

// TestConnector_ExtensionSegments verifies that leading ext- segments play no part in routing, that an id- segment
// pins the request whatever ext- and loc- segments surround it, and that the handler sees the host as it was sent.
func TestConnector_ExtensionSegments(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.ext.segments.connector")

	beta := New("beta.ext.segments.connector")
	beta.Subscribe("Host",
		func(w http.ResponseWriter, r *http.Request) error {
			_, err := w.Write([]byte(r.Host))
			return err
		},
		sub.At("GET", "host"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	id := beta.ID()
	for _, host := range []string{
		"ext-conn1.beta.ext.segments.connector",
		"ext-conn1.ext-conn2.beta.ext.segments.connector",
		"ext-conn1." + id + ".beta.ext.segments.connector",
		id + ".ext-conn1.beta.ext.segments.connector",
		"loc-nowhere.ext-conn1." + id + ".beta.ext.segments.connector",
	} {
		response, err := alpha.GET(ctx, "https://"+host+"/host")
		if assert.NoError(err, host) {
			body, err := io.ReadAll(response.Body)
			assert.NoError(err)
			assert.Contains(string(body), host)
		}
	}

	// An ext- segment after the hostname has started is part of the hostname, which nothing serves
	_, err = alpha.GET(ctx, "https://beta.ext.segments.connector.ext-conn1/host")
	assert.Error(err)
}

func TestConnector_NotFound(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("not.found.connector")

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send message to nowhere
	response, err := con.POST(ctx, "https://not.found.connector/nowhere", []byte("Hello"))
	assert.Expect(
		err != nil, true,
		response, nil,
		errors.StatusCode(err), http.StatusNotFound,
	)
}

func TestConnector_SubjectTooLong(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("subject.too.long.connector")

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// A path that inflates the NATS subject past the cap is rejected before reaching the bus
	longPath := "/" + strings.Repeat("x", 1100)
	response, err := con.GET(ctx, "https://subject.too.long.connector"+longPath)
	assert.Expect(
		err != nil, true,
		response, nil,
		errors.StatusCode(err), http.StatusRequestURITooLong,
	)

	// A path within the cap is dispatched (and fails with 404, not 414)
	okPath := "/" + strings.Repeat("x", 100)
	_, err = con.GET(ctx, "https://subject.too.long.connector"+okPath)
	assert.Equal(http.StatusNotFound, errors.StatusCode(err))

	// A subscription whose subject exceeds the cap fails to activate
	err = con.Subscribe("TooLong", func(w http.ResponseWriter, r *http.Request) error {
		return nil
	}, sub.At("GET", longPath), sub.Web())
	assert.Error(err, "subject exceeds")
}

func TestConnector_Error(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.error.connector")

	beta := New("beta.error.connector")
	beta.Subscribe("Err",
		func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("pattern %s %d: %w", "XYZ", 123, errors.New("original error"),
				http.StatusBadRequest,
				"int", 888,
				"str", "ABC",
				"bool", true,
				"dur", time.Second,
				"time", time.Now(),
			)
		},
		sub.At("GET", "err"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Send message and validate that the error is received as sent
	_, err = alpha.GET(ctx, "https://beta.error.connector/err")
	assert.Error(err)
	tracedErr := errors.Convert(err)
	assert.Equal("pattern XYZ 123: original error", tracedErr.Error())
	assert.Equal(http.StatusBadRequest, tracedErr.StatusCode)
	assert.Equal(888.0, tracedErr.Properties["int"])
	assert.Equal("ABC", tracedErr.Properties["str"])
	assert.Equal(true, tracedErr.Properties["bool"])
	assert.Equal(float64(time.Second), tracedErr.Properties["dur"])
	_, parseErr := time.Parse(time.RFC3339, tracedErr.Properties["time"].(string))
	assert.NoError(parseErr)
}

func BenchmarkConnector_EchoSerial(b *testing.B) {
	ctx := context.Background()
	assert := testarossa.For(b)

	for _, sc := range []int{1, 0} {
		env.Push("MICROBUS_SHORT_CIRCUIT", strconv.Itoa(sc))
		defer env.Pop("MICROBUS_SHORT_CIRCUIT")
		scDesc := "ShortCircuit"
		if sc == 0 {
			scDesc = "NATS"
		}

		// Create the microservices anew for each transport, since a connector starts up once
		alpha := New("alpha.echo.serial.connector")
		var echoCount atomic.Int32
		var errCount atomic.Int32
		alpha.Subscribe("Echo",
			func(w http.ResponseWriter, r *http.Request) error {
				echoCount.Add(1)
				sz := 32 << 10
				if r.ContentLength > 0 {
					sz = int(r.ContentLength)
				}
				block := mem.Alloc(sz)
				for {
					n, err := io.ReadFull(r.Body, (*block)[:sz])
					if n == 0 || err == io.EOF {
						break
					}
					if err != nil {
						errCount.Add(1)
					}
					w.Write((*block)[:n])
				}
				mem.Free(block)
				r.Body.Close()
				return nil
			},
			sub.At("POST", "echo"),
			sub.Web(),
		)

		beta := New("beta.echo.serial.connector")

		b.Run(scDesc, func(b *testing.B) {
			// Startup the microservice
			err := alpha.Startup(ctx)
			assert.NoError(err)
			err = beta.Startup(ctx)
			assert.NoError(err)

			for _, kb := range []int{0, 1, 16, 256, 1024 - 64} {
				b.Run(strconv.Itoa(kb)+"KB", func(b *testing.B) {
					assert := testarossa.For(b)
					errCount.Store(0)
					echoCount.Store(0)
					var payload []byte
					if kb > 0 {
						payload = []byte(utils.RandomIdentifier(kb << 10))
					}
					b.ResetTimer()
					for b.Loop() {
						res, err := beta.POST(ctx, "https://alpha.echo.serial.connector/echo", payload)
						if err != nil {
							errCount.Add(1)
						}
						if res != nil && res.Body != nil {
							block := mem.Alloc(int(res.ContentLength))
							buf := bytes.NewBuffer(*block)
							io.Copy(buf, res.Body)
							mem.Free(block)
						}
					}
					b.StopTimer()
					assert.Zero(errCount.Load())
					assert.Equal(b.N, int(echoCount.Load()))
				})
			}

			alpha.Shutdown(ctx)
			beta.Shutdown(ctx)
		})
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_EchoSerial/ShortCircuit/0KB-10     	   96007	     11909 ns/op	    8232 B/op	     140 allocs/op
	// BenchmarkConnector_EchoSerial/ShortCircuit/1KB-10     	   94502	     12669 ns/op	    9481 B/op	     152 allocs/op
	// BenchmarkConnector_EchoSerial/ShortCircuit/16KB-10    	   72182	     16890 ns/op	   27124 B/op	     152 allocs/op
	// BenchmarkConnector_EchoSerial/ShortCircuit/256KB-10   	   20193	     59984 ns/op	  303974 B/op	     154 allocs/op
	// BenchmarkConnector_EchoSerial/ShortCircuit/960KB-10   	    9333	    110925 ns/op	 1094017 B/op	     155 allocs/op
	// BenchmarkConnector_EchoSerial/NATS/0KB-10             	    9336	    124917 ns/op	   15056 B/op	     233 allocs/op
	// BenchmarkConnector_EchoSerial/NATS/1KB-10             	    9142	    126795 ns/op	   18707 B/op	     247 allocs/op
	// BenchmarkConnector_EchoSerial/NATS/16KB-10            	    7446	    162489 ns/op	   81983 B/op	     250 allocs/op
	// BenchmarkConnector_EchoSerial/NATS/256KB-10           	    2427	    497678 ns/op	 1253900 B/op	     261 allocs/op
	// BenchmarkConnector_EchoSerial/NATS/960KB-10           	    1002	   1175914 ns/op	 3858598 B/op	     267 allocs/op
}

func BenchmarkConnector_EchoSerialHTTP(b *testing.B) {
	// No parallel - starting web server
	assert := testarossa.For(b)

	// Create the web server
	var echoCount atomic.Int32
	var errCount atomic.Int32
	httpServer := &http.Server{
		Addr: ":5555",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			echoCount.Add(1)
			body, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				errCount.Add(1)
			}
			w.Write(body)
		}),
	}
	go httpServer.ListenAndServe()
	defer httpServer.Close()

	for _, kb := range []int{0, 1, 16, 256, 1024 - 64} {
		b.Run(strconv.Itoa(kb)+"KB", func(b *testing.B) {
			errCount.Store(0)
			echoCount.Store(0)
			payload := []byte(utils.RandomIdentifier(kb << 10))
			b.ResetTimer()
			for b.Loop() {
				var payloadReader io.Reader
				if kb > 0 {
					payloadReader = bytes.NewReader(payload)
				}
				res, err := http.Post("http://127.0.0.1:5555/", "", payloadReader)
				if err != nil {
					errCount.Add(1)
				}
				if res != nil && res.Body != nil {
					block := mem.Alloc(int(res.ContentLength))
					buf := bytes.NewBuffer(*block)
					io.Copy(buf, res.Body)
					mem.Free(block)
					res.Body.Close()
				}
			}
			b.StopTimer()
			assert.Zero(errCount.Load())
			assert.Equal(b.N, int(echoCount.Load()))
		})
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_EchoSerialHTTP/0KB-10         	   29139	     39602 ns/op	    6002 B/op	      62 allocs/op
	// BenchmarkConnector_EchoSerialHTTP/1KB-10         	   27632	     43538 ns/op	   12467 B/op	      84 allocs/op
	// BenchmarkConnector_EchoSerialHTTP/16KB-10        	   10000	    101181 ns/op	  156075 B/op	     111 allocs/op
	// BenchmarkConnector_EchoSerialHTTP/256KB-10       	    2814	    424454 ns/op	 2307765 B/op	     140 allocs/op
	// BenchmarkConnector_EchoSerialHTTP/960KB-10       	    1328	    905384 ns/op	 7419094 B/op	     155 allocs/op
}

func BenchmarkConnector_SerialChain(b *testing.B) {
	for _, sc := range []int{1, 0} {
		env.Push("MICROBUS_SHORT_CIRCUIT", strconv.Itoa(sc))
		defer env.Pop("MICROBUS_SHORT_CIRCUIT")
		scDesc := "ShortCircuit"
		if sc == 0 {
			scDesc = "NATS"
		}
		b.Run(scDesc, func(b *testing.B) {
			for _, kb := range []int{0, 1, 16, 256, 1024 - 64} {
				b.Run(strconv.Itoa(kb)+"KB", func(b *testing.B) {
					serialChain(b, kb<<10)
				})
			}
		})
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_SerialChain/ShortCircuit/0KB-10     	    8552	    138005 ns/op	   78370 B/op	    1438 allocs/op
	// BenchmarkConnector_SerialChain/ShortCircuit/1KB-10     	    7393	    161923 ns/op	  124542 B/op	    1504 allocs/op
	// BenchmarkConnector_SerialChain/ShortCircuit/16KB-10    	    3991	    299136 ns/op	  823003 B/op	    1517 allocs/op
	// BenchmarkConnector_SerialChain/ShortCircuit/256KB-10   	     958	   1053469 ns/op	11707859 B/op	    1543 allocs/op
	// BenchmarkConnector_SerialChain/ShortCircuit/960KB-10   	     710	   1465405 ns/op	12669310 B/op	    1513 allocs/op
	// BenchmarkConnector_SerialChain/NATS/0KB-10             	     915	   1300616 ns/op	  156600 B/op	    2420 allocs/op
	// BenchmarkConnector_SerialChain/NATS/1KB-10             	     752	   1350357 ns/op	  213458 B/op	    2541 allocs/op
	// BenchmarkConnector_SerialChain/NATS/16KB-10            	     542	   1943614 ns/op	 1224985 B/op	    2631 allocs/op
	// BenchmarkConnector_SerialChain/NATS/256KB-10           	     177	   5752736 ns/op	17261974 B/op	    2741 allocs/op
	// BenchmarkConnector_SerialChain/NATS/960KB-10           	      61	  18121212 ns/op	57571406 B/op	    4227 allocs/op
}

func serialChain(b *testing.B, payloadSize int) {
	assert := testarossa.For(b)
	ctx := context.Background()

	// Create the microservice
	con := New("serial.chain.connector")
	var echoCount atomic.Int32
	con.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			if frame.Of(r).CallDepth() < 10 {
				// Go one level deeper
				res, err := con.POST(r.Context(), "https://serial.chain.connector/echo", r.Body)
				if err != nil {
					return errors.Trace(err)
				}
				if res.Body != nil {
					block := mem.Alloc(int(res.ContentLength))
					buf := bytes.NewBuffer(*block)
					io.Copy(buf, res.Body)
					w.Write(buf.Bytes())
					mem.Free(block)
				}
			} else {
				// Echo back the request
				echoCount.Add(1)
				block := mem.Alloc(int(r.ContentLength))
				buf := bytes.NewBuffer(*block)
				io.Copy(buf, r.Body)
				w.Write(buf.Bytes())
				mem.Free(block)
			}
			return nil
		},
		sub.At("POST", "echo"),
		sub.Web(),
	)

	// Startup the microservice
	con.Startup(ctx)
	defer con.Shutdown(ctx)

	var errCount atomic.Int32
	echoCount.Store(0)
	payload := []byte(utils.RandomIdentifier(payloadSize))
	b.ResetTimer()
	for b.Loop() {
		res, err := con.POST(ctx, "https://serial.chain.connector/echo", payload)
		if err != nil {
			errCount.Add(1)
		}
		if res != nil && res.Body != nil {
			block := mem.Alloc(int(res.ContentLength))
			buf := bytes.NewBuffer(*block)
			io.Copy(buf, res.Body)
			mem.Free(block)
		}
	}
	b.StopTimer()
	assert.Zero(errCount.Load())
	assert.Equal(b.N, int(echoCount.Load()))
}

func BenchmarkConnector_EchoParallelNATS(b *testing.B) {
	env.Push("MICROBUS_SHORT_CIRCUIT", "0")
	defer env.Pop("MICROBUS_SHORT_CIRCUIT")
	for _, concurrency := range []int{100, 1000, 10000} {
		b.Run(strconv.Itoa(concurrency), func(b *testing.B) {
			for _, kb := range []int{0, 1, 16, 256, 1024 - 64} {
				b.Run(strconv.Itoa(kb)+"KB", func(b *testing.B) {
					echoParallel(b, concurrency, kb<<10)
				})
			}
		})
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_EchoParallelNATS/100/0KB-10     	   59695	     19347 ns/op	   14232 B/op	     242 allocs/op
	// BenchmarkConnector_EchoParallelNATS/100/1KB-10     	   49276	     20920 ns/op	   17872 B/op	     249 allocs/op
	// BenchmarkConnector_EchoParallelNATS/100/16KB-10    	   35426	     30551 ns/op	   72559 B/op	     250 allocs/op
	// BenchmarkConnector_EchoParallelNATS/100/256KB-10   	    6244	    183513 ns/op	  898301 B/op	     250 allocs/op
	// BenchmarkConnector_EchoParallelNATS/100/960KB-10   	    1514	    722379 ns/op	 3117985 B/op	     250 allocs/op
	// BenchmarkConnector_EchoParallelNATS/1000/0KB-10    	  110432	     10726 ns/op	   14044 B/op	     242 allocs/op
	// BenchmarkConnector_EchoParallelNATS/1000/1KB-10    	   88454	     11390 ns/op	   17444 B/op	     249 allocs/op
	// BenchmarkConnector_EchoParallelNATS/1000/16KB-10   	   59472	     19346 ns/op	   70074 B/op	     249 allocs/op
	// BenchmarkConnector_EchoParallelNATS/1000/256KB-10  	    5665	    195763 ns/op	  918751 B/op	     249 allocs/op
	// BenchmarkConnector_EchoParallelNATS/1000/960KB-10  	    1594	    866156 ns/op	 3619096 B/op	     251 allocs/op
	// BenchmarkConnector_EchoParallelNATS/10000/0KB-10   	  120158	      9422 ns/op	   14046 B/op	     242 allocs/op
	// BenchmarkConnector_EchoParallelNATS/10000/1KB-10   	  110713	     10119 ns/op	   17623 B/op	     249 allocs/op
	// BenchmarkConnector_EchoParallelNATS/10000/16KB-10  	   56052	     21480 ns/op	   72994 B/op	     250 allocs/op
	// BenchmarkConnector_EchoParallelNATS/10000/256KB-10 	    5626	    288611 ns/op	 1304787 B/op	     252 allocs/op
	// BenchmarkConnector_EchoParallelNATS/10000/960KB-10 	    1402	    741374 ns/op	 3914731 B/op	     252 allocs/op
}

func BenchmarkConnector_EchoParallelShortCircuit(b *testing.B) {
	env.Push("MICROBUS_SHORT_CIRCUIT", "1")
	defer env.Pop("MICROBUS_SHORT_CIRCUIT")
	for _, concurrency := range []int{100, 1000, 10000} {
		b.Run(strconv.Itoa(concurrency), func(b *testing.B) {
			for _, kb := range []int{0, 1, 16, 256, 1024 - 64} {
				b.Run(strconv.Itoa(kb)+"KB", func(b *testing.B) {
					echoParallel(b, concurrency, kb<<10)
				})
			}
		})
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_EchoParallelShortCircuit/100/0KB-10     	  135435	      8775 ns/op	    7548 B/op	     135 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/100/1KB-10     	   91471	     11961 ns/op	   15931 B/op	     161 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/100/16KB-10    	   55020	     19815 ns/op	  125466 B/op	     162 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/100/256KB-10   	   24858	     41754 ns/op	 1852003 B/op	     162 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/100/960KB-10   	   30968	     36537 ns/op	 1051782 B/op	     155 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/1000/0KB-10    	  180338	      6565 ns/op	    8423 B/op	     150 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/1000/1KB-10    	  153175	      7736 ns/op	   15857 B/op	     161 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/1000/16KB-10   	   77114	     14116 ns/op	  125330 B/op	     161 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/1000/256KB-10  	   32976	     33442 ns/op	 1851825 B/op	     161 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/1000/960KB-10  	   43832	     27346 ns/op	 1013508 B/op	     155 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/10000/0KB-10   	  181414	      6494 ns/op	    8451 B/op	     150 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/10000/1KB-10   	  150331	      7381 ns/op	   15875 B/op	     161 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/10000/16KB-10  	   76665	     14356 ns/op	  125368 B/op	     161 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/10000/256KB-10 	   23038	     48433 ns/op	 1852014 B/op	     163 allocs/op
	// BenchmarkConnector_EchoParallelShortCircuit/10000/960KB-10 	   36306	     32730 ns/op	 1007266 B/op	     156 allocs/op
}

func echoParallel(b *testing.B, concurrency int, payloadSize int) {
	assert := testarossa.For(b)
	ctx := context.Background()
	if concurrency <= 0 || concurrency > b.N {
		concurrency = b.N
	}

	// Create the microservice
	alpha := New("alpha.echo.parallel.connector")
	var echoCount atomic.Int32
	var errCount atomic.Int32
	alpha.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			echoCount.Add(1)
			block := mem.Alloc(int(r.ContentLength))
			buf := bytes.NewBuffer(*block)
			io.Copy(buf, r.Body)
			w.Write(buf.Bytes())
			mem.Free(block)
			return nil
		},
		sub.At("ANY", "echo"),
		sub.Web(),
	)

	beta := New("beta.echo.parallel.connector")
	beta.ackTimeout = time.Second

	// Startup the microservice
	alpha.Startup(ctx)
	defer alpha.Shutdown(ctx)
	beta.Startup(ctx)
	defer beta.Shutdown(ctx)

	var payload []byte
	if payloadSize > 0 {
		payload = []byte(utils.RandomIdentifier(payloadSize))
	}
	var wg sync.WaitGroup
	wg.Add(b.N)
	b.ResetTimer()
	for i := range concurrency {
		tot := b.N / concurrency
		if i < b.N%concurrency {
			tot++
		} // do remainder
		go func() {
			for range tot {
				var err error
				var res *http.Response
				res, err = beta.POST(ctx, "https://alpha.echo.parallel.connector/echo", payload)
				if err != nil {
					errCount.Add(1)
				}
				if res != nil && res.Body != nil {
					block := mem.Alloc(int(res.ContentLength))
					buf := bytes.NewBuffer(*block)
					io.Copy(buf, res.Body)
					mem.Free(block)
				}
				wg.Done()
			}
		}()
	}
	wg.Wait()
	b.StopTimer()
	assert.Zero(errCount.Load())
	assert.Equal(b.N, int(echoCount.Load()))
}

func BenchmarkConnector_EchoParallelHTTP(b *testing.B) {
	for _, concurrency := range []int{100, 1000} {
		b.Run(strconv.Itoa(concurrency), func(b *testing.B) {
			for _, kb := range []int{0, 1, 16, 256, 1024 - 64} {
				b.Run(strconv.Itoa(kb)+"KB", func(b *testing.B) {
					echoParallelHTTP(b, concurrency, kb<<10)
				})
			}
		})
	}

	// goos: darwin
	// goarch: arm64
	// pkg: github.com/microbus-io/fabric/connector
	// cpu: Apple M1 Pro
	// BenchmarkConnector_EchoParallelHTTP/100/0KB-10     	   39246	     70404 ns/op	   10326 B/op	      87 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/100/1KB-10     	    1731	    735920 ns/op	   22520 B/op	     179 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/100/16KB-10    	    1590	    809513 ns/op	   37576 B/op	     184 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/100/256KB-10   	    1228	   1027616 ns/op	   57610 B/op	     185 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/100/960KB-10   	     990	   1031351 ns/op	   59558 B/op	     199 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/1000/0KB-10    	    1249	    828319 ns/op	   21197 B/op	     141 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/1000/1KB-10    	   18120	    193431 ns/op	   21159 B/op	     171 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/1000/16KB-10   	   17271	    202879 ns/op	   34985 B/op	     175 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/1000/256KB-10  	    1176	    932505 ns/op	   70952 B/op	     187 allocs/op
	// BenchmarkConnector_EchoParallelHTTP/1000/960KB-10  	    1027	   1063508 ns/op	  161415 B/op	     204 allocs/op
}

func echoParallelHTTP(b *testing.B, concurrency int, payloadSize int) {
	assert := testarossa.For(b)
	ctx := context.Background()
	if concurrency <= 0 || concurrency > b.N {
		concurrency = b.N
	}
	// Create the web server
	var echoCount atomic.Int32
	var errCount atomic.Int32
	httpServer := &http.Server{
		Addr: ":5555",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			echoCount.Add(1)
			block := mem.Alloc(int(r.ContentLength))
			buf := bytes.NewBuffer(*block)
			io.Copy(buf, r.Body)
			w.Write(buf.Bytes())
			mem.Free(block)
			r.Body.Close()
		}),
	}
	go httpServer.ListenAndServe()
	defer httpServer.Shutdown(ctx)

	payload := []byte(utils.RandomIdentifier(payloadSize))
	var wg sync.WaitGroup
	wg.Add(b.N)
	b.ResetTimer()
	for i := range concurrency {
		tot := b.N / concurrency
		if i < b.N%concurrency {
			tot++
		} // do remainder
		go func() {
			for range tot {
				var err error
				var res *http.Response
				if payloadSize > 0 {
					res, err = http.Post("http://127.0.0.1:5555/", "", bytes.NewReader(payload))
				} else {
					res, err = http.Get("http://127.0.0.1:5555/")
				}
				if err != nil {
					errCount.Add(1)
				}
				if res != nil && res.Body != nil {
					block := mem.Alloc(int(res.ContentLength))
					buf := bytes.NewBuffer(*block)
					io.Copy(buf, res.Body)
					mem.Free(block)
					res.Body.Close()
				}
				wg.Done()
			}
		}()
	}
	wg.Wait()
	b.StopTimer()
	assert.Zero(errCount.Load())
	assert.Equal(b.N, int(echoCount.Load()))
}

func TestConnector_EchoParallelCapacity(t *testing.T) {
	// No parallel
	t.Skip() // Dependent on strength of CPU running the test
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	alpha := New("alpha.echo.parallel.capacity.connector")
	var echoCount atomic.Int32
	alpha.Subscribe("Echo",
		func(w http.ResponseWriter, r *http.Request) error {
			echoCount.Add(1)
			body, _ := io.ReadAll(r.Body)
			w.Write(body)
			return nil
		},
		sub.At("POST", "echo"),
		sub.Web(),
	)

	beta := New("beta.echo.parallel.capacity.connector")

	// Startup the microservice
	alpha.Startup(ctx)
	defer alpha.Shutdown(ctx)
	beta.Startup(ctx)
	defer beta.Shutdown(ctx)

	// Goroutines can take as much as 1s to start in very high load situations or slow CPUs
	n := 10000
	var wg sync.WaitGroup
	wg.Add(n)
	t0 := time.Now()
	var totalTime atomic.Int64
	var maxTime atomic.Int32
	var errCount atomic.Int32
	for range n {
		go func() {
			tts := int(time.Since(t0).Milliseconds())
			totalTime.Add(int64(tts))
			currentMax := maxTime.Load()
			if int32(tts) > currentMax {
				maxTime.Store(int32(tts))
			}
			res, err := beta.POST(ctx, "https://alpha.echo.parallel.capacity.connector/echo", []byte("Hello"))
			if err != nil {
				errCount.Add(1)
			}
			if res != nil && res.Body != nil {
				io.ReadAll(res.Body)
				res.Body.Close()
			}
			wg.Done()
		}()
	}
	wg.Wait()
	avgTime := totalTime.Load() / int64(n)
	assert.Zero(errCount.Load())
	assert.Equal(int32(n), echoCount.Load())
	assert.True(avgTime <= 250, avgTime)                // 250ms
	assert.True(maxTime.Load() <= 1000, maxTime.Load()) // 1 sec

	// On 2021 MacBook M1 Pro 16":
	// n=10000 avg=56 max=133
	// n=20000 avg=148 max=308 ackTimeout=1s
	// n=40000 avg=318 max=569 ackTimeout=1s
	// n=60000 avg=501 max=935 ackTimeout=1s
}

func TestConnector_QueryArgs(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	con := New("query.args.connector")
	con.Subscribe("Arg",
		func(w http.ResponseWriter, r *http.Request) error {
			arg := r.URL.Query().Get("arg")
			assert.Equal("not_empty", arg)
			return nil
		},
		sub.At("GET", "arg"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send request with a query argument
	_, err = con.GET(ctx, "https://query.args.connector/arg?arg=not_empty")
	assert.NoError(err)
}

func TestConnector_LoadBalancing(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.load.balancing.connector")

	count1 := int32(0)
	count2 := int32(0)

	beta1 := New("beta.load.balancing.connector")
	beta1.Subscribe("Lb",
		func(w http.ResponseWriter, r *http.Request) error {
			atomic.AddInt32(&count1, 1)
			return nil
		},
		sub.At("GET", "lb"),
		sub.Web(),
	)

	beta2 := New("beta.load.balancing.connector")
	beta2.Subscribe("Lb",
		func(w http.ResponseWriter, r *http.Request) error {
			atomic.AddInt32(&count2, 1)
			return nil
		},
		sub.At("GET", "lb"),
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

	// Send messages
	var wg sync.WaitGroup
	for range 256 {
		wg.Add(1)
		go func() {
			_, err := alpha.GET(ctx, "https://beta.load.balancing.connector/lb")
			assert.NoError(err)
			wg.Done()
		}()
	}
	wg.Wait()

	// The requests should be more or less evenly distributed among the server microservices
	assert.Equal(int32(256), count1+count2)
	assert.True(count1 > 64, count1)
	assert.True(count2 > 64, count2)
}

func TestConnector_Concurrent(t *testing.T) {
	// No parallel
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.concurrent.connector")

	beta := New("beta.concurrent.connector")
	beta.Subscribe("Wait",
		func(w http.ResponseWriter, r *http.Request) error {
			ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
			time.Sleep(time.Millisecond * time.Duration(ms))
			return nil
		},
		sub.At("GET", "wait"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Send messages
	var wg sync.WaitGroup
	for i := 50; i <= 500; i += 50 {
		i := i
		wg.Add(1)
		go func() {
			start := time.Now()
			_, err := alpha.GET(ctx, "https://beta.concurrent.connector/wait?ms="+strconv.Itoa(i))
			end := time.Now()
			assert.NoError(err)
			dur := start.Add(time.Millisecond * time.Duration(i)).Sub(end)
			assert.True(dur.Abs() <= time.Millisecond*49)
			wg.Done()
		}()
	}
	wg.Wait()
}

func TestConnector_CallDepth(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()
	depth := 0

	// Create the microservice
	con := New("call.depth.connector")
	con.maxCallDepth = 8
	con.Subscribe("Next",
		func(w http.ResponseWriter, r *http.Request) error {
			depth++

			step, _ := strconv.Atoi(r.URL.Query().Get("step"))
			assert.Equal(depth, step)
			assert.Equal(depth, frame.Of(r).CallDepth())

			_, err := con.GET(r.Context(), "https://call.depth.connector/next?step="+strconv.Itoa(step+1))
			assert.Error(err)
			assert.Contains(err.Error(), "call depth overflow")
			assert.Equal(http.StatusLoopDetected, errors.StatusCode(err))
			return errors.Trace(err)
		},
		sub.At("GET", "next"),
		sub.Web(),
	)

	// Startup the microservices
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	_, err = con.GET(ctx, "https://call.depth.connector/next?step=1")
	assert.Error(err)
	assert.Contains(err.Error(), "call depth overflow")
	assert.Equal(http.StatusLoopDetected, errors.StatusCode(err))
	assert.Equal(con.maxCallDepth, depth)
}

func TestConnector_TimeoutDrawdown(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()
	// depth is incremented from the handler goroutine and read from the test goroutine.
	// atomic.Int32 avoids a Go memory model race that would trip -race.
	var depth atomic.Int32

	// Create the microservice
	con := New("timeout.drawdown.connector")
	con.Subscribe("Next",
		func(w http.ResponseWriter, r *http.Request) error {
			depth.Add(1)
			_, err := con.GET(r.Context(), "https://timeout.drawdown.connector/next")
			return errors.Trace(err)
		},
		sub.At("GET", "next"),
		sub.Web(),
	)

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)
	con.networkRoundtrip = 100 * time.Millisecond
	budget := con.timeBudgetMargin() * 8 // Each hop takes the margin

	budgetedCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	_, err = con.Request(
		budgetedCtx,
		pub.GET("https://timeout.drawdown.connector/next"),
	)
	assert.Error(err)
	assert.Equal(http.StatusGatewayTimeout, errors.Convert(err).StatusCode)
	assert.Equal("", errors.FaultCode(err))
	d := int(depth.Load())
	assert.True(d >= 7 && d <= 8, "%d", d)
}

func TestConnector_TimeoutReachesCaller(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("timeout.reaches.caller.connector")
	var calls atomic.Int32
	con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			<-r.Context().Done()
			time.Sleep(15 * time.Millisecond) // A handler that takes a while to return once its budget ran out
			return r.Context().Err()
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// The handler's 504 reaches the caller before the caller times out on its own
	budgetedCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, err = con.Request(budgetedCtx, pub.GET("https://timeout.reaches.caller.connector/slow"))
	assert.Error(err)
	assert.Equal(http.StatusGatewayTimeout, errors.Convert(err).StatusCode)
	assert.Equal("", errors.FaultCode(err))

	// A budget that is the margin, once rounded down to whole milliseconds, is refused before it is sent
	calls.Store(0)
	budgetedCtx, cancel = context.WithTimeout(ctx, con.timeBudgetMargin()+time.Millisecond/2)
	defer cancel()
	_, err = con.Request(budgetedCtx, pub.GET("https://timeout.reaches.caller.connector/slow"))
	assert.Error(err)
	assert.Equal(http.StatusGatewayTimeout, errors.Convert(err).StatusCode)
	assert.Equal("", errors.FaultCode(err))
	assert.Zero(calls.Load())
}

func TestConnector_TimeoutContext(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)
	ctx := t.Context()

	// Create the microservice
	con := New("timeout.context.connector")
	var deadline time.Time
	con.Subscribe("Ok",
		func(w http.ResponseWriter, r *http.Request) error {
			deadline, _ = r.Context().Deadline()
			return nil
		},
		sub.At("GET", "ok"),
		sub.Web(),
	)

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	ctx, cancel := context.WithTimeout(ctx, time.Second*10)
	defer cancel()
	_, err = con.Request(
		ctx,
		pub.GET("https://timeout.context.connector/ok"),
	)
	if assert.NoError(err) {
		assert.False(deadline.IsZero())
		assert.True(time.Until(deadline) > time.Second*8, time.Until(deadline))
	}
}

func TestConnector_TimeoutNotFound(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("timeout.not.found.connector")

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Set a time budget in the request
	shortCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	t0 := time.Now()
	_, err = con.Request(
		shortCtx,
		pub.GET("https://timeout.not.found.connector/nowhere"),
	)
	dur := time.Since(t0)
	assert.Error(err)
	assert.True(dur >= con.ackTimeout && dur < con.ackTimeout+time.Second)

	// Use the default time budget
	t0 = time.Now()
	_, err = con.Request(
		ctx,
		pub.GET("https://timeout.not.found.connector/nowhere"),
	)
	dur = time.Since(t0)
	assert.Error(err)
	assert.Equal(http.StatusNotFound, errors.Convert(err).StatusCode)
	assert.Equal("undelivered", errors.FaultCode(err))
	assert.True(dur >= con.ackTimeout && dur < con.ackTimeout+time.Second)
}

func TestConnector_TimeoutSlow(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservice
	con := New("timeout.slow.connector")
	con.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			time.Sleep(time.Second)
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Shorten the timeout using a ctx with timeout
	t0 := time.Now() // Before the deadline is set, or the request can take less than 500ms from here
	shortCtx, cancel := context.WithTimeout(ctx, time.Millisecond*500)
	defer cancel()
	_, err = con.Request(
		shortCtx,
		pub.GET("https://timeout.slow.connector/slow"),
	)
	dur := time.Since(t0)
	assert.True(dur >= 500*time.Millisecond && dur < 600*time.Millisecond, dur)
	assert.Error(err)

	// Shorten the timeout using a pub option: Request
	t0 = time.Now()
	_, err = con.Request(
		ctx,
		pub.GET("https://timeout.slow.connector/slow"),
		pub.Timeout(time.Millisecond*500),
	)
	dur = time.Since(t0)
	assert.True(dur >= 500*time.Millisecond && dur < 600*time.Millisecond, dur)
	assert.Error(err)

	// Shorten the timeout using a pub option: Publish
	t0 = time.Now()
	q := con.Publish(
		ctx,
		pub.GET("https://timeout.slow.connector/slow"),
		pub.Timeout(time.Millisecond*500),
	)
	for qi := range q {
		_, err = qi.Get()
	}
	dur = time.Since(t0)
	assert.True(dur >= 500*time.Millisecond && dur < 600*time.Millisecond, dur)
	assert.Error(err)
}

func TestConnector_ContextTimeout(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("context.timeout.connector")

	// done signals the handler observed its context being cancelled and finished.
	// Synchronizing via a channel avoids the race where the test thread's con.Request
	// returns (its context timed out) before the handler goroutine has finished.
	done := make(chan struct{})
	con.Subscribe("Timeout",
		func(w http.ResponseWriter, r *http.Request) error {
			<-r.Context().Done()
			close(done)
			return r.Context().Err()
		},
		sub.At("GET", "timeout"),
		sub.Web(),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	shortCtx, cancel := context.WithTimeout(con.Lifetime(), time.Second)
	defer cancel()
	_, err = con.Request(
		shortCtx,
		pub.GET("https://context.timeout.connector/timeout"),
	)
	assert.Error(err)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not observe context cancellation")
	}
}

func TestConnector_Multicast(t *testing.T) {
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	noqueue1 := New("multicast.connector")
	noqueue1.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("noqueue1"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)

	noqueue2 := New("multicast.connector")
	noqueue2.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("noqueue2"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)

	named1 := New("multicast.connector")
	named1.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("named1"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.Queue("MyQueue"),
	)

	named2 := New("multicast.connector")
	named2.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("named2"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.Queue("MyQueue"),
	)

	def1 := New("multicast.connector")
	def1.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("def1"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.DefaultQueue(),
	)

	def2 := New("multicast.connector")
	def2.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("def2"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.DefaultQueue(),
	)

	// Startup the microservices
	for _, i := range []*Connector{noqueue1, noqueue2, named1, named2, def1, def2} {
		err := i.Startup(ctx)
		assert.NoError(err)
		defer i.Shutdown(ctx)
	}

	// Make the first request
	client := named1
	ackTimeout := client.ackTimeout
	t0 := time.Now()
	responded := map[string]bool{}
	ch := client.Publish(ctx, pub.GET("https://multicast.connector/cast"), pub.Multicast())
	for i := range ch {
		res, err := i.Get()
		if assert.NoError(err) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			responded[string(body)] = true
		}
	}
	firstDur := time.Since(t0)
	assert.True(firstDur >= ackTimeout && firstDur < ackTimeout+time.Second)
	assert.Len(responded, 4)
	assert.True(responded["noqueue1"])
	assert.True(responded["noqueue2"])
	assert.True(responded["named1"] || responded["named2"])
	assert.False(responded["named1"] && responded["named2"])
	assert.True(responded["def1"] || responded["def2"])
	assert.False(responded["def1"] && responded["def2"])

	// Second request should be faster due to the known-responders optimization (skips the
	// ack wait). Comparing against the first request's duration is more robust than against
	// ackTimeout directly: under load the absolute clock can drift, but the relative
	// ordering still demonstrates the optimization is working.
	t0 = time.Now()
	responded = map[string]bool{}
	ch = client.Publish(ctx, pub.GET("https://multicast.connector/cast"), pub.Multicast())
	for i := range ch {
		res, err := i.Get()
		if assert.NoError(err) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			responded[string(body)] = true
		}
	}
	dur := time.Since(t0)
	assert.True(dur < firstDur)
	assert.Len(responded, 4)
	assert.True(responded["noqueue1"])
	assert.True(responded["noqueue2"])
	assert.True(responded["named1"] || responded["named2"])
	assert.False(responded["named1"] && responded["named2"])
	assert.True(responded["def1"] || responded["def2"])
	assert.False(responded["def1"] && responded["def2"])
}

func TestConnector_MulticastPartialTimeout(t *testing.T) {
	// No parallel - Time sensitive
	assert := testarossa.For(t)

	ctx := t.Context()
	delay := time.Millisecond * 500

	// Create the microservices
	slow := New("multicast.partial.timeout.connector")
	slow.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			time.Sleep(delay * 2)
			w.Write([]byte("slow"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)

	fast := New("multicast.partial.timeout.connector")
	fast.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("fast"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)

	tooSlow := New("multicast.partial.timeout.connector")
	tooSlow.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			time.Sleep(delay * 4)
			w.Write([]byte("too slow"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)

	// Startup the microservice
	err := slow.Startup(ctx)
	assert.NoError(err)
	defer slow.Shutdown(ctx)
	err = fast.Startup(ctx)
	assert.NoError(err)
	defer fast.Shutdown(ctx)
	err = tooSlow.Startup(ctx)
	assert.NoError(err)
	defer tooSlow.Shutdown(ctx)

	// Send the message
	shortCtx, cancel := context.WithTimeout(ctx, delay*3)
	defer cancel()
	var respondedOK, respondedErr int
	t0 := time.Now()
	q := slow.Publish(
		shortCtx,
		pub.GET("https://multicast.partial.timeout.connector/cast"),
		pub.Multicast(),
	)
	assert.True(time.Since(t0) < delay) // Should return instantly
	for qi := range q {
		res, err := qi.Get()
		if err == nil {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.True(string(body) == "fast" || string(body) == "slow")
			respondedOK++
		} else {
			assert.Equal(http.StatusGatewayTimeout, errors.Convert(err).StatusCode)
			assert.Equal("", errors.FaultCode(err))
			respondedErr++
		}
	}
	assert.True(time.Since(t0) > delay*2) // Should wait for slower response
	assert.Equal(2, respondedOK)
	assert.Equal(1, respondedErr)
}

func TestConnector_MulticastError(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	bad := New("multicast.error.connector")
	bad.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("bad situation")
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)

	good := New("multicast.error.connector")
	good.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte("good situation"))
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)

	// Startup the microservice
	err := bad.Startup(ctx)
	assert.NoError(err)
	defer bad.Shutdown(ctx)
	err = good.Startup(ctx)
	assert.NoError(err)
	defer good.Shutdown(ctx)

	// Send the message
	var countErrs, countOKs int
	t0 := time.Now()
	ch := bad.Publish(ctx, pub.GET("https://multicast.error.connector/cast"), pub.Multicast())
	for i := range ch {
		res, err := i.Get()
		if err != nil {
			countErrs++
			// The error comes with the response it was decoded from, which names its responder
			assert.Equal(bad.ID(), frame.Of(res).FromID())
			assert.Equal(bad.Hostname(), frame.Of(res).FromHost())
		} else {
			countOKs++
			assert.Equal(good.ID(), frame.Of(res).FromID())
		}
	}
	dur := time.Since(t0)
	assert.True(dur >= good.ackTimeout && dur <= good.ackTimeout+time.Second)
	assert.Equal(1, countErrs)
	assert.Equal(1, countOKs)
}

func TestConnector_MulticastNotFound(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	con := New("multicast.not.found.connector")

	// Startup the microservice
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// Send the message
	var count int
	t0 := time.Now()
	ch := con.Publish(ctx, pub.GET("https://multicast.not.found.connector/nowhere"), pub.Multicast())
	for i := range ch {
		i.Get()
		count++
	}
	dur := time.Since(t0)
	assert.True(dur >= con.ackTimeout && dur < con.ackTimeout+time.Second)
	assert.Zero(count)
}

func TestConnector_MassMulticast(t *testing.T) {
	// No parallel
	assert := testarossa.For(t)

	ctx := t.Context()
	randomPlane := utils.RandomIdentifier(12)
	N := 128

	// Create the client microservice
	client := New("client.mass.multicast.connector")
	client.SetDeployment(TESTING)
	client.SetPlane(randomPlane)

	err := client.Startup(ctx)
	assert.NoError(err)
	defer client.Shutdown(ctx)

	// Create the server microservices in parallel
	var wg sync.WaitGroup
	cons := make([]*Connector, N)
	for i := range N {
		wg.Add(1)
		go func() {
			cons[i] = New("mass.multicast.connector")
			cons[i].SetDeployment(TESTING)
			cons[i].SetPlane(randomPlane)
			cons[i].Subscribe("Cast",
				func(w http.ResponseWriter, r *http.Request) error {
					w.Write([]byte("ok"))
					return nil
				},
				sub.At("GET", "cast"),
				sub.Web(),
				sub.NoQueue(),
			)

			err := cons[i].Startup(ctx)
			assert.NoError(err)
			wg.Done()
		}()
	}
	wg.Wait()
	defer func() {
		var wg sync.WaitGroup
		for i := range N {
			wg.Add(1)
			go func() {
				err := cons[i].Shutdown(ctx)
				assert.NoError(err)
				wg.Done()
			}()
		}
		wg.Wait()
	}()

	// Wait for all responders to answer one multicast before timing the request under test.
	pinger := cons[0]
	pingHost := pinger.Hostname()
	ping := pub.GET("https://" + pingHost + ":888/ping")
	pingSubject := SubjectOfRequest(randomPlane, "888", pingHost, pingHost, "", http.MethodGet, "/ping")
	readyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	const pingInterval = 500 * time.Millisecond
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for best := 0; best < N; {
		select {
		case <-readyCtx.Done():
			t.Fatalf("multicast readiness ping reached at most %d of %d connectors", best, N)
		case <-ticker.C:
		}
		// A partial result must not let the next ping finish early.
		pinger.knownResponders.Delete(pingSubject)
		pongs := make(map[string]bool, N)
		for r := range pinger.Publish(readyCtx, ping, pub.Multicast(), pub.Timeout(pingInterval)) {
			res, err := r.Get()
			if err == nil && res.StatusCode == http.StatusOK {
				pongs[frame.Of(res).FromID()] = true
			}
		}
		best = max(best, len(pongs))
	}

	var countOKs int
	t0 := time.Now()
	ch := client.Publish(ctx, pub.GET("https://mass.multicast.connector/cast"), pub.Multicast())
	for i := range ch {
		_, err := i.Get()
		if assert.NoError(err) {
			countOKs++
		}
	}
	dur := time.Since(t0)
	assert.True(dur >= client.ackTimeout && dur <= client.ackTimeout+time.Second)
	assert.Equal(N, countOKs)
}

func TestConnector_KnownResponders(t *testing.T) {
	// No parallel - time sensitive test
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha1 := New("alpha.known.responders.connector")
	alpha1.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://known.responders.connector/cast"),
		sub.Web(),
	)
	err := alpha1.Startup(ctx)
	assert.NoError(err)
	defer alpha1.Shutdown(ctx)

	alpha2 := New("alpha.known.responders.connector")
	alpha2.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://known.responders.connector/cast"),
		sub.Web(),
	)
	err = alpha2.Startup(ctx)
	assert.NoError(err)
	defer alpha2.Shutdown(ctx)

	beta := New("beta.known.responders.connector")
	beta.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://known.responders.connector/cast"),
		sub.Web(),
		sub.NoQueue(),
	)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	gamma := New("gamma.known.responders.connector")
	gamma.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://known.responders.connector/cast"),
		sub.Web(),
		sub.NoQueue(),
	)
	err = gamma.Startup(ctx)
	assert.NoError(err)
	defer gamma.Shutdown(ctx)

	check := func() (count int, quick bool) {
		responded := map[string]bool{}
		t0 := time.Now()
		ch := alpha1.Publish(ctx, pub.GET("https://known.responders.connector/cast"), pub.Multicast())
		for i := range ch {
			res, err := i.Get()
			if assert.NoError(err) {
				responded[frame.Of(res).FromID()] = true
			}
		}
		dur := time.Since(t0)
		return len(responded), dur < alpha1.ackTimeout
	}
	// checkWarm retries up to 3 times to absorb CI jitter and the occasional late
	// on-new-subs notification that invalidates the cache between calls.
	checkWarm := func() (count int, quick bool) {
		for i := 0; i < 3; i++ {
			count, quick = check()
			if quick {
				return
			}
		}
		return
	}

	// First request should be slower, consecutive requests should be quick
	count, quick := check()
	assert.Equal(3, count)
	assert.False(quick)
	count, quick = checkWarm()
	assert.Equal(3, count)
	assert.True(quick)
	count, quick = checkWarm()
	assert.Equal(3, count)
	assert.True(quick)

	// Add a new microservice
	delta := New("delta.known.responders.connector")
	delta.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://known.responders.connector/cast"),
		sub.Web(),
		sub.NoQueue(),
	)
	err = delta.Startup(ctx)
	assert.NoError(err)

	// Should most likely get slow again once the new instance is discovered,
	// consecutive requests should be quick
	for count != 4 || !quick {
		count, quick = check()
	}
	count, quick = check()
	assert.Equal(4, count)
	assert.True(quick)

	// Remove a microservice
	delta.Shutdown(ctx)

	// Should get slow again, consecutive requests should be quick
	count, quick = check()
	assert.Equal(3, count)
	assert.False(quick)
	count, quick = check()
	assert.Equal(3, count)
	assert.True(quick)
}

func TestConnector_KnownRespondersInvalidatedInFlight(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	responder := New("responder.epoch.known.responders.connector")
	responder.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://epoch.known.responders.connector/cast"),
		sub.Web(),
	)
	err := responder.Startup(ctx)
	assert.NoError(err)
	defer responder.Shutdown(ctx)

	publisher := New("publisher.epoch.known.responders.connector")
	err = publisher.Startup(ctx)
	assert.NoError(err)
	defer publisher.Shutdown(ctx)
	// Leave ample time for the invalidation to land while the multicast is learning
	publisher.ackTimeout = time.Second

	host, idOrLocality := routingHost("epoch.known.responders.connector")
	subject := SubjectOfRequest(publisher.plane, "443", publisher.hostname, host, idOrLocality, "GET", "/cast")

	// An invalidation that arrives while the multicast is learning its responders discards what it learned
	ch := publisher.Publish(ctx, pub.GET("https://epoch.known.responders.connector/cast"), pub.Multicast())
	publisher.invalidateKnownRespondersCache([]string{"epoch.known.responders.connector"})
	count := 0
	for i := range ch {
		_, err := i.Get()
		assert.NoError(err)
		count++
	}
	assert.Equal(1, count)
	assert.False(publisher.knownResponders.Exists(subject))

	// Without an invalidation, the responders are cached
	ch = publisher.Publish(ctx, pub.GET("https://epoch.known.responders.connector/cast"), pub.Multicast())
	count = 0
	for i := range ch {
		_, err := i.Get()
		assert.NoError(err)
		count++
	}
	assert.Equal(1, count)
	assert.True(publisher.knownResponders.Exists(subject))
}

func TestConnector_KnownRespondersGenerations(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	con := New("generations.known.responders.connector")
	responders := map[string]bool{"queue": true}

	// Spellings that map to the same subject share a generation
	subject := SubjectOfRequest("plane", "443", "src.example", "route.alias.example", "", "GET", "/cast")
	hostKey := knownRespondersHostKey("route.alias.example")
	assert.Equal(subjectDestSegment(subject), hostKey)
	con.knownResponders.Store(subject, responders)
	gen := con.knownRespondersGeneration(hostKey)
	con.invalidateKnownRespondersCache([]string{"Route.Alias.example"})
	assert.False(con.knownResponders.Exists(subject))
	assert.False(con.storeKnownResponders(subject, hostKey, responders, gen, true))

	// So do spellings that differ in the case of a non-ASCII letter
	subject = SubjectOfRequest("plane", "443", "src.example", "CAF\u00c9.example", "", "GET", "/cast")
	hostKey = knownRespondersHostKey("CAF\u00c9.example")
	assert.Equal(subjectDestSegment(subject), hostKey)
	con.knownResponders.Store(subject, responders)
	gen = con.knownRespondersGeneration(hostKey)
	con.invalidateKnownRespondersCache([]string{"caf\u00e9.example"})
	assert.False(con.knownResponders.Exists(subject))
	assert.False(con.storeKnownResponders(subject, hostKey, responders, gen, true))

	// An unrelated host's invalidation does not affect the generation
	gen = con.knownRespondersGeneration(hostKey)
	con.invalidateKnownRespondersCache([]string{"unrelated.example"})
	assert.True(con.storeKnownResponders(subject, hostKey, responders, gen, true))

	// Discarding the host table when it grows too large still fences generations read before
	gen = con.knownRespondersGeneration(hostKey)
	hosts := make([]string, maxKnownRespondersHosts+1)
	for i := range hosts {
		hosts[i] = "host" + strconv.Itoa(i) + ".example"
	}
	con.invalidateKnownRespondersCache(hosts)
	assert.Len(con.knownRespondersHostEpochs, 0)
	assert.False(con.storeKnownResponders(subject, hostKey, responders, gen, true))
}

func TestConnector_KnownRespondersNotLearnedDuringStartup(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	responder := New("responder.startup.known.responders.connector")
	responder.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://startup.known.responders.connector/cast"),
		sub.Web(),
	)
	err := responder.Startup(ctx)
	assert.NoError(err)
	defer responder.Shutdown(ctx)

	publisher := New("publisher.startup.known.responders.connector")
	cast := func(ctx context.Context) (count int) {
		for i := range publisher.Publish(ctx, pub.GET("https://startup.known.responders.connector/cast"), pub.Multicast()) {
			_, err := i.Get()
			assert.NoError(err)
			count++
		}
		return count
	}
	host, idOrLocality := routingHost("startup.known.responders.connector")
	var subject string
	publisher.SetOnStartup(func(ctx context.Context) error {
		subject = SubjectOfRequest(publisher.plane, "443", publisher.hostname, host, idOrLocality, "GET", "/cast")
		assert.Equal(1, cast(ctx))
		return nil
	})
	err = publisher.Startup(ctx)
	assert.NoError(err)
	defer publisher.Shutdown(ctx)

	// A multicast made during startup is not cached, one made after it is
	assert.False(publisher.knownResponders.Exists(subject))
	assert.Equal(1, cast(ctx))
	assert.True(publisher.knownResponders.Exists(subject))
}

func TestConnector_KnownRespondersOwnAnnouncement(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("own.announcement.known.responders.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// The connector hears its own announcement of a new subscription, which invalidates its own host but not the
	// responders of the announcement itself, so later announcements complete without waiting out the ack timeout
	subject := SubjectOfRequest(con.plane, "888", con.hostname, "all", "", "POST", "/on-new-subs")
	err = con.Subscribe("First",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "first"),
		sub.Web(),
	)
	assert.NoError(err)
	assert.True(con.knownResponders.Exists(subject))

	// Neither do subscriptions on the all host, which the announcement itself is addressed to
	for _, route := range []string{"//all/first", "//all/second"} {
		err = con.Subscribe("All"+route[len("//all/"):],
			func(w http.ResponseWriter, r *http.Request) error {
				return nil
			},
			sub.At("GET", route),
			sub.Web(),
		)
		assert.NoError(err)
		assert.True(con.knownResponders.Exists(subject))
	}
}

func TestConnector_KnownRespondersOwnNewSubscription(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	peer := New("own.subscription.known.responders.connector")
	peer.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)
	err := peer.Startup(ctx)
	assert.NoError(err)
	defer peer.Shutdown(ctx)

	con := New("own.subscription.known.responders.connector")
	err = con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	cast := func() (count int) {
		for i := range con.Publish(ctx, pub.GET("https://own.subscription.known.responders.connector/cast"), pub.Multicast()) {
			_, err := i.Get()
			if assert.NoError(err) {
				count++
			}
		}
		return count
	}
	subject := SubjectOfRequest(con.plane, "443", con.hostname, con.hostname, "", "GET", "/cast")
	assert.Equal(1, cast())
	assert.True(con.knownResponders.Exists(subject))

	// The connector's own new subscription evicts the responders it learned without itself
	err = con.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "cast"),
		sub.Web(),
		sub.NoQueue(),
	)
	assert.NoError(err)
	assert.False(con.knownResponders.Exists(subject))
	assert.Equal(2, cast())
	assert.True(con.knownResponders.Exists(subject))
	assert.Equal(2, cast())
}

func TestConnector_KnownRespondersBufferedAck(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	cast := func(w http.ResponseWriter, r *http.Request) error {
		return nil
	}
	var cons []*Connector
	for range 3 {
		con := New("buffered.ack.known.responders.connector")
		con.Subscribe("Cast", cast, sub.At("GET", "cast"), sub.Web(), sub.NoQueue())
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)
		cons = append(cons, con)
	}
	publisher, newcomer := cons[0], cons[2]
	if publisher.ackTimeout != 10*time.Millisecond {
		t.Skip("multicasts go over NATS, whose acks are not all delivered by the time the publish returns")
	}

	multicast := func() (count int) {
		for i := range publisher.Publish(ctx, pub.GET("https://buffered.ack.known.responders.connector/cast"), pub.Multicast()) {
			_, err := i.Get()
			if assert.NoError(err) {
				count++
			}
		}
		return count
	}
	subject := SubjectOfRequest(publisher.plane, "443", publisher.hostname, publisher.hostname, "", "GET", "/cast")
	assert.Equal(3, multicast())
	responders, _ := publisher.knownResponders.Load(subject)
	stale := map[string]bool{}
	for queue := range responders {
		if queue != newcomer.id+"."+newcomer.hostname {
			stale[queue] = true
		}
	}
	assert.Len(stale, 2)

	// The publisher expects a set that misses the newcomer, whose ack is delivered after the others' responses.
	// The multicast delivers to its responders in an order that rotates, so every order is tried.
	for range 3 {
		publisher.knownResponders.Store(subject, stale)
		newcomer.seams.Break(checkpointBeforeRequestCounted("Cast"))
		done := make(chan int, 1)
		go func() {
			done <- multicast()
		}()
		assert.True(newcomer.seams.WaitTimeout(ctx, checkpointBeforeRequestCounted("Cast"), 5*time.Second))
		time.Sleep(50 * time.Millisecond)
		newcomer.seams.Resume(checkpointBeforeRequestCounted("Cast"))
		assert.Equal(3, <-done)
	}
}

func TestConnector_LateResponderEvictsKnownResponders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	cast := func(w http.ResponseWriter, r *http.Request) error {
		return nil
	}
	alpha := New("alpha.late.responder.connector")
	alpha.Subscribe("Cast", cast, sub.At("GET", "https://late.responder.connector/cast"), sub.Web())
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)

	publisher := New("publisher.late.responder.connector")
	err = publisher.Startup(ctx)
	assert.NoError(err)
	defer publisher.Shutdown(ctx)
	// Widen the window so that the outcome does not depend on load
	err = publisher.cachedMulticasts.SetMaxAge(time.Minute)
	assert.NoError(err)

	host := "late.responder.connector"
	subject := SubjectOfRequest(publisher.plane, "443", publisher.hostname, host, "", "GET", "/cast")
	multicast := func() (count int) {
		for r := range publisher.Publish(ctx, pub.GET("https://late.responder.connector/cast"), pub.Multicast()) {
			_, err := r.Get()
			if assert.NoError(err) {
				count++
			}
		}
		return count
	}
	assert.Equal(1, multicast())
	stale, ok := publisher.knownResponders.Load(subject)
	assert.True(ok)

	// A new responder starts up, and the publisher misses its announcement
	beta := New("beta.late.responder.connector")
	beta.Subscribe("Cast", cast, sub.At("GET", "https://late.responder.connector/cast"), sub.Web())
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	publisher.knownResponders.Store(subject, stale)

	// The multicast completes on the stale responders, and the new responder's response arrives after it, without an ack
	beta.seams.Inject(faultDropAck("Cast"))
	beta.seams.Break(checkpointBeforeResponseSend)
	defer beta.seams.Resume(checkpointBeforeResponseSend)
	assert.Equal(1, multicast())
	assert.True(beta.seams.WaitTimeout(ctx, checkpointBeforeResponseSend, 5*time.Second))
	// Only the response can evict, since a late ack would evict too
	assert.Equal(1, beta.seams.Trips(faultDropAck("Cast")))
	assert.True(publisher.knownResponders.Exists(subject))
	beta.seams.Resume(checkpointBeforeResponseSend)
	awaitEviction := func() {
		deadline := time.Now().Add(5 * time.Second)
		for publisher.knownResponders.Exists(subject) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		assert.False(publisher.knownResponders.Exists(subject))
	}
	awaitEviction()

	// The next multicast relearns the responders
	assert.Equal(2, multicast())
	assert.Equal(2, multicast())

	// Drive the two races in the response handler directly. NATS dispatches callbacks for the response
	// subscription serially, so holding beta's callback would also block the delivery of alpha's reply.
	betaSub, ok := beta.subs.Load("Cast")
	if !assert.True(ok) || !assert.NoError(beta.DeactivateSubscription(ctx, "Cast")) {
		return
	}
	defer alpha.seams.Resume(checkpointBeforeResponseSend)
	betaDelivery := checkpointBeforeResponseDelivery(beta.Hostname())
	defer publisher.seams.Resume(betaDelivery)
	holdBetaReply := func() <-chan error {
		t.Helper()
		ids := publisher.reqs.Keys()
		if len(ids) != 1 {
			t.Fatalf("expected one awaiting multicast, found %d", len(ids))
		}
		response := &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       http.NoBody,
		}
		frm := frame.Of(response)
		frm.SetOpCode(frame.OpCodeResponse)
		frm.SetMessageID(ids[0])
		frm.SetFromID(beta.ID())
		frm.SetQueue(betaSub.Queue)
		publisher.seams.Break(betaDelivery)
		done := make(chan error, 1)
		go func() {
			done <- publisher.handleResponse(&transport.Msg{
				Subject:  subjectOfResponse(publisher.plane, beta.Hostname(), publisher.Hostname(), publisher.ID()),
				Response: response,
			})
		}()
		if !publisher.seams.WaitTimeout(ctx, betaDelivery, 5*time.Second) {
			t.Fatal("beta's reply did not find the awaiting multicast")
		}
		return done
	}

	// The new responder's reply finds the multicast awaiting, then reaches it after it has completed.
	publisher.knownResponders.Store(subject, stale)
	alpha.seams.Break(checkpointBeforeResponseSend)
	ch := publisher.Publish(ctx, pub.GET("https://late.responder.connector/cast"), pub.Multicast())
	delivered := holdBetaReply()
	alpha.seams.Resume(checkpointBeforeResponseSend)
	count := 0
	for r := range ch {
		_, err := r.Get()
		if assert.NoError(err) {
			count++
		}
	}
	assert.Equal(1, count)
	assert.True(publisher.knownResponders.Exists(subject))
	publisher.seams.Resume(betaDelivery)
	assert.NoError(<-delivered)
	awaitEviction()

	// The new responder's reply is delivered after the multicast's last read, before it is released.
	publisher.knownResponders.Store(subject, stale)
	alpha.seams.Break(checkpointBeforeResponseSend)
	ch = publisher.Publish(ctx, pub.GET("https://late.responder.connector/cast"), pub.Multicast())
	delivered = holdBetaReply()
	publisher.seams.Break(checkpointBeforeRelease)
	defer publisher.seams.Resume(checkpointBeforeRelease)
	alpha.seams.Resume(checkpointBeforeResponseSend)
	assert.True(publisher.seams.WaitTimeout(ctx, checkpointBeforeRelease, 5*time.Second))
	publisher.seams.Resume(betaDelivery)
	assert.NoError(<-delivered)
	assert.True(publisher.knownResponders.Exists(subject))
	publisher.seams.Resume(checkpointBeforeRelease)
	count = 0
	for r := range ch {
		_, err := r.Get()
		if assert.NoError(err) {
			count++
		}
	}
	assert.Equal(1, count)
	awaitEviction()
	assert.NoError(beta.ActivateSubscription("Cast"))
	assert.Equal(2, multicast())
}

func TestConnector_LateResponderWindowStartsAtPublish(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	responder := New("responder.late.window.connector")
	responder.Subscribe("Cast",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "https://late.window.connector/cast"),
		sub.Web(),
	)
	err := responder.Startup(ctx)
	assert.NoError(err)
	defer responder.Shutdown(ctx)

	publisher := New("publisher.late.window.connector")
	err = publisher.Startup(ctx)
	assert.NoError(err)
	defer publisher.Shutdown(ctx)
	err = publisher.cachedMulticasts.SetMaxAge(time.Minute)
	assert.NoError(err)

	subject := SubjectOfRequest(publisher.plane, "443", publisher.hostname, "late.window.connector", "", "GET", "/cast")
	marked := func() bool {
		for _, marker := range publisher.cachedMulticasts.ToMap() {
			if marker.subject == subject {
				return true
			}
		}
		return false
	}
	multicast := func() (count int) {
		for r := range publisher.Publish(ctx, pub.GET("https://late.window.connector/cast"), pub.Multicast()) {
			_, err := r.Get()
			if assert.NoError(err) {
				count++
			}
		}
		return count
	}
	assert.Equal(1, multicast())
	assert.False(marked())

	// The multicast is marked before its dispatch, which the short-circuit transport runs in the publisher's goroutine
	responder.seams.Break(checkpointAfterAck)
	defer responder.seams.Resume(checkpointAfterAck)
	done := make(chan int)
	go func() {
		done <- multicast()
	}()
	assert.True(responder.seams.WaitTimeout(ctx, checkpointAfterAck, 5*time.Second))
	assert.True(marked())
	responder.seams.Resume(checkpointAfterAck)
	assert.Equal(1, <-done)
}

func TestConnector_LateResponderRules(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	con := New("late.responder.rules.connector")
	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	// The window is an ack timeout from publishing
	assert.Equal(con.ackTimeout, con.cachedMulticasts.MaxAge())
	err = con.cachedMulticasts.SetMaxAge(time.Minute)
	assert.NoError(err)

	hostKey := knownRespondersHostKey("rules.example")
	subject := SubjectOfRequest(con.plane, "443", con.hostname, "rules.example", "", "GET", "/cast")
	expect := func(msgID string) knownRespondersGen {
		con.knownResponders.Store(subject, map[string]bool{"alpha": true})
		con.cachedMulticasts.Store(msgID, cachedMulticast{subject: subject, hostKey: hostKey})
		return con.knownRespondersGeneration(hostKey)
	}
	late := func(msgID string, opCode string, queue string) {
		res := &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}}
		frm := frame.Of(res)
		frm.SetOpCode(opCode)
		frm.SetMessageID(msgID)
		frm.SetQueue(queue)
		con.handleLateResponse(msgID, res)
	}

	// An expected responder leaves the known responders alone
	gen := expect("expected")
	late("expected", frame.OpCodeAck, "alpha")
	assert.True(con.knownResponders.Exists(subject))
	assert.Equal(gen, con.knownRespondersGeneration(hostKey))

	// An unexpected responder's ack evicts them, and fences multicasts that may have read them
	gen = expect("ack")
	late("ack", frame.OpCodeAck, "beta")
	assert.False(con.knownResponders.Exists(subject))
	assert.False(con.storeKnownResponders(subject, hostKey, map[string]bool{"alpha": true}, gen, true))
	assert.False(con.cachedMulticasts.Exists("ack"))

	// So does an unexpected responder's response
	gen = expect("response")
	late("response", frame.OpCodeResponse, "beta")
	assert.False(con.knownResponders.Exists(subject))
	assert.NotEqual(gen, con.knownRespondersGeneration(hostKey))

	// So does an unexpected responder's nop
	gen = expect("nop")
	late("nop", frame.OpCodeNop, "beta")
	assert.False(con.knownResponders.Exists(subject))
	assert.NotEqual(gen, con.knownRespondersGeneration(hostKey))

	// Once they are evicted, there is nothing to fence
	gen = expect("evicted")
	con.knownResponders.Delete(subject)
	late("evicted", frame.OpCodeAck, "beta")
	assert.True(con.storeKnownResponders(subject, hostKey, map[string]bool{"alpha": true}, gen, true))

	// A message that is not a reply leaves them alone
	gen = expect("unrecognized")
	late("unrecognized", "Unrecognized", "beta")
	assert.True(con.knownResponders.Exists(subject))
	assert.Equal(gen, con.knownRespondersGeneration(hostKey))

	// A message past the window, or of a multicast that expected no responders, leaves them alone
	err = con.cachedMulticasts.SetMaxAge(time.Millisecond)
	assert.NoError(err)
	gen = expect("expired")
	time.Sleep(10 * time.Millisecond)
	late("expired", frame.OpCodeAck, "beta")
	late("unexpected", frame.OpCodeAck, "beta")
	assert.True(con.knownResponders.Exists(subject))
	assert.Equal(gen, con.knownRespondersGeneration(hostKey))
}

func TestConnector_LifetimeCancellation(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("lifetime.cancellation.connector")

	done := make(chan struct{})
	step := make(chan bool)
	con.Subscribe("Something",
		func(w http.ResponseWriter, r *http.Request) error {
			step <- true
			<-r.Context().Done()
			close(done)
			return r.Context().Err()
		},
		sub.At("GET", "something"),
		sub.Web(),
	)

	err := con.Startup(ctx)
	assert.NoError(err)
	defer con.Shutdown(ctx)

	t0 := time.Now()
	go func() {
		_, err = con.Request(
			con.Lifetime(),
			pub.GET("https://lifetime.cancellation.connector/something"),
		)
		assert.Error(err)
		step <- true
	}()
	<-step
	con.lifetimeCancel()
	<-step
	<-done
	dur := time.Since(t0)
	assert.True(dur < time.Second)
}

func TestConnector_ResponseQueueTiming(t *testing.T) {
	// No parallel - asserts arrivals inside tight 100ms windows; brittle under CPU contention.
	assert := testarossa.For(t)
	ctx := t.Context()
	plane := utils.RandomIdentifier(12) // A connector that is created on a goroutine does not get the plane of the test

	n := 8

	// Create microservices that respond in a staggered timeline
	var responses atomic.Int32
	var wg sync.WaitGroup
	cons := make([]*Connector, n)
	for i := range n {
		wg.Add(1)
		go func() {
			cons[i] = New("response.queue.timing.connector")
			cons[i].SetDeployment(TESTING)
			cons[i].SetPlane(plane)
			cons[i].Subscribe("Multicast",
				func(w http.ResponseWriter, r *http.Request) error {
					time.Sleep(time.Duration(100*i+100) * time.Millisecond)
					responses.Add(1)
					return nil
				},
				sub.At("GET", "multicast"),
				sub.Web(),
				sub.NoQueue(),
			)
			err := cons[i].Startup(ctx)
			assert.NoError(err)
			wg.Done()
		}()
	}
	wg.Wait()
	defer func() {
		for i := range n {
			cons[i].Shutdown(ctx)
		}
	}()

	// Responses should come in as they are produced
	responses.Store(0)
	t0 := time.Now()
	q := cons[0].Publish(
		ctx,
		pub.GET("https://response.queue.timing.connector/multicast"),
	)
	count := 0
	for range q {
		count++
		assert.True(time.Since(t0) > time.Duration(count*100)*time.Millisecond)
		assert.True(time.Since(t0) < time.Duration(100+count*100)*time.Millisecond)
	}
	assert.Equal(n, int(responses.Load()))
	assert.Equal(n, count)

	// If asking for first response only, it should return immediately when it is produced
	responses.Store(0)
	t0 = time.Now()
	q = cons[0].Publish(
		ctx,
		pub.GET("https://response.queue.timing.connector/multicast"),
		pub.Unicast(),
	)
	count = 0
	for range q {
		count++
	}
	assert.True(time.Since(t0) > 100*time.Millisecond)
	assert.True(time.Since(t0) < 200*time.Millisecond, time.Since(t0))
	assert.Equal(1, count)

	// The remaining handlers are still called and should finish
	time.Sleep(time.Duration(n*100) * time.Millisecond)
	assert.Equal(n, int(responses.Load()))
}

func TestConnector_UnicastToNoQueue(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()
	plane := utils.RandomIdentifier(12) // A connector that is created on a goroutine does not get the plane of the test

	n := 8
	var wg sync.WaitGroup
	wg.Add(n)
	cons := make([]*Connector, n)
	for i := range n {
		go func() {
			cons[i] = New("unicast.to.no.queue.connector")
			cons[i].SetDeployment(TESTING)
			cons[i].SetPlane(plane)
			cons[i].Subscribe("NoQueue",
				func(w http.ResponseWriter, r *http.Request) error {
					return nil
				},
				sub.At("GET", "no-queue"),
				sub.Web(),
				sub.NoQueue(),
			)
			err := cons[i].Startup(ctx)
			assert.NoError(err)
			wg.Done()
		}()
	}
	wg.Wait()
	defer func() {
		for i := range n {
			cons[i].Shutdown(ctx)
		}
	}()

	_, err := cons[0].Request(
		cons[0].Lifetime(),
		pub.GET("https://unicast.to.no.queue.connector/no-queue"),
	)
	assert.NoError(err)
}

func TestConnector_Baggage(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.baggage.connector")

	betaCalled := false
	beta := New("beta.baggage.connector")
	beta.Subscribe("Noop",
		func(w http.ResponseWriter, r *http.Request) error {
			betaCalled = true
			assert.Equal("Clothes", frame.Of(r).Baggage("Suitcase"))
			assert.Equal("en-US", r.Header.Get("Accept-Language"))
			assert.Equal("1.2.3.4", frame.Of(r).ClientIP())
			assert.Equal("9.9.9.9", r.Header.Get("X-Forwarded-For"))
			// Call gamma without making changes
			beta.Request(r.Context(),
				pub.GET("https://gamma.baggage.connector/noop"),
			)
			return nil
		},
		sub.At("GET", "noop"),
		sub.Web(),
	)

	gammaCalled := false
	gamma := New("gamma.baggage.connector")
	gamma.Subscribe("Noop",
		func(w http.ResponseWriter, r *http.Request) error {
			gammaCalled = true
			assert.Equal("Clothes", frame.Of(r).Baggage("Suitcase"))
			assert.Equal("en-US", r.Header.Get("Accept-Language"))
			assert.Equal("1.2.3.4", frame.Of(r).ClientIP())
			assert.Equal("", r.Header.Get("X-Forwarded-For")) // Not copied
			gamma.Request(r.Context(),
				// Call delta making changes to non-empty values
				pub.GET("https://delta.baggage.connector/noop"),
				pub.Baggage("Suitcase", "Books"),
				pub.Header("Accept-Language", "en-UK"),
				pub.Header(frame.HeaderClientIP, "11.22.33.44"),
			)
			return nil
		},
		sub.At("GET", "noop"),
		sub.Web(),
	)

	deltaCalled := false
	delta := New("delta.baggage.connector")
	delta.Subscribe("Noop",
		func(w http.ResponseWriter, r *http.Request) error {
			deltaCalled = true
			assert.Equal("Books", frame.Of(r).Baggage("Suitcase"))
			assert.Equal("en-UK", r.Header.Get("Accept-Language"))
			assert.Equal("11.22.33.44", frame.Of(r).ClientIP())
			delta.Request(r.Context(),
				// Call epsilon making changes to empty values
				pub.GET("https://epsilon.baggage.connector/noop"),
				pub.Baggage("Suitcase", ""),
				pub.Header("Accept-Language", ""),
				pub.Header(frame.HeaderClientIP, ""),
			)
			return nil
		},
		sub.At("GET", "noop"),
		sub.Web(),
	)

	epsilonCalled := false
	epsilon := New("epsilon.baggage.connector")
	epsilon.Subscribe("Noop",
		func(w http.ResponseWriter, r *http.Request) error {
			epsilonCalled = true
			assert.Equal("", frame.Of(r).Baggage("Suitcase"))
			assert.Equal("", r.Header.Get("Accept-Language"))
			assert.Equal("", frame.Of(r).ClientIP())
			return nil
		},
		sub.At("GET", "noop"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	err = gamma.Startup(ctx)
	assert.NoError(err)
	defer gamma.Shutdown(ctx)
	err = delta.Startup(ctx)
	assert.NoError(err)
	defer delta.Shutdown(ctx)
	err = epsilon.Startup(ctx)
	assert.NoError(err)
	defer epsilon.Shutdown(ctx)

	// Send message and validate that it's echoed back
	_, err = alpha.Request(ctx,
		pub.GET("https://beta.baggage.connector/noop"),
		pub.Baggage("Suitcase", "Clothes"),
		pub.Baggage("Glass", "Full"),
		pub.Header("Accept-Language", "en-US"),
		pub.Header(frame.HeaderClientIP, "1.2.3.4"),
		pub.Header("X-Forwarded-For", "9.9.9.9"),
	)
	assert.NoError(err)
	assert.True(betaCalled)
	assert.True(gammaCalled)
	assert.True(deltaCalled)
	assert.True(epsilonCalled)
}

func TestConnector_ResponseWithoutBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	alpha := New("alpha.response.without.body.connector")
	beta := New("beta.response.without.body.connector")
	beta.Subscribe("NoContent",
		func(w http.ResponseWriter, r *http.Request) error {
			w.WriteHeader(http.StatusNoContent)
			return nil
		},
		sub.At("ANY", "no-content"),
		sub.Web(),
	)
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// The caller gets a non-nil body, as net/http promises
	for _, method := range []string{"GET", "HEAD"} {
		res, err := alpha.Request(ctx,
			pub.Method(method),
			pub.URL("https://beta.response.without.body.connector/no-content"),
		)
		if assert.NoError(err) && assert.NotNil(res.Body) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.Len(body, 0)
		}
	}
}

func TestConnector_MultiValueHeader(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.multi.value.header.connector")

	beta := New("beta.multi.value.header.connector")
	beta.Subscribe("Receive",
		func(w http.ResponseWriter, r *http.Request) error {
			assert.Len(r.Header["Multi-Value-In"], 3)
			w.Header()["Multi-Value-Out"] = []string{"1", "2", "3"}
			return nil
		},
		sub.At("GET", "receive"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Send message and validate that it's echoed back
	response, err := alpha.Request(ctx,
		pub.GET("https://beta.multi.value.header.connector/receive"),
		pub.AddHeader("Multi-Value-In", "1"),
		pub.AddHeader("Multi-Value-In", "2"),
		pub.AddHeader("Multi-Value-In", "3"),
	)
	assert.NoError(err)
	assert.Len(response.Header["Multi-Value-Out"], 3)
}

func TestConnector_TimeToReturn(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()
	delay := 500 * time.Millisecond

	// Create the microservices
	alpha := New("alpha.time.to.return.echo.connector")

	beta := New("beta.time.to.return.connector")
	beta.Subscribe("Delayed",
		func(w http.ResponseWriter, r *http.Request) error {
			time.Sleep(delay)
			return nil
		},
		sub.At("GET", "delayed"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// .Request only returns after the response comes in
	t0 := time.Now()
	_, err = alpha.Request(ctx, pub.GET("https://beta.time.to.return.connector/delayed"))
	assert.NoError(err)
	assert.True(time.Since(t0) > delay)

	// .Publish returns immediately with a future queue
	t0 = time.Now()
	q := alpha.Publish(ctx, pub.GET("https://beta.time.to.return.connector/delayed"))
	assert.True(time.Since(t0) < delay)
	// Reading from the queue should return after the response comes in
	for qi := range q {
		_, err = qi.Get()
		assert.NoError(err)
	}
	assert.True(time.Since(t0) > delay)
}

func TestConnector_LocalityRetryBody(t *testing.T) {
	t.Parallel()

	const payload = "Lorem ipsum dolor sit amet"
	testCases := []struct {
		kind string
		body func() any
	}{
		{"bytes", func() any { return []byte(payload) }},
		{"string", func() any { return payload }},
		{"reader", func() any { return strings.NewReader(payload) }},
	}
	for _, testCase := range testCases {
		t.Run(testCase.kind, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)

			ctx := t.Context()

			// Create the microservices
			alpha := New("alpha." + testCase.kind + ".locality.retry.body.connector")
			alpha.SetLocality("az1.dc2.west.us")

			// Beta is in another AZ, so the cached AZ slot has no responder and the localized attempt times out
			betaHost := "beta." + testCase.kind + ".locality.retry.body.connector"
			beta := New(betaHost)
			beta.SetLocality("az2.dc2.west.us")

			var mux sync.Mutex
			var bodies []string
			var hosts []string
			beta.Subscribe("Echo",
				func(w http.ResponseWriter, r *http.Request) error {
					body, err := io.ReadAll(r.Body)
					assert.NoError(err)
					mux.Lock()
					bodies = append(bodies, string(body))
					hosts = append(hosts, r.Host)
					mux.Unlock()
					_, err = w.Write(body)
					return errors.Trace(err)
				},
				sub.At("POST", "echo"),
				sub.Web(),
			)

			// Startup the microservices
			err := alpha.Startup(ctx)
			assert.NoError(err)
			defer alpha.Shutdown(ctx)
			err = beta.Startup(ctx)
			assert.NoError(err)
			defer beta.Shutdown(ctx)

			// Prime the locality cache so the first attempt is addressed to the locality slot
			alpha.localResponder.Store("https://"+betaHost+"/echo", "us-west-dc2-az1")

			res, err := alpha.POST(ctx, "https://"+betaHost+"/echo", testCase.body())
			assert.NoError(err)

			mux.Lock()
			defer mux.Unlock()
			// Only the retry at the original URL reached the handler, and it carried the whole body
			if assert.Equal(1, len(bodies)) {
				assert.False(strings.HasPrefix(hosts[0], "loc-"), "%s", hosts[0])
				assert.Equal(payload, bodies[0])
			}
			if res != nil {
				echoed, err := io.ReadAll(res.Body)
				assert.NoError(err)
				assert.Equal(payload, string(echoed))
			}
		})
	}
}

// TestConnector_LocalityRetryTimeout pins that the retry of a localized request gets what is left of its timeout.
func TestConnector_LocalityRetryTimeout(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	alpha := New("alpha.locality.retry.timeout.connector")
	alpha.SetLocality("az1.dc2.west.us")
	beta := New("beta.locality.retry.timeout.connector")
	beta.SetLocality("az2.dc2.west.us")
	var budget time.Duration
	beta.Subscribe("Budget",
		func(w http.ResponseWriter, r *http.Request) error {
			budget = frame.Of(r).TimeBudget()
			return nil
		},
		sub.At("GET", "budget"),
		sub.Web(),
	)
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// No one responds in the cached locality, so the first attempt takes an ack timeout
	const url = "https://beta.locality.retry.timeout.connector/budget"
	alpha.ackTimeout = 500 * time.Millisecond
	alpha.defaultTimeBudget = 6 * time.Second
	alpha.maxTimeBudget = 7 * time.Second
	for timeout, available := range map[time.Duration]time.Duration{
		5 * time.Second: 5 * time.Second,
		0:               alpha.defaultTimeBudget,
		time.Minute:     alpha.maxTimeBudget,
	} {
		alpha.localResponder.Store(url, "us-west-dc2-az1")
		options := []pub.Option{pub.GET(url)}
		if timeout > 0 {
			options = append(options, pub.Timeout(timeout))
		}
		_, err = alpha.Request(ctx, options...)
		assert.NoError(err)
		assert.True(budget > 0 && budget <= available-alpha.ackTimeout, "budget of %v for a timeout of %v", budget, timeout)
	}
}

// TestConnector_LocalityLearnedFromAck checks that a caller that stops waiting learns the locality of the responder
// that acked the request.
func TestConnector_LocalityLearnedFromAck(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	alpha := New("alpha.locality.learned.from.ack.connector")
	alpha.SetLocality("az1.dc2.west.us")
	beta := New("beta.locality.learned.from.ack.connector")
	beta.SetLocality("az1.dc2.west.us")
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	beta.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			entered <- struct{}{}
			<-release
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)
	for _, con := range []*Connector{alpha, beta} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	defer close(release)
	const url = "https://beta.locality.learned.from.ack.connector/slow"

	t.Run("cancelled", func(t *testing.T) {
		assert := testarossa.For(t)
		alpha.localResponder.Delete(url)
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := alpha.Request(cancelCtx, pub.GET(url))
			done <- err
		}()
		<-entered
		cancel()
		assert.True(errors.Is(<-done, context.Canceled))
		locality, _ := alpha.localResponder.Load(url)
		assert.Equal("us-west-dc2-az1", locality)
	})

	t.Run("timed_out", func(t *testing.T) {
		assert := testarossa.For(t)
		alpha.localResponder.Delete(url)
		_, err := alpha.Request(ctx, pub.GET(url), pub.Timeout(4*alpha.networkRoundtrip))
		<-entered
		assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
		locality, _ := alpha.localResponder.Load(url)
		assert.Equal("us-west-dc2-az1", locality)
	})
}

func TestConnector_LocalityNoRetryOnHandlerNotFound(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.locality.no.retry.not.found.connector")
	alpha.SetLocality("az1.dc2.west.us")

	betaHost := "beta.locality.no.retry.not.found.connector"
	beta := New(betaHost)
	beta.SetLocality("az1.dc2.west.us")

	var mux sync.Mutex
	var hosts []string
	beta.Subscribe("Find",
		func(w http.ResponseWriter, r *http.Request) error {
			mux.Lock()
			hosts = append(hosts, r.Host)
			mux.Unlock()
			return errors.New("object not found", http.StatusNotFound)
		},
		sub.At("GET", "find"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Prime the locality cache so the first attempt is addressed to the locality slot
	cacheKey := "https://" + betaHost + "/find"
	alpha.localResponder.Store(cacheKey, "us-west-dc2-az1")

	// The handler's own 404 is its answer, so it is returned without a retry at the original URL
	_, err = alpha.GET(ctx, "https://"+betaHost+"/find")
	assert.Error(err)
	assert.Equal(http.StatusNotFound, errors.StatusCode(err))
	assert.Contains(err.Error(), "object not found")
	mux.Lock()
	if assert.Equal(1, len(hosts)) {
		assert.True(strings.HasPrefix(hosts[0], "loc-us-west-dc2-az1."), "%s", hosts[0])
	}
	mux.Unlock()

	// The localized responder answered, so its locality stays cached
	locality, _ := alpha.localResponder.Load(cacheKey)
	assert.Equal("us-west-dc2-az1", locality)
}

func TestConnector_LocalityNoRetryOnHandlerAckTimeout(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.locality.no.retry.ack.timeout.connector")
	alpha.SetLocality("az1.dc2.west.us")

	betaHost := "beta.locality.no.retry.ack.timeout.connector"
	beta := New(betaHost)
	beta.SetLocality("az1.dc2.west.us")

	var mux sync.Mutex
	var hosts []string
	beta.Subscribe("Relay",
		func(w http.ResponseWriter, r *http.Request) error {
			mux.Lock()
			hosts = append(hosts, r.Host)
			mux.Unlock()
			_, err := beta.GET(r.Context(), "https://nowhere.locality.no.retry.ack.timeout.connector/x")
			assert.Equal("undelivered", errors.FaultCode(err))
			return errors.Trace(err)
		},
		sub.At("GET", "relay"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)

	// Prime the locality cache so the first attempt is addressed to the locality slot
	cacheKey := "https://" + betaHost + "/relay"
	alpha.localResponder.Store(cacheKey, "us-west-dc2-az1")

	// The ack timeout of the handler's own downstream call is its answer, so it is returned without a retry
	_, err = alpha.GET(ctx, "https://"+betaHost+"/relay")
	assert.Error(err)
	assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
	assert.Equal("", errors.FaultCode(err))
	mux.Lock()
	if assert.Equal(1, len(hosts)) {
		assert.True(strings.HasPrefix(hosts[0], "loc-us-west-dc2-az1."), "%s", hosts[0])
	}
	mux.Unlock()
}

// TestConnector_AckTimeoutPastFirstHop verifies that a request that no one acks is a 404 marked undelivered to the
// microservice that sent it, and a 502 without the mark to those up the call chain, unless a handler gives the error a
// status of its own, and that a handler that returns another undelivered error replies without the mark.
func TestConnector_AckTimeoutPastFirstHop(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	// Create the microservices
	alpha := New("alpha.ack.timeout.past.first.hop.connector")
	beta := New("beta.ack.timeout.past.first.hop.connector")
	gamma := New("gamma.ack.timeout.past.first.hop.connector")

	beta.Subscribe("Relay",
		func(w http.ResponseWriter, r *http.Request) error {
			_, err := beta.GET(r.Context(), "https://gamma.ack.timeout.past.first.hop.connector/relay")
			assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
			assert.Equal("", errors.FaultCode(err))
			return errors.Trace(err)
		},
		sub.At("GET", "relay"),
		sub.Web(),
	)
	gamma.Subscribe("Relay",
		func(w http.ResponseWriter, r *http.Request) error {
			_, err := gamma.GET(r.Context(), "https://delta.ack.timeout.past.first.hop.connector/x")
			assert.Equal(http.StatusNotFound, errors.StatusCode(err))
			assert.Equal("undelivered", errors.FaultCode(err))
			return errors.Trace(err)
		},
		sub.At("GET", "relay"),
		sub.Web(),
	)
	gamma.Subscribe("OwnStatus",
		func(w http.ResponseWriter, r *http.Request) error {
			_, err := gamma.GET(r.Context(), "https://delta.ack.timeout.past.first.hop.connector/x")
			return errors.Trace(err, http.StatusConflict)
		},
		sub.At("GET", "own-status"),
		sub.Web(),
	)
	gamma.Subscribe("NotFound",
		func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("no such object", http.StatusNotFound)
		},
		sub.At("GET", "not-found"),
		sub.Web(),
	)
	gamma.Subscribe("Unavailable",
		func(w http.ResponseWriter, r *http.Request) error {
			// As a microservice that was shutting down answers a request of the handler's own
			return errors.New("shutting down", http.StatusServiceUnavailable, "[undelivered]")
		},
		sub.At("GET", "unavailable"),
		sub.Web(),
	)

	// Startup the microservices
	for _, con := range []*Connector{alpha, beta, gamma} {
		err := con.Startup(ctx)
		assert.NoError(err)
		defer con.Shutdown(ctx)
	}

	_, err := alpha.GET(ctx, "https://beta.ack.timeout.past.first.hop.connector/relay")
	assert.Equal(http.StatusBadGateway, errors.StatusCode(err))
	assert.Equal("", errors.FaultCode(err))

	_, err = alpha.GET(ctx, "https://gamma.ack.timeout.past.first.hop.connector/own-status")
	assert.Equal(http.StatusConflict, errors.StatusCode(err))

	_, err = alpha.GET(ctx, "https://gamma.ack.timeout.past.first.hop.connector/not-found")
	assert.Equal(http.StatusNotFound, errors.StatusCode(err))

	_, err = alpha.GET(ctx, "https://gamma.ack.timeout.past.first.hop.connector/unavailable")
	assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
	assert.Equal("", errors.FaultCode(err))
}

func TestConnector_LocalityRetryIndependentBody(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	ctx := t.Context()

	const payload = "Lorem ipsum dolor sit amet, consectetur adipiscing elit"
	const half = len(payload) / 2

	// Create the microservices
	alpha := New("alpha.locality.retry.independent.body.connector")
	alpha.SetLocality("az1.dc2.west.us")

	betaHost := "beta.locality.retry.independent.body.connector"
	beta := New(betaHost)
	beta.SetLocality("az1.dc2.west.us")

	var attempts atomic.Int32
	paused := make(chan struct{})
	resume := make(chan struct{})
	firstBody := make(chan string, 1)
	beta.Subscribe("Read",
		func(w http.ResponseWriter, r *http.Request) error {
			if attempts.Add(1) == 1 {
				// The localized attempt reads half its body and pauses while the retry runs
				buf := make([]byte, half)
				_, err := io.ReadFull(r.Body, buf)
				assert.NoError(err)
				close(paused)
				<-resume
				rest, err := io.ReadAll(r.Body)
				assert.NoError(err)
				firstBody <- string(buf) + string(rest)
				return nil
			}
			select {
			case <-paused:
			case <-time.After(5 * time.Second):
				return errors.New("localized attempt never paused")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return errors.Trace(err)
			}
			_, err = w.Write(body)
			return errors.Trace(err)
		},
		sub.At("POST", "read"),
		sub.Web(),
	)

	// Startup the microservices
	err := alpha.Startup(ctx)
	assert.NoError(err)
	defer alpha.Shutdown(ctx)
	err = beta.Startup(ctx)
	assert.NoError(err)
	defer beta.Shutdown(ctx)
	var resumeOnce sync.Once
	release := func() { resumeOnce.Do(func() { close(resume) }) }
	defer release()

	// Prime the locality cache so the first attempt is addressed to the locality slot, and drop its ack so the
	// sender retries at the original URL while the localized handler is still reading
	alpha.localResponder.Store("https://"+betaHost+"/read", "us-west-dc2-az1")
	beta.seams.Inject(faultDropAck("Read"))

	res, err := alpha.POST(ctx, "https://"+betaHost+"/read", payload)
	if assert.NoError(err) {
		echoed, err := io.ReadAll(res.Body)
		assert.NoError(err)
		assert.Equal(payload, string(echoed))
	}
	assert.Equal(int32(2), attempts.Load())

	// The localized handler resumes reading after the retry consumed its own body
	release()
	select {
	case body := <-firstBody:
		assert.Equal(payload, body)
	case <-time.After(5 * time.Second):
		t.Error("localized handler did not finish")
	}
}

func TestConnector_ReleaseRequestBody(t *testing.T) {
	t.Parallel()

	const fragmentSize = 128
	testCases := []struct {
		kind       string
		size       int
		fragmented bool
	}{
		{"unfragmented", fragmentSize / 2, false},
		{"fragmented", fragmentSize * 8, true},
	}
	for _, testCase := range testCases {
		t.Run(testCase.kind, func(t *testing.T) {
			t.Parallel()
			assert := testarossa.For(t)

			ctx := t.Context()

			// Create the microservices
			alpha := New("alpha." + testCase.kind + ".release.body.connector")
			alpha.maxFragmentSize = fragmentSize

			betaHost := "beta." + testCase.kind + ".release.body.connector"
			beta := New(betaHost)

			release := make(chan struct{})
			entered := make(chan string, 1)
			beta.Subscribe("Park", func(w http.ResponseWriter, r *http.Request) error {
				body, err := io.ReadAll(r.Body)
				assert.NoError(err)
				entered <- string(body)
				<-release // Hold the request in flight past the ack window
				return nil
			}, sub.At("POST", "park"), sub.Web())

			// Startup the microservices
			err := alpha.Startup(ctx)
			assert.NoError(err)
			defer alpha.Shutdown(ctx)
			err = beta.Startup(ctx)
			assert.NoError(err)
			defer beta.Shutdown(ctx)

			payload := strings.Repeat("Lorem ipsum. ", testCase.size/13+1)[:testCase.size]
			req, err := pub.NewRequest(pub.POST("https://"+betaHost+"/park"), pub.Body(payload))
			assert.NoError(err)
			outboundFrame := frame.Of(req.Header)
			outboundFrame.SetFromHost(alpha.hostname)
			outboundFrame.SetFromID(alpha.id)
			outboundFrame.SetFromVersion(alpha.version)
			outboundFrame.SetOpCode(frame.OpCodeRequest)

			queue := alpha.makeRequest(ctx, req)
			if !testCase.fragmented {
				// An unfragmented body is released on this goroutine before the responses are awaited,
				// so reading it here is free of a race with the awaiting goroutine
				assert.Equal(http.NoBody, req.Body)
			}

			// The responder must receive the whole body, fragments included
			assert.Equal(payload, <-entered)
			close(release)
			for range queue {
			}

			// Draining the queue synchronizes with the awaiting goroutine, which releases a
			// fragmented body once the ack window closes
			assert.Equal(http.NoBody, req.Body)
		})
	}
}

func TestConnector_MakeRequestExpiredDeadline(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	// Keep the transport closed so any attempted send fails with a transport error.
	con := New("make.request.expired.deadline.connector")

	// Publish rejects an exhausted budget before sending, but its locality-aware retry calls makeRequest directly
	for _, remaining := range []time.Duration{-time.Second, 0, con.networkRoundtrip} {
		req, err := pub.NewRequest(pub.GET("https://"+con.hostname+"/handle"), pub.Unicast())
		assert.NoError(err)

		shortCtx, cancel := context.WithDeadline(t.Context(), time.Now().Add(remaining))
		var res *http.Response
		for r := range con.makeRequest(shortCtx, req) {
			res, err = r.Get()
		}
		cancel()
		assert.Nil(res)
		assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err), "remaining %v", remaining)
		assert.Equal("", errors.FaultCode(err), "remaining %v", remaining)
	}
}

// TestConnector_PublishPortRange checks that a request to a port that does not exist is refused before it is sent, also
// when a subscription to every port would take it.
func TestConnector_PublishPortRange(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	con := New("publish.port.range.connector")
	con.Subscribe("AnyPort",
		func(w http.ResponseWriter, r *http.Request) error {
			w.Write([]byte(r.URL.Port()))
			return nil
		},
		sub.At("GET", ":0/any"),
		sub.Web(),
	)
	err := con.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer con.Shutdown(context.Background())

	for _, port := range []string{"1", "65535"} {
		res, err := con.GET(ctx, "https://publish.port.range.connector:"+port+"/any")
		if assert.NoError(err, port) {
			body, err := io.ReadAll(res.Body)
			assert.NoError(err)
			assert.Equal(port, string(body))
		}
	}
	for _, port := range []string{"65536", "99999999999999999999"} {
		_, err := con.GET(ctx, "https://publish.port.range.connector:"+port+"/any")
		if assert.Error(err, port) {
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err))
			assert.Contains(err.Error(), "out of range")
		}
	}
}

// countingReader counts the reads of an empty body.
type countingReader struct {
	reads int
}

func (r *countingReader) Read(p []byte) (n int, err error) {
	r.reads++
	return 0, io.EOF
}

func TestConnector_UnicastCancelled(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	handled := make(chan error, 1)
	var calls atomic.Int32
	server := New("unicast.cancelled.server")
	server.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			entered <- struct{}{}
			<-release
			handled <- r.Context().Err()
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)
	client := New("unicast.cancelled.client")
	err := server.Startup(ctx)
	if assert.NoError(err) {
		defer server.Shutdown(ctx)
	}
	err = client.Startup(ctx)
	if assert.NoError(err) {
		defer client.Shutdown(ctx)
	}

	// The caller stops waiting once it is cancelled, though the responder acked
	cancelCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	var res *http.Response
	go func() {
		var err error
		res, err = client.Request(cancelCtx, pub.GET("https://unicast.cancelled.server/slow?secret=x"))
		done <- err
	}()
	<-entered
	cancel()
	select {
	case err = <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("the request did not observe the cancellation")
	}
	assert.True(errors.Is(err, context.Canceled))
	assert.Equal(server.ID(), frame.Of(res).FromID()) // The responder that may still complete the request
	assert.Contains(err.Error(), "https://unicast.cancelled.server/slow")
	assert.NotContains(err.Error(), "secret")
	assert.Equal(http.StatusInternalServerError, errors.StatusCode(err)) // As for any context.Canceled that a handler returns

	// The responder is not told, and completes
	close(release)
	assert.NoError(<-handled)

	// A request on a context that is already cancelled is not sent
	_, err = client.Request(cancelCtx, pub.GET("https://unicast.cancelled.server/slow"))
	assert.True(errors.Is(err, context.Canceled))
	assert.Equal(int32(1), calls.Load())

	// Nor does a deadline that is too close to send the request hide the cancellation
	closeCtx, cancel := context.WithTimeout(ctx, client.networkRoundtrip/2)
	cancel()
	_, err = client.Request(closeCtx, pub.GET("https://unicast.cancelled.server/slow"))
	assert.True(errors.Is(err, context.Canceled))
	assert.Equal(int32(1), calls.Load())

	// A request with no time left does not read its body
	expiredCtx, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	body := &countingReader{}
	_, err = client.Request(expiredCtx, pub.POST("https://unicast.cancelled.server/slow"), pub.Body(io.Reader(body)))
	assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
	assert.Zero(body.reads)

	// A deadline that passes is still a timeout
	release = make(chan struct{})
	defer close(release)
	shortCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	res, err = client.Request(shortCtx, pub.GET("https://unicast.cancelled.server/slow"))
	assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
	assert.Equal("", errors.FaultCode(err))
	assert.Equal(server.ID(), frame.Of(res).FromID())

	// A cancellation that lands while no one has acked waits for the ack timeout, which tells that no one will
	client.seams.Break(checkpointAwaitingResponses)
	defer client.seams.Resume(checkpointAwaitingResponses)
	unackedCtx, cancel := context.WithCancel(ctx)
	go func() {
		_, err := client.Request(unackedCtx, pub.GET("https://unicast.cancelled.server/no-such-route"))
		done <- err
	}()
	assert.True(client.seams.WaitTimeout(ctx, checkpointAwaitingResponses, 8*time.Second))
	cancel()
	client.seams.Resume(checkpointAwaitingResponses)
	assert.Equal("undelivered", errors.FaultCode(<-done))
}

// TestConnector_OutstandingResponders checks that a multicast that is cancelled or times out ends with an error for
// each responder that acked and did not respond, after the responses that arrived. awaitVisits waits until the
// connector reached the checkpoint n times in all, for up to 8 seconds.
func awaitVisits(con *Connector, checkpoint string, n int) bool {
	timeout := time.After(8 * time.Second)
	for {
		reached := con.seams.Waiter(checkpoint)
		if con.seams.Visits(checkpoint) >= n {
			return true
		}
		select {
		case <-reached:
		case <-timeout:
			return false
		}
	}
}

// awaitSent waits until each of n requests reached checkpointAwaitingResponses, counting from awaiting visits, or
// returned without it, as a request does whose time budget runs out while it is prepared, under a heavy load. It
// returns the results of those that returned, which it takes from results, and fails if none reached the checkpoint.
func awaitSent[T any](con *Connector, awaiting int, n int, results chan T) (returned []T, ok bool) {
	timeout := time.After(8 * time.Second)
	for {
		reached := con.seams.Waiter(checkpointAwaitingResponses)
		sent := con.seams.Visits(checkpointAwaitingResponses) - awaiting
		if sent+len(returned) >= n {
			return returned, sent > 0
		}
		select {
		case r := <-results:
			returned = append(returned, r)
		case <-reached:
		case <-timeout:
			return returned, false
		}
	}
}

func TestConnector_OutstandingResponders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	release := make(chan struct{})
	entered := make(chan struct{}, 64)
	newServer := func(slow bool) *Connector {
		con := New("outstanding.responders.server")
		con.Subscribe("Cast",
			func(w http.ResponseWriter, r *http.Request) error {
				if slow {
					entered <- struct{}{}
					<-release
				}
				return nil
			},
			sub.At("GET", "cast"),
			sub.Web(),
			sub.NoQueue(),
		)
		con.Subscribe("AllQuick",
			func(w http.ResponseWriter, r *http.Request) error {
				return nil
			},
			sub.At("GET", "all-quick"),
			sub.Web(),
			sub.NoQueue(),
		)
		return con
	}
	quick, slow1, slow2 := newServer(false), newServer(true), newServer(true)
	client := New("outstanding.responders.client")
	for _, con := range []*Connector{quick, slow1, slow2, client} {
		err := con.Startup(ctx)
		if !testarossa.NoError(t, err) {
			return
		}
		defer con.Shutdown(ctx)
	}
	defer close(release)
	const castURL = "https://outstanding.responders.server/cast"

	// collect iterates the responses, and returns the IDs of the responders that responded and those that failed.
	// It calls onFirst, if not nil, after the first one.
	collect := func(t *testing.T, ch iter.Seq[*pub.Response], onFirst func()) (responded, failed []string, errs []error) {
		for r := range ch {
			res, err := r.Get()
			id := frame.Of(res).FromID()
			if err != nil {
				failed = append(failed, id)
				errs = append(errs, err)
			} else {
				testarossa.Len(t, failed, 0) // The errors come last
				responded = append(responded, id)
			}
			if onFirst != nil {
				onFirst()
				onFirst = nil
			}
		}
		slices.Sort(failed)
		return responded, failed, errs
	}
	slowIDs := []string{slow1.ID(), slow2.ID()}
	slices.Sort(slowIDs)

	t.Run("cancelled", func(t *testing.T) {
		assert := testarossa.For(t)
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		responded, failed, errs := collect(t, client.Publish(cancelCtx, pub.GET(castURL)), cancel)
		assert.Equal([]string{quick.ID()}, responded)
		assert.Equal(slowIDs, failed)
		if assert.Len(errs, 2) {
			assert.True(errs[0] != errs[1]) // Each its own, which its consumer may change
		}
		for _, err := range errs {
			assert.True(errors.Is(err, context.Canceled))
			assert.Contains(err.Error(), castURL)
		}
	})

	t.Run("cancelled_before_the_replies_are_read", func(t *testing.T) {
		assert := testarossa.For(t)
		client.seams.Break(checkpointAwaitingResponses)
		defer client.seams.Resume(checkpointAwaitingResponses)
		delivered := client.seams.Visits(checkpointAfterResponseDelivery)
		cancelCtx, cancel := context.WithCancel(ctx)
		ch := client.Publish(cancelCtx, pub.GET(castURL))
		assert.True(client.seams.WaitTimeout(ctx, checkpointAwaitingResponses, 8*time.Second))
		assert.True(awaitVisits(client, checkpointAfterResponseDelivery, delivered+4)) // Three acks and a response
		cancel()
		client.seams.Resume(checkpointAwaitingResponses)
		responded, failed, _ := collect(t, ch, nil)
		assert.Equal([]string{quick.ID()}, responded)
		assert.Equal(slowIDs, failed)
	})

	t.Run("timed_out", func(t *testing.T) {
		assert := testarossa.For(t)
		responded, failed, errs := collect(t, client.Publish(ctx, pub.GET(castURL), pub.Timeout(time.Second)), nil)
		assert.Equal([]string{quick.ID()}, responded)
		assert.Equal(slowIDs, failed)
		for _, err := range errs {
			assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
			assert.Equal("", errors.FaultCode(err))
		}
	})

	t.Run("timed_out_within_the_ack_window", func(t *testing.T) {
		assert := testarossa.For(t)
		hasty := New("outstanding.responders.hasty")
		err := hasty.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer hasty.Shutdown(ctx)
		hasty.ackTimeout = 8 * time.Second
		_, failed, _ := collect(t, hasty.Publish(ctx, pub.GET(castURL), pub.Timeout(time.Second)), nil)
		assert.Equal(append([]string{""}, slowIDs...), failed) // The first is for those that did not get to ack
	})

	t.Run("all_responded", func(t *testing.T) {
		assert := testarossa.For(t)
		released := client.seams.Visits(checkpointBeforeRelease)
		cancelCtx, cancel := context.WithCancel(ctx)
		ch := client.Publish(cancelCtx, pub.GET("https://outstanding.responders.server/all-quick"))
		assert.True(awaitVisits(client, checkpointBeforeRelease, released+1))
		cancel()
		responded, failed, _ := collect(t, ch, nil)
		assert.Len(responded, 3)
		assert.Len(failed, 0)
	})

	t.Run("cancelled_before_the_call", func(t *testing.T) {
		assert := testarossa.For(t)
		delivered := quick.seams.Visits(checkpointBeforeRequestCounted("Cast"))
		cancelCtx, cancel := context.WithCancel(ctx)
		cancel()
		responded, failed, errs := collect(t, client.Publish(cancelCtx, pub.GET(castURL)), nil)
		assert.Len(responded, 0)
		assert.Equal([]string{""}, failed) // Without a responder
		if assert.Len(errs, 1) {
			assert.True(errors.Is(errs[0], context.Canceled))
		}
		assert.Equal(delivered, quick.seams.Visits(checkpointBeforeRequestCounted("Cast"))) // Not sent
	})

	t.Run("cancelled_before_the_iteration", func(t *testing.T) {
		assert := testarossa.For(t)
		proceed := make(chan struct{})
		late := New("outstanding.responders.late")
		late.Subscribe("Late",
			func(w http.ResponseWriter, r *http.Request) error {
				<-proceed
				return nil
			},
			sub.At("GET", "late"),
			sub.Web(),
		)
		err := late.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer late.Shutdown(ctx)
		defer close(proceed)
		cancelCtx, cancel := context.WithCancel(ctx)
		ch := client.Publish(cancelCtx, pub.GET("https://outstanding.responders.late/late"))
		cancel()
		responded, failed, errs := collect(t, ch, nil)
		assert.Len(responded, 0)
		assert.Equal([]string{late.ID()}, failed)
		if assert.Len(errs, 1) {
			assert.True(errors.Is(errs[0], context.Canceled))
		}
	})

	t.Run("cancelled_within_the_ack_window", func(t *testing.T) {
		assert := testarossa.For(t)
		patient := New("outstanding.responders.patient")
		err := patient.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer patient.Shutdown(ctx)
		patient.ackTimeout = 2 * time.Second
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		observed := patient.seams.Visits(checkpointCallerDone)
		ch := patient.Publish(cancelCtx, pub.GET("https://outstanding.responders.server/nothing"))
		cancel()
		// An ack that arrives after the cancellation, but within the window, still counts
		assert.True(awaitVisits(patient, checkpointCallerDone, observed+1))
		for _, box := range patient.reqs.Snapshot() {
			ack := &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}}
			frame.Of(ack).SetOpCode(frame.OpCodeAck)
			frame.Of(ack).SetFromID("id-late")
			box.Push(ack)
		}
		responded, failed, errs := collect(t, ch, nil)
		assert.Len(responded, 0)
		assert.Equal([]string{"id-late"}, failed)
		if assert.Len(errs, 1) {
			assert.True(errors.Is(errs[0], context.Canceled))
		}
	})

	t.Run("cancelled_keeps_the_known_responders", func(t *testing.T) {
		assert := testarossa.For(t)
		subject := SubjectOfRequest(client.plane, "443", client.hostname, "outstanding.responders.server", "", "GET", "/all-quick")
		known, ok := client.knownResponders.Load(subject)
		assert.True(ok)
		assert.Len(known, 3)
		cancelCtx, cancel := context.WithCancel(ctx)
		ch := client.Publish(cancelCtx, pub.GET("https://outstanding.responders.server/all-quick"))
		cancel()
		collect(t, ch, nil)
		known, _ = client.knownResponders.Load(subject)
		assert.Len(known, 3)
	})
}

// TestConnector_CancellationBeforeTimeout checks that a unicast that observed its cancellation before its ack ends
// cancelled, though its time budget runs out while the ack waits to be read.
func TestConnector_CancellationBeforeTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	client := New("cancellation.before.timeout.client")
	err := client.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer client.Shutdown(ctx)
	client.ackTimeout = 8 * time.Second // No one acks but the test

	awaiting := client.seams.Visits(checkpointAwaitingResponses)
	observed := client.seams.Visits(checkpointCallerDone)
	const n = 20
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	client.seams.Break(checkpointCallerDone)
	defer client.seams.Resume(checkpointCallerDone)
	done := make(chan error, n)
	for range n {
		go func() {
			_, err := client.Request(cancelCtx,
				pub.GET("https://cancellation.before.timeout.server/nothing"),
				pub.Timeout(4*client.networkRoundtrip),
			)
			done <- err
		}()
	}
	refused, ok := awaitSent(client, awaiting, n, done)
	assert.True(ok)
	for _, err := range refused {
		assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
	}
	cancel()
	assert.True(awaitVisits(client, checkpointCallerDone, observed+n-len(refused)))
	for _, box := range client.reqs.Snapshot() {
		ack := &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}}
		frame.Of(ack).SetOpCode(frame.OpCodeAck)
		frame.Of(ack).SetFromID("id-late")
		box.Push(ack)
	}
	// A seam cannot wait for a timer. The acks then wait together with the timers that fired
	time.Sleep(5 * client.networkRoundtrip)
	client.seams.Resume(checkpointCallerDone)
	for range n - len(refused) {
		err := <-done
		assert.True(errors.Is(err, context.Canceled), "%v", err)
	}
}

// TestConnector_TimersInDeadlineOrder checks that a multicast that is cancelled, and whose deadlines have both passed
// by the time it reads its timer, ends as the first of the two decides: cancelled if the ack window closed first, and
// timed out if the time budget ran out first.
func TestConnector_TimersInDeadlineOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	type result struct {
		fromID string
		err    error
	}
	run := func(t *testing.T, hostname string, deployment string, ackTimeout func(rtt time.Duration) time.Duration,
		timeout func(rtt time.Duration) time.Duration, pause func(rtt time.Duration) time.Duration) (calls [][]result) {
		assert := testarossa.For(t)
		client := New(hostname)
		client.SetDeployment(deployment)
		err := client.Startup(ctx)
		if !assert.NoError(err) {
			return nil
		}
		defer client.Shutdown(ctx)
		rtt := client.networkRoundtrip
		client.ackTimeout = ackTimeout(rtt)

		awaiting := client.seams.Visits(checkpointAwaitingResponses)
		const n = 20
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		client.seams.Break(checkpointAwaitingResponses)
		defer client.seams.Resume(checkpointAwaitingResponses)
		results := make(chan []result, n)
		for range n {
			ch := client.Publish(cancelCtx, pub.GET("https://timers.in.deadline.order.server/nothing"),
				pub.Timeout(timeout(rtt)),
			)
			go func() {
				var call []result
				for r := range ch {
					res, err := r.Get()
					call = append(call, result{fromID: frame.Of(res).FromID(), err: err})
				}
				results <- call
			}()
		}
		refused, ok := awaitSent(client, awaiting, n, results)
		assert.True(ok)
		for _, call := range refused {
			if assert.Len(call, 1) {
				assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(call[0].err))
			}
		}
		cancel() // Before the collectors read anything
		for _, box := range client.reqs.Snapshot() {
			ack := &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}}
			frame.Of(ack).SetOpCode(frame.OpCodeAck)
			frame.Of(ack).SetFromID("id-late")
			box.Push(ack)
		}
		// A seam cannot wait for a timer. Both have fired by then
		time.Sleep(pause(rtt))
		client.seams.Resume(checkpointAwaitingResponses)
		for range n - len(refused) {
			select {
			case call := <-results:
				calls = append(calls, call)
			case <-time.After(8 * time.Second):
				t.Fatal("a multicast did not end")
			}
		}
		return calls
	}

	t.Run("ack_window_first", func(t *testing.T) {
		assert := testarossa.For(t)
		calls := run(t, "ack.window.first.client", TESTING,
			func(rtt time.Duration) time.Duration { return 2 * rtt },
			func(rtt time.Duration) time.Duration { return 6 * rtt },
			func(rtt time.Duration) time.Duration { return 8 * rtt },
		)
		for _, call := range calls {
			if assert.Len(call, 1) {
				assert.Equal("id-late", call[0].fromID)
				assert.True(errors.Is(call[0].err, context.Canceled), "%v", call[0].err)
			}
		}
	})

	t.Run("time_budget_first", func(t *testing.T) {
		assert := testarossa.For(t)
		calls := run(t, "time.budget.first.client", TESTING,
			func(rtt time.Duration) time.Duration { return 8 * rtt },
			func(rtt time.Duration) time.Duration { return 4 * rtt },
			func(rtt time.Duration) time.Duration { return 10 * rtt },
		)
		for _, call := range calls {
			// One for the responder that acked, and one for those that may not have got to ack
			if assert.Len(call, 2) {
				assert.Equal("id-late", call[0].fromID)
				assert.Equal("", call[1].fromID)
				for _, r := range call {
					assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(r.err), "%v", r.err)
				}
			}
		}
	})

	t.Run("local_pause_past_both", func(t *testing.T) {
		assert := testarossa.For(t)
		// In LOCAL, a pause of 8 ack timeouts resets the ack timer, as after a breakpoint, but not past the time budget
		calls := run(t, "local.pause.past.both.client", LOCAL,
			func(rtt time.Duration) time.Duration { return rtt },
			func(rtt time.Duration) time.Duration { return 6 * rtt },
			func(rtt time.Duration) time.Duration { return 10 * rtt },
		)
		for _, call := range calls {
			if assert.Len(call, 1) {
				assert.Equal("id-late", call[0].fromID)
				assert.True(errors.Is(call[0].err, context.Canceled), "%v", call[0].err)
			}
		}
	})
}

// TestConnector_CancellationReadAfterTimer checks that a unicast that is cancelled, and whose time budget then runs
// out, ends cancelled when it reads the timer before the cancellation.
func TestConnector_CancellationReadAfterTimer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	release := make(chan struct{})
	server := New("cancellation.read.after.timer.server")
	server.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			<-release
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)
	client := New("cancellation.read.after.timer.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	defer close(release)

	awaiting := client.seams.Visits(checkpointAwaitingResponses)
	const n = 20
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	client.seams.Break(checkpointAwaitingResponses)
	defer client.seams.Resume(checkpointAwaitingResponses)
	type result struct {
		fromID string
		err    error
	}
	results := make(chan result, n)
	for range n {
		go func() {
			res, err := client.Request(cancelCtx, pub.GET("https://cancellation.read.after.timer.server/slow"),
				pub.Timeout(4*client.networkRoundtrip),
			)
			results <- result{fromID: frame.Of(res).FromID(), err: err}
		}()
	}
	refused, ok := awaitSent(client, awaiting, n, results)
	assert.True(ok)
	for _, r := range refused {
		assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(r.err))
	}
	cancel()
	// A seam cannot wait for a timer. The cancellation, the timer and the ack all wait to be read
	time.Sleep(5 * client.networkRoundtrip)
	client.seams.Resume(checkpointAwaitingResponses)
	for range n - len(refused) {
		r := <-results
		assert.True(errors.Is(r.err, context.Canceled), "%v", r.err)
		assert.Equal(server.ID(), r.fromID)
	}
}

// TestConnector_BudgetRunsOutBeforeSend checks that a request whose time budget runs out while it is prepared is not
// sent, but fails with a 504.
func TestConnector_BudgetRunsOutBeforeSend(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	server := New("budget.runs.out.before.send.server")
	server.Subscribe("Handle",
		func(w http.ResponseWriter, r *http.Request) error {
			return nil
		},
		sub.At("GET", "handle"),
		sub.Web(),
	)
	client := New("budget.runs.out.before.send.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}

	delivered := server.seams.Visits(checkpointBeforeRequestCounted("Handle"))
	client.seams.Break(checkpointReqRegistered)
	defer client.seams.Resume(checkpointReqRegistered)
	done := make(chan error, 1)
	go func() {
		_, err := client.Request(ctx, pub.GET("https://budget.runs.out.before.send.server/handle"),
			pub.Timeout(4*client.networkRoundtrip),
		)
		done <- err
	}()
	assert.True(client.seams.WaitTimeout(ctx, checkpointReqRegistered, 8*time.Second))
	// A seam cannot wait for a timer. Past all but a round trip of the budget
	time.Sleep(3*client.networkRoundtrip + client.networkRoundtrip/2)
	client.seams.Resume(checkpointReqRegistered)
	err := <-done
	assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
	assert.Equal("", errors.FaultCode(err))
	assert.Equal(delivered, server.seams.Visits(checkpointBeforeRequestCounted("Handle"))) // Not sent
}

// TestConnector_FragmentedRequestBudget checks that the handler of a request that arrives in fragments gets what
// remains of the budget when the last fragment arrives, counted from the first, not the budget again.
func TestConnector_FragmentedRequestBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	budgets := make(chan time.Duration, 1)
	server := New("fragmented.request.budget.server")
	server.Subscribe("Upload",
		func(w http.ResponseWriter, r *http.Request) error {
			deadline, _ := r.Context().Deadline()
			budgets <- time.Until(deadline)
			return nil
		},
		sub.At("POST", "upload"),
		sub.Web(),
	)
	client := New("fragmented.request.budget.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	client.maxFragmentSize = 1024
	rtt := client.networkRoundtrip
	budget := 40 * rtt

	holdFragment := checkpointBeforeRequestCounted("Upload")
	delivered := server.seams.Visits(holdFragment)
	client.seams.Break(checkpointAwaitingResponses)
	defer client.seams.Resume(checkpointAwaitingResponses)
	done := make(chan error, 1)
	go func() {
		_, err := client.Request(ctx, pub.POST("https://fragmented.request.budget.server/upload"),
			pub.Body(strings.Repeat("x", 1500)),
			pub.Timeout(budget),
		)
		done <- err
	}()
	assert.True(client.seams.WaitTimeout(ctx, checkpointAwaitingResponses, 8*time.Second))
	// Hold the second fragment at the responder, once the first arrived
	assert.True(awaitVisits(server, holdFragment, delivered+1))
	server.seams.Break(holdFragment)
	defer server.seams.Resume(holdFragment)
	client.seams.Resume(checkpointAwaitingResponses)
	assert.True(server.seams.WaitTimeout(ctx, holdFragment, 8*time.Second))
	// A seam cannot wait for a timer. Less than the 8 round trips without a fragment that drop the transfer
	time.Sleep(5 * rtt)
	server.seams.Resume(holdFragment)
	assert.NoError(<-done)
	select {
	case got := <-budgets:
		assert.True(got <= budget-4*rtt, "the handler's context had %v left of a budget of %v", got, budget)
	case <-time.After(8 * time.Second):
		t.Fatal("the handler did not run")
	}
}

// TestConnector_AckAfterBodyReleased checks that a multicast in fragments presumes absent a responder whose ack arrives
// after the ack window closed and the body was released, rather than wait for its reply and report it.
func TestConnector_AckAfterBodyReleased(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	release := make(chan struct{})
	server := New("ack.after.body.released.server")
	server.Subscribe("Big",
		func(w http.ResponseWriter, r *http.Request) error {
			<-release
			return nil
		},
		sub.At("POST", "big"),
		sub.Web(),
		sub.NoQueue(),
	)
	client := New("ack.after.body.released.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	client.maxFragmentSize = 1024

	closed := client.seams.Waiter(checkpointAckTimerFired)
	t0 := time.Now()
	ch := client.Publish(ctx, pub.POST("https://ack.after.body.released.server/big"),
		pub.Body(strings.Repeat("x", 1500)),
		pub.Timeout(4*time.Second),
	)
	select {
	case <-closed:
	case <-time.After(8 * time.Second):
		close(release)
		t.Fatal("the ack window did not close")
	}
	// The collector reads the inbox once it is done closing the ack window, which releases the body
	for _, box := range client.reqs.Snapshot() {
		ack := &http.Response{StatusCode: http.StatusContinue, Header: http.Header{}}
		frame.Of(ack).SetOpCode(frame.OpCodeAck)
		frame.Of(ack).SetFromID("id-late")
		box.Push(ack)
	}
	close(release)
	var fromIDs []string
	for r := range ch {
		res, err := r.Get()
		assert.NoError(err)
		fromIDs = append(fromIDs, frame.Of(res).FromID())
	}
	assert.Equal([]string{server.ID()}, fromIDs)
	assert.True(time.Since(t0) < 2*time.Second, "the multicast took %v", time.Since(t0))
}

// TestConnector_FragmentsCancelled checks that a caller that is cancelled before it reads the ack of a responder does
// not send it the rest of the body, so the handler never runs, and that one cancelled after it does sends the body
// whole.
func TestConnector_FragmentsCancelled(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	var calls atomic.Int32
	ran := make(chan struct{}, 4)
	server := New("fragments.cancelled.server")
	server.Subscribe("Upload",
		func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			ran <- struct{}{}
			return nil
		},
		sub.At("POST", "upload"),
		sub.Web(),
	)
	client := New("fragments.cancelled.client")
	err := server.Startup(ctx)
	if assert.NoError(err) {
		defer server.Shutdown(ctx)
	}
	err = client.Startup(ctx)
	if assert.NoError(err) {
		defer client.Shutdown(ctx)
	}
	client.maxFragmentSize = 1024
	url := "https://fragments.cancelled.server/upload"

	_, err = client.Request(ctx, pub.POST(url), pub.Body(strings.Repeat("x", 16<<10)))
	assert.NoError(err)
	assert.Equal(int32(1), calls.Load())
	<-ran

	t.Run("before_the_ack_is_read", func(t *testing.T) {
		assert := testarossa.For(t)
		// The ack is often waiting with the cancellation, and a body of two fragments goes out before it is read
		sent := client.seams.Visits(checkpointFragmentsDone)
		delivered := server.seams.Visits(checkpointBeforeRequestCounted("Upload"))
		awaiting := client.seams.Visits(checkpointAwaitingResponses)
		const n = 100
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		client.seams.Break(checkpointAwaitingResponses)
		defer client.seams.Resume(checkpointAwaitingResponses)
		done := make(chan error, n)
		for range n {
			go func() {
				_, err := client.Request(cancelCtx, pub.POST(url), pub.Body(strings.Repeat("x", 1500)))
				done <- err
			}()
		}
		assert.True(awaitVisits(client, checkpointAwaitingResponses, awaiting+n))
		cancel()
		client.seams.Resume(checkpointAwaitingResponses)
		for range n {
			assert.True(errors.Is(<-done, context.Canceled))
		}
		assert.True(awaitVisits(client, checkpointFragmentsDone, sent+n))
		assert.Equal(delivered+n, server.seams.Visits(checkpointBeforeRequestCounted("Upload"))) // The first fragments only
	})

	t.Run("after_the_ack_is_read", func(t *testing.T) {
		assert := testarossa.For(t)
		holdFragment := checkpointBeforeRequestCounted("Upload")
		delivered := server.seams.Visits(holdFragment)
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		client.seams.Break(checkpointAwaitingResponses)
		defer client.seams.Resume(checkpointAwaitingResponses)
		done := make(chan error, 1)
		go func() {
			_, err := client.Request(cancelCtx, pub.POST(url), pub.Body(strings.Repeat("x", 16<<10)))
			done <- err
		}()
		assert.True(client.seams.WaitTimeout(ctx, checkpointAwaitingResponses, 8*time.Second))
		// Hold the second fragment at the responder, once the first arrived and its ack is read
		assert.True(awaitVisits(server, holdFragment, delivered+1))
		server.seams.Break(holdFragment)
		defer server.seams.Resume(holdFragment)
		client.seams.Resume(checkpointAwaitingResponses)
		assert.True(server.seams.WaitTimeout(ctx, holdFragment, 8*time.Second))
		cancel()
		assert.True(errors.Is(<-done, context.Canceled))
		server.seams.Resume(holdFragment)
		select {
		case <-ran:
		case <-time.After(8 * time.Second):
			t.Fatal("the rest of the body was not sent")
		}
	})
	assert.Equal(int32(2), calls.Load())
}

// TestConnector_TimedOutFragments checks that a caller whose time budget runs out before it reads the ack of a
// responder does not send it the rest of the body, so the handler never runs.
func TestConnector_TimedOutFragments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	var calls atomic.Int32
	server := New("timed.out.fragments.server")
	server.Subscribe("Upload",
		func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			return nil
		},
		sub.At("POST", "upload"),
		sub.Web(),
	)
	client := New("timed.out.fragments.client")
	err := server.Startup(ctx)
	if assert.NoError(err) {
		defer server.Shutdown(ctx)
	}
	err = client.Startup(ctx)
	if assert.NoError(err) {
		defer client.Shutdown(ctx)
	}
	client.maxFragmentSize = 1024

	url := "https://timed.out.fragments.server/upload"

	t.Run("ack_read_after_the_time_budget", func(t *testing.T) {
		assert := testarossa.For(t)
		// The acks wait with the timers that fired, and a body of two fragments goes out before the timer is read
		sent := client.seams.Visits(checkpointFragmentsDone)
		delivered := server.seams.Visits(checkpointBeforeRequestCounted("Upload"))
		awaiting := client.seams.Visits(checkpointAwaitingResponses)
		const n = 100
		client.seams.Break(checkpointAwaitingResponses)
		defer client.seams.Resume(checkpointAwaitingResponses)
		done := make(chan error, n)
		for range n {
			go func() {
				_, err := client.Request(ctx, pub.POST(url), pub.Body(strings.Repeat("x", 1500)),
					pub.Timeout(4*client.networkRoundtrip),
				)
				done <- err
			}()
		}
		refused, ok := awaitSent(client, awaiting, n, done)
		assert.True(ok)
		sentN := n - len(refused)
		// A seam cannot wait for a timer. Past the time budget, but before the responder drops the transfer after 8
		// round trips without a fragment
		time.Sleep(5 * client.networkRoundtrip)
		client.seams.Resume(checkpointAwaitingResponses)
		for range sentN {
			assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(<-done))
		}
		for _, err := range refused {
			assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
		}
		assert.True(awaitVisits(client, checkpointFragmentsDone, sent+sentN))
		assert.Equal(delivered+sentN, server.seams.Visits(checkpointBeforeRequestCounted("Upload"))) // The first fragments only
	})

	assert.Zero(calls.Load())
}

// TestConnector_LeftLoopLearnsResponders checks that a multicast whose caller left the loop with the first answer, and
// returned, learns its responders, though the return cancels it before the others respond.
func TestConnector_LeftLoopLearnsResponders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	release := make(chan struct{})
	var cons []*Connector
	for i := range 2 {
		con := New("left.loop.server")
		con.Subscribe("Cast",
			func(w http.ResponseWriter, r *http.Request) error {
				if i == 1 {
					<-release
				}
				return nil
			},
			sub.At("GET", "cast"),
			sub.Web(),
			sub.NoQueue(),
		)
		cons = append(cons, con)
	}
	client := New("left.loop.client")
	for _, con := range append(cons, client) {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	defer close(release)
	released := client.seams.Visits(checkpointBeforeRelease)
	handlerCtx, cancel := context.WithCancel(ctx)
	for r := range client.Publish(handlerCtx, pub.GET("https://left.loop.server/cast")) {
		_, err := r.Get()
		assert.NoError(err)
		break
	}
	cancel()
	assert.True(awaitVisits(client, checkpointBeforeRelease, released+1)) // The other responder has not responded
	subject := SubjectOfRequest(client.plane, "443", client.hostname, "left.loop.server", "", "GET", "/cast")
	responders, _ := client.knownResponders.Load(subject)
	assert.Len(responders, 2)
}

// TestConnector_AnsweredUnicastSendsTheWholeBody checks that every replica that acked a unicast gets the whole body,
// though the context of the caller is cancelled once the first of them responded.
func TestConnector_AnsweredUnicastSendsTheWholeBody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	var mux sync.Mutex
	sent := map[string]int{}
	client := New("answered.unicast.client")
	err := client.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer client.Shutdown(ctx)
	client.maxFragmentSize = 1024
	const fragments = 64

	// Two replicas that ack, of which the first responds before it received the body. Neither is a real microservice, so
	// that the order is certain
	received := make(chan string, 2*fragments)
	cancelled := make(chan struct{})
	for _, id := range []string{"id-first", "id-second"} {
		slot := SubjectOfRequest(client.plane, "443", client.hostname, "answered.unicast.server", id, "POST", "/upload")
		unsub, err := client.transportConn.Subscribe(slot, func(msg *transport.Msg) {
			mux.Lock()
			sent[id]++
			mux.Unlock()
			if id == "id-second" {
				<-cancelled // Holds the sender in process, so that the context is cancelled before the body is sent
			}
			received <- id
		})
		if assert.NoError(err) {
			defer unsub.Unsubscribe()
		}
	}
	first := SubjectOfRequest(client.plane, "443", client.hostname, "answered.unicast.server", "", "POST", "/upload")
	unsub, err := client.transportConn.Subscribe(first, func(msg *transport.Msg) {
		for _, box := range client.reqs.Snapshot() {
			for _, reply := range []struct{ id, op string }{
				{"id-first", frame.OpCodeAck}, {"id-second", frame.OpCodeAck}, {"id-first", frame.OpCodeResponse},
			} {
				res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
				frame.Of(res).SetOpCode(reply.op)
				frame.Of(res).SetFromID(reply.id)
				box.Push(res)
			}
		}
	})
	if assert.NoError(err) {
		defer unsub.Unsubscribe()
	}

	handlerCtx, cancel := context.WithCancel(ctx)
	_, err = client.Request(handlerCtx, pub.POST("https://answered.unicast.server/upload"), pub.Body(strings.Repeat("x", (fragments-1)<<10)))
	cancel()
	close(cancelled)
	assert.NoError(err)
	for range 2 * (fragments - 8) { // Short of all of them, as the headers take a part of a fragment
		select {
		case <-received:
		case <-time.After(8 * time.Second):
			mux.Lock()
			t.Fatalf("the rest of the body was not sent: %v", sent)
		}
	}
}

// TestConnector_FiredEventInGo checks that an event fired in a goroutine launched with Go is delivered whole, though
// the context of the handler that launched it ends right after.
func TestConnector_FiredEventInGo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	received := make(chan int, 1)
	sink := New("fired.event.sink")
	sink.Subscribe("OnEvent",
		func(w http.ResponseWriter, r *http.Request) error {
			body, err := io.ReadAll(r.Body)
			received <- len(body)
			return errors.Trace(err)
		},
		sub.At("POST", "https://fired.event.source:417/on-event"),
		sub.Web(),
	)
	source := New("fired.event.source")
	for _, con := range []*Connector{sink, source} {
		err := con.Startup(ctx)
		if assert.NoError(err) {
			defer con.Shutdown(ctx)
		}
	}
	source.maxFragmentSize = 1024

	for _, size := range []int{16, 16 << 10} { // In one message, and in fragments
		for range 10 {
			handlerCtx, cancel := context.WithCancel(ctx)
			err := source.Go(handlerCtx, func(ctx context.Context) (err error) {
				source.Publish(ctx, pub.POST("https://fired.event.source:417/on-event"), pub.Body(strings.Repeat("x", size)))
				return nil
			})
			assert.NoError(err)
			cancel()
			select {
			case n := <-received:
				assert.Equal(size, n)
			case <-time.After(8 * time.Second):
				t.Fatalf("an event of %d bytes was not delivered", size)
			}
		}
	}
}

// TestConnector_ShutdownEndsWaitingHandler checks that a handler that waits on another microservice returns when the
// shutdown cancels it, before OnShutdown, and that its caller hears of it.
func TestConnector_ShutdownEndsWaitingHandler(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	assert := testarossa.For(t)

	release := make(chan struct{})
	entered := make(chan struct{})
	downstream := New("waiting.handler.downstream")
	downstream.Subscribe("Slow",
		func(w http.ResponseWriter, r *http.Request) error {
			close(entered)
			<-release
			return nil
		},
		sub.At("GET", "slow"),
		sub.Web(),
	)
	var returned, returnedBeforeOnShutdown atomic.Bool
	midstream := New("waiting.handler.midstream")
	midstream.Subscribe("Wait",
		func(w http.ResponseWriter, r *http.Request) error {
			defer returned.Store(true)
			_, err := midstream.GET(r.Context(), "https://waiting.handler.downstream/slow")
			return errors.Trace(err)
		},
		sub.At("GET", "wait"),
		sub.Web(),
	)
	midstream.SetOnShutdown(func(ctx context.Context) error {
		returnedBeforeOnShutdown.Store(returned.Load())
		return nil
	})
	client := New("waiting.handler.client")
	for _, con := range []*Connector{downstream, midstream, client} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
	}
	defer downstream.Shutdown(ctx)
	defer client.Shutdown(ctx)
	defer close(release)

	done := make(chan error, 1)
	go func() {
		_, err := client.GET(ctx, "https://waiting.handler.midstream/wait")
		done <- err
	}()
	<-entered
	shutdownCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err := midstream.Shutdown(shutdownCtx)
	assert.NoError(err)
	assert.True(returnedBeforeOnShutdown.Load())
	select {
	case err = <-done:
		assert.Equal(http.StatusServiceUnavailable, errors.StatusCode(err))
		assert.Equal("severed", errors.FaultCode(err))
	case <-time.After(8 * time.Second):
		t.Fatal("the caller did not hear of the shutdown")
	}
}

func TestConnector_RequestToEveryHost(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	proxy := everyHostProxy(t, "proxy.request.to.every.host.connector")
	err := proxy.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer proxy.Shutdown(ctx)

	// A request to the host * would reach every subscription on every host of its port, so it is refused
	for _, u := range []string{"https://*:435/x", "https://id-abc.*:435/x", "https://ext-abc.*:435/x"} {
		_, err = proxy.GET(ctx, u)
		assert.Equal(http.StatusBadRequest, errors.StatusCode(err), u)
		for r := range proxy.Publish(ctx, pub.GET(u)) {
			_, err := r.Get()
			assert.Equal(http.StatusBadRequest, errors.StatusCode(err), u)
		}
	}
}

func TestConnector_EveryHostEvictsKnownResponders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	const wrapperHost = "wrapper.every.host.evicts.known.responders.connector"
	wrapper := New(wrapperHost)
	err := wrapper.Subscribe("Any", func(w http.ResponseWriter, r *http.Request) error {
		w.Write([]byte("wrapper"))
		return nil
	}, sub.At("GET", ":435/{path...}"), sub.Web())
	assert.NoError(err)
	caller := New("caller.every.host.evicts.known.responders.connector")
	for _, con := range []*Connector{wrapper, caller} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}
	subjectOf := func(path string) string {
		return SubjectOfRequest(caller.plane, "435", caller.hostname, wrapperHost, "", "GET", path)
	}

	// The caller has cached the responders of one multicast, and is learning those of another
	got := answers(t, caller.Publish(ctx, pub.GET("https://"+wrapperHost+":435/cached")))
	assert.Equal([]string{"wrapper"}, got)
	assert.True(caller.knownResponders.Exists(subjectOf("/cached")))
	ackTimeout := caller.ackTimeout
	caller.ackTimeout = time.Second // Ample time for the proxy to come on the bus
	learning := caller.Publish(ctx, pub.GET("https://"+wrapperHost+":435/learning"))

	// A proxy that comes on the bus on every host evicts the cached ones
	proxy := everyHostProxy(t, "proxy.every.host.evicts.known.responders.connector")
	err = proxy.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer proxy.Shutdown(ctx)
	assert.False(caller.knownResponders.Exists(subjectOf("/cached")))

	// The multicast in flight, which the proxy missed, does not cache what it learned
	assert.Equal([]string{"wrapper"}, answers(t, learning))
	assert.False(caller.knownResponders.Exists(subjectOf("/learning")))

	// The next multicast hears both
	caller.ackTimeout = ackTimeout
	got = answers(t, caller.Publish(ctx, pub.GET("https://"+wrapperHost+":435/cached")))
	assert.Equal([]string{proxy.ID() + " " + wrapperHost + ":435", "wrapper"}, got)
}

// nopReplicas starts two replicas of a microservice and a caller. A replica replies to a request to /cast as the query
// argument named after its ID tells: nop, error, nop-error, or else its ID. It holds its reply until hold is closed if
// its ID is the value of the argument hold.
func nopReplicas(t *testing.T, hostname string) (alpha *Connector, beta *Connector, caller *Connector, hold *atomic.Pointer[chan struct{}]) {
	hold = &atomic.Pointer[chan struct{}]{}
	replica := func() *Connector {
		con := New(hostname)
		err := con.Subscribe("Cast", func(w http.ResponseWriter, r *http.Request) error {
			q := r.URL.Query()
			if q.Get("hold") == con.ID() {
				<-*hold.Load()
			}
			reply := q.Get(con.ID())
			if reply == "nop" || reply == "nop-error" {
				frame.Of(w).SetOpCode(frame.OpCodeNop)
			}
			if reply == "error" || reply == "nop-error" {
				return errors.New("failed", http.StatusConflict)
			}
			if reply != "nop" {
				w.Write([]byte(con.ID()))
			}
			return nil
		}, sub.At("GET", "cast"), sub.Web(), sub.NoQueue())
		testarossa.For(t).NoError(err)
		return con
	}
	alpha, beta, caller = replica(), replica(), New("caller."+hostname)
	for _, con := range []*Connector{alpha, beta, caller} {
		err := con.Startup(t.Context())
		if !testarossa.For(t).NoError(err) {
			t.FailNow()
		}
		t.Cleanup(func() {
			con.Shutdown(context.Background())
		})
	}
	return alpha, beta, caller, hold
}

func TestConnector_Nop(t *testing.T) {
	t.Parallel()
	const hostname = "nop.connector"
	alpha, beta, caller, _ := nopReplicas(t, hostname)
	const url = "https://" + hostname + "/cast"

	for _, test := range []struct {
		name  string
		alpha string
		beta  string
		want  []string // The results of a multicast, any of which a unicast can return
	}{
		{
			name:  "one_answers",
			alpha: "nop",
			want:  []string{beta.ID()},
		},
		{
			name: "the_other_answers",
			beta: "nop",
			want: []string{alpha.ID()},
		},
		{
			name:  "none_answers",
			alpha: "nop",
			beta:  "nop",
		},
		{
			name:  "one_fails",
			alpha: "nop",
			beta:  "error",
			want:  []string{"failed"},
		},
		{
			name:  "error_of_a_nop",
			alpha: "nop-error",
			beta:  "nop",
			want:  []string{"failed"},
		},
		{
			name: "both_answer",
			want: []string{alpha.ID(), beta.ID()},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			options := []pub.Option{
				pub.GET(url),
				pub.QueryArg(alpha.ID(), test.alpha),
				pub.QueryArg(beta.ID(), test.beta),
			}
			result := func(res *http.Response, err error) string {
				if err != nil {
					return err.Error()
				}
				assert.Equal(frame.OpCodeResponse, frame.Of(res).OpCode())
				body, _ := io.ReadAll(res.Body)
				return string(body)
			}

			var got []string
			for r := range caller.Publish(t.Context(), options...) {
				got = append(got, result(r.Get()))
			}
			slices.Sort(got)
			slices.Sort(test.want)
			assert.Equal(test.want, got)

			res, err := caller.Request(t.Context(), options...)
			if len(test.want) > 0 {
				assert.Contains(test.want, result(res, err))
			} else if assert.Error(err) {
				assert.Equal("undelivered", errors.FaultCode(err))
				assert.Equal(http.StatusNotFound, errors.StatusCode(err))
				assert.Contains(err.Error(), "no answer: "+url)
				assert.Equal(frame.OpCodeNop, frame.Of(res).OpCode())
				assert.Contains([]string{alpha.ID(), beta.ID()}, frame.Of(res).FromID())
			}
		})
	}
}

// TestConnector_NopUnicastWaits checks that a unicast that got a nop waits for the other responders, and no longer.
func TestConnector_NopUnicastWaits(t *testing.T) {
	t.Parallel()
	const hostname = "nop.unicast.waits.connector"
	alpha, beta, caller, hold := nopReplicas(t, hostname)
	const url = "https://" + hostname + "/cast"
	ackTimeout := caller.ackTimeout

	type result struct {
		res *http.Response
		err error
	}
	// request has alpha reply with a nop at once, and beta hold its own reply until the returned release is called
	request := func(ctx context.Context, betaReply string) (done chan result, release func()) {
		held := make(chan struct{})
		hold.Store(&held)
		sent := alpha.seams.Visits(checkpointBeforeResponseSend)
		done = make(chan result, 1)
		go func() {
			res, err := caller.Request(ctx,
				pub.GET(url),
				pub.QueryArg(alpha.ID(), "nop"),
				pub.QueryArg(beta.ID(), betaReply),
				pub.QueryArg("hold", beta.ID()),
				pub.Timeout(8*time.Second),
			)
			done <- result{
				res: res,
				err: err,
			}
		}()
		testarossa.For(t).True(awaitVisits(alpha, checkpointBeforeResponseSend, sent+1))
		time.Sleep(50 * time.Millisecond) // The caller reads the nop
		return done, sync.OnceFunc(func() { close(held) })
	}

	t.Run("within_the_ack_window", func(t *testing.T) {
		assert := testarossa.For(t)
		caller.ackTimeout = 4 * time.Second
		t0 := time.Now()
		done, release := request(t.Context(), "")
		defer release()
		assert.Len(done, 0)
		release()
		r := <-done
		if assert.NoError(r.err) {
			assert.Equal(beta.ID(), frame.Of(r.res).FromID())
		}
		assert.True(time.Since(t0) < 2*time.Second, "the unicast took %v", time.Since(t0))
	})

	t.Run("past_the_ack_window", func(t *testing.T) {
		assert := testarossa.For(t)
		caller.ackTimeout = ackTimeout
		for _, reply := range []string{"", "nop"} {
			closed := caller.seams.Visits(checkpointAckTimerFired)
			done, release := request(t.Context(), reply)
			defer release()
			assert.True(awaitVisits(caller, checkpointAckTimerFired, closed+1))
			assert.Len(done, 0)
			release()
			r := <-done
			if reply == "nop" {
				assert.Equal("undelivered", errors.FaultCode(r.err))
			} else if assert.NoError(r.err) {
				assert.Equal(beta.ID(), frame.Of(r.res).FromID())
			}
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		assert := testarossa.For(t)
		caller.ackTimeout = 4 * time.Second
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done, release := request(ctx, "")
		defer release()
		cancel()
		r := <-done
		assert.True(errors.Is(r.err, context.Canceled))
		assert.Equal(beta.ID(), frame.Of(r.res).FromID()) // Not the one that has nothing to answer
	})
}

// TestConnector_NopBeforeAnotherAck checks that a unicast whose only responder so far sent a nop waits out the ack
// window for others, also if it is cancelled.
func TestConnector_NopBeforeAnotherAck(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	server := New("nop.before.another.ack.server")
	server.Subscribe("Nop", func(w http.ResponseWriter, r *http.Request) error {
		frame.Of(w).SetOpCode(frame.OpCodeNop)
		return nil
	}, sub.At("GET", "nop"), sub.Web())
	client := New("nop.before.another.ack.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}
	client.ackTimeout = time.Second

	request := func(ctx context.Context) (done chan error, res **http.Response) {
		sent := server.seams.Visits(checkpointBeforeResponseSend)
		done = make(chan error, 1)
		res = new(*http.Response)
		go func() {
			var err error
			*res, err = client.Request(ctx, pub.GET("https://nop.before.another.ack.server/nop"))
			done <- err
		}()
		assert.True(awaitVisits(server, checkpointBeforeResponseSend, sent+1))
		time.Sleep(50 * time.Millisecond) // The client reads the nop
		return done, res
	}

	// Another responder acks and answers after the nop was read
	done, res := request(ctx)
	assert.Len(done, 0)
	for _, box := range client.reqs.Snapshot() {
		for _, opCode := range []string{frame.OpCodeAck, frame.OpCodeResponse} {
			msg := &http.Response{
				StatusCode: http.StatusAccepted,
				Header:     http.Header{},
				Body:       http.NoBody,
			}
			frame.Of(msg).SetOpCode(opCode)
			frame.Of(msg).SetFromID("id-another")
			box.Push(msg)
		}
	}
	if assert.NoError(<-done) {
		assert.Equal("id-another", frame.Of(*res).FromID())
	}

	// A cancellation waits for the ack window too, which tells that no other responder takes the request
	t0 := time.Now()
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done, _ = request(cancelCtx)
	cancel()
	assert.Equal("undelivered", errors.FaultCode(<-done))
	assert.True(time.Since(t0) >= client.ackTimeout, "the unicast took %v", time.Since(t0))
}

// TestConnector_NopKnownResponders checks that a responder that sends a nop is among the known responders, and that a
// multicast completes early with it.
func TestConnector_NopKnownResponders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	const hostname = "nop.known.responders.connector"
	alpha, beta, caller, _ := nopReplicas(t, hostname)
	caller.ackTimeout = 2 * time.Second

	multicast := func(alphaReply string, betaReply string) (count int, took time.Duration) {
		t0 := time.Now()
		for r := range caller.Publish(t.Context(),
			pub.GET("https://"+hostname+"/cast"),
			pub.QueryArg(alpha.ID(), alphaReply),
			pub.QueryArg(beta.ID(), betaReply),
		) {
			_, err := r.Get()
			assert.NoError(err)
			count++
		}
		return count, time.Since(t0)
	}

	count, took := multicast("nop", "")
	assert.Equal(1, count)
	assert.True(took >= caller.ackTimeout, "the multicast took %v", took)
	subject := SubjectOfRequest(caller.plane, "443", caller.hostname, hostname, "", "GET", "/cast")
	responders, _ := caller.knownResponders.Load(subject)
	assert.Len(responders, 2)

	for _, replies := range [][2]string{{"nop", ""}, {"", "nop"}, {"nop", "nop"}, {"", ""}} {
		count, took = multicast(replies[0], replies[1])
		want := 0
		for _, reply := range replies {
			if reply == "" {
				want++
			}
		}
		assert.Equal(want, count)
		assert.True(took < caller.ackTimeout/2, "the multicast took %v", took)
	}
}

// TestConnector_NopLocalityNoRetry checks that the nop of a replica in the caller's locality is final: the request is not
// sent again to the others.
func TestConnector_NopLocalityNoRetry(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	const hostname = "nop.locality.no.retry.connector"
	near, far := New(hostname), New(hostname)
	near.SetLocality("az1.dc2.west.us")
	far.SetLocality("az1.dc1.north.eu")
	var nearCalls, farCalls atomic.Int32
	near.Subscribe("Find", func(w http.ResponseWriter, r *http.Request) error {
		nearCalls.Add(1)
		frame.Of(w).SetOpCode(frame.OpCodeNop)
		return nil
	}, sub.At("GET", "find"), sub.Web(), sub.NoQueue())
	far.Subscribe("Find", func(w http.ResponseWriter, r *http.Request) error {
		farCalls.Add(1)
		return nil
	}, sub.At("GET", "find"), sub.Web(), sub.NoQueue())
	caller := New("caller." + hostname)
	caller.SetLocality("az1.dc2.west.us")
	for _, con := range []*Connector{near, far, caller} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	const url = "https://" + hostname + "/find"
	caller.localResponder.Store(url, "us-west-dc2-az1")
	res, err := caller.GET(ctx, url)
	assert.Equal("undelivered", errors.FaultCode(err))
	assert.Equal(near.ID(), frame.Of(res).FromID())
	assert.Equal(int32(1), nearCalls.Load())
	assert.Equal(int32(0), farCalls.Load())
	locality, _ := caller.localResponder.Load(url)
	assert.Equal("us-west-dc2-az1", locality) // The caller keeps the locality that it learned

	// A locality where no one takes the request is still given up
	near.Shutdown(ctx)
	_, err = caller.GET(ctx, url)
	assert.NoError(err)
	assert.Equal(int32(1), farCalls.Load())
	assert.False(caller.localResponder.Exists(url))
}

// TestConnector_LateAckAfterLastReply checks that a request in fragments ends with its last reply also if an ack that
// came too late is read after it.
func TestConnector_LateAckAfterLastReply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	release := make(chan struct{}, 1)
	server := New("late.ack.after.last.reply.server")
	server.Subscribe("Big", func(w http.ResponseWriter, r *http.Request) error {
		<-release
		if r.URL.Query().Get("nop") != "" {
			frame.Of(w).SetOpCode(frame.OpCodeNop)
		}
		return nil
	}, sub.At("POST", "big"), sub.Web())
	client := New("late.ack.after.last.reply.client")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(ctx)
		if !testarossa.For(t).NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}
	client.maxFragmentSize = 1024

	// request sends a request, and has it read a late ack right after the reply
	request := func(t *testing.T, options ...pub.Option) (errs []error) {
		assert := testarossa.For(t)
		client.seams.Break(checkpointAckTimerFired)
		defer client.seams.Resume(checkpointAckTimerFired)
		done := make(chan []error, 1)
		go func() {
			var errs []error
			for r := range client.Publish(ctx, append(options,
				pub.Body(strings.Repeat("x", 1500)),
				pub.Timeout(4*time.Second),
			)...) {
				_, err := r.Get()
				errs = append(errs, err)
			}
			done <- errs
		}()
		assert.True(client.seams.WaitTimeout(ctx, checkpointAckTimerFired, 8*time.Second))
		release <- struct{}{}
		pushed := false
		for deadline := time.Now().Add(2 * time.Second); !pushed && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			for _, box := range client.reqs.Snapshot() {
				box.mux.Lock()
				n := len(box.queue)
				replied := n > 0 && frame.Of(box.queue[n-1]).OpCode() != frame.OpCodeAck
				box.mux.Unlock()
				if replied {
					ack := &http.Response{
						StatusCode: http.StatusContinue,
						Header:     http.Header{},
					}
					frame.Of(ack).SetOpCode(frame.OpCodeAck)
					frame.Of(ack).SetFromID("id-late")
					pushed = box.Push(ack)
				}
			}
		}
		assert.True(pushed)
		client.seams.Resume(checkpointAckTimerFired)
		return <-done
	}

	const url = "https://late.ack.after.last.reply.server/big"
	t.Run("multicast", func(t *testing.T) {
		assert := testarossa.For(t)
		errs := request(t, pub.POST(url))
		if assert.Len(errs, 1) {
			assert.NoError(errs[0])
		}
	})
	t.Run("unicast", func(t *testing.T) {
		assert := testarossa.For(t)
		errs := request(t, pub.POST(url), pub.QueryArg("nop", "1"), pub.Unicast())
		if assert.Len(errs, 1) {
			assert.Equal("undelivered", errors.FaultCode(errs[0]))
		}
	})
}

// TestConnector_AnswersOutOfOrder checks that a responder is done once all its answers arrived, in whichever order.
func TestConnector_AnswersOutOfOrder(t *testing.T) {
	t.Parallel()

	const hostname = "answers.out.of.order.connector"
	msgIDs := make(chan string, 1)
	release := make(chan struct{})
	server, client := answersPair(t, hostname, func(w http.ResponseWriter, r *http.Request) error {
		msgIDs <- frame.Of(r).MessageID()
		<-release
		return nil
	})
	defer close(release)
	client.ackTimeout = 100 * time.Millisecond

	type message struct {
		index  int
		count  int
		opCode string
	}
	answer := func(index int) message {
		return message{index, -1, frame.OpCodeResponse}
	}
	for _, test := range []struct {
		name     string
		messages []message
		want     []string
		lost     []int
	}{
		{"in_order", []message{answer(1), answer(2), {3, 3, frame.OpCodeNop}}, []string{"1", "2"}, nil},
		{"last_first", []message{{3, 3, frame.OpCodeNop}, answer(2), answer(1)}, []string{"2", "1"}, nil},
		{"last_between", []message{answer(2), {3, 3, frame.OpCodeNop}, answer(1)}, []string{"2", "1"}, nil},
		{"duplicates", []message{answer(1), answer(1), answer(2), answer(2), {3, 3, frame.OpCodeNop}}, []string{"1", "2"}, nil},
		{"one_missing", []message{answer(2), {3, 3, frame.OpCodeNop}}, []string{"2"}, []int{1}},
		{"all_missing", []message{{3, 3, frame.OpCodeNop}}, nil, []int{1, 2}},
		{"wrong_count", []message{answer(1), answer(5), {3, 3, frame.OpCodeNop}, answer(7)}, []string{"1", "5"}, []int{2}},
		{"past_the_ack_window", []message{answer(2), {3, 3, frame.OpCodeNop}}, []string{"2"}, []int{1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			closed := client.seams.Visits(checkpointAckTimerFired)
			ch := client.Publish(t.Context(), pub.GET("https://"+hostname+"/answers"), pub.Timeout(8*time.Second))
			msgID := <-msgIDs
			if test.name == "past_the_ack_window" {
				// The next deadline is then that of the time budget, until answers are found missing
				assert.True(awaitVisits(client, checkpointAckTimerFired, closed+1))
			}
			t0 := time.Now()
			for _, m := range test.messages {
				res := textAnswer(strconv.Itoa(m.index), m.opCode)
				frame.Of(res).SetMessageID(msgID)
				frame.Of(res).SetFromID(server.ID())
				frame.Of(res).SetAnswer(m.index, m.count)
				client.onResponse(&transport.Msg{
					Subject:  subjectOfResponse(client.plane, hostname, client.hostname, client.id),
					Response: res,
				})
			}
			var got []string
			var lost []int
			for r := range ch {
				res, err := r.Get()
				if err != nil {
					// Each that is missing has an error of its own, whose response names it
					assert.Equal("severed", errors.FaultCode(err))
					assert.Contains(err.Error(), "lost answer")
					assert.Equal(server.ID(), frame.Of(res).FromID())
					index, _ := frame.Of(res).Answer()
					lost = append(lost, index)
					clear(res.Header) // The consumer owns the response
					continue
				}
				body, _ := io.ReadAll(res.Body)
				got = append(got, string(body))
			}
			assert.Equal(test.want, got)
			assert.Equal(test.lost, lost)
			took := time.Since(t0)
			if len(test.lost) > 0 {
				assert.True(took >= 8*client.ackTimeout && took < 4*time.Second, "took %v", took)
			} else {
				assert.True(took < 4*client.ackTimeout, "took %v", took)
			}
		})
	}
}

// TestConnector_AnswersCutOff checks how a request ends whose responder stops midway through its answers.
func TestConnector_AnswersCutOff(t *testing.T) {
	t.Parallel()

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	responder, caller := heartbeatPair(t, "answers.cut.off.connector", func(w http.ResponseWriter, r *http.Request) error {
		w.Write([]byte("1"))
		w.(httpx.Answerer).Answer()
		if r.URL.Query().Get("hang") != "" {
			entered <- struct{}{}
			<-release
		}
		return nil
	})
	const url = "https://answers.cut.off.connector/work"

	collect := func(ctx context.Context, options ...pub.Option) (answers int, err error) {
		for r := range caller.Publish(ctx, append([]pub.Option{pub.GET(url)}, options...)...) {
			res, e := r.Get()
			testarossa.For(t).Equal(responder.ID(), frame.Of(res).FromID())
			if e != nil {
				testarossa.For(t).NoError(err) // One error for the responder
				err = e
			} else {
				answers++
			}
		}
		return answers, err
	}

	t.Run("lost_answer", func(t *testing.T) {
		assert := testarossa.For(t)
		heartbeat := caller.heartbeat
		caller.heartbeat = time.Second // A silence of 4s, for which a lost answer is not awaited
		defer func() { caller.heartbeat = heartbeat }()
		responder.seams.InjectN(faultDropAnswer("Work"), 1)
		t0 := time.Now()
		n, err := collect(t.Context(), pub.Timeout(8*time.Second))
		assert.Equal(0, n)
		assert.Equal("severed", errors.FaultCode(err))
		assert.True(time.Since(t0) < 2*time.Second, "took %v", time.Since(t0))

		// A unicast does not take it for a responder with no answer
		responder.seams.InjectN(faultDropAnswer("Work"), 1)
		_, err = caller.Request(t.Context(), pub.GET(url), pub.Timeout(8*time.Second))
		assert.Equal("severed", errors.FaultCode(err))
	})

	t.Run("timeout", func(t *testing.T) {
		assert := testarossa.For(t)
		n, err := collect(t.Context(), pub.QueryArg("hang", "1"), pub.Timeout(500*time.Millisecond))
		<-entered
		assert.Equal(1, n)
		assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
	})

	t.Run("cancelled", func(t *testing.T) {
		assert := testarossa.For(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			<-entered
			time.Sleep(50 * time.Millisecond) // The caller gets the answer
			cancel()
		}()
		n, err := collect(ctx, pub.QueryArg("hang", "1"), pub.Timeout(8*time.Second))
		assert.Equal(1, n)
		assert.True(errors.Is(err, context.Canceled))
	})

	t.Run("silent", func(t *testing.T) {
		assert := testarossa.For(t)
		responder.seams.InjectN(faultDropHeartbeats("Work"), 1000)
		t0 := time.Now()
		n, err := collect(t.Context(), pub.QueryArg("hang", "1"), pub.Timeout(3*time.Second))
		<-entered
		assert.Equal(1, n)
		assert.Equal("severed", errors.FaultCode(err))
		assert.True(time.Since(t0) < 2*time.Second, "took %v", time.Since(t0))
	})
}

// TestConnector_AnswersOfTwoResponders checks that the answers of two responders to one request are told apart.
func TestConnector_AnswersOfTwoResponders(t *testing.T) {
	t.Parallel()
	const hostname = "answers.of.two.responders.connector"
	replica := func() *Connector {
		con := New(hostname)
		con.Subscribe("Answers", func(w http.ResponseWriter, r *http.Request) error {
			for i := range 2 {
				fmt.Fprintf(w, "%s/%d", con.ID(), i+1)
				w.(httpx.Answerer).Answer()
			}
			return nil
		}, sub.At("GET", "answers"), sub.Web(), sub.NoQueue())
		return con
	}
	alpha, beta, client := replica(), replica(), New("client."+hostname)
	for _, con := range []*Connector{alpha, beta, client} {
		err := con.Startup(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer con.Shutdown(t.Context())
	}
	for _, isLost := range []bool{false, true} {
		assert := testarossa.For(t)
		want := []string{alpha.ID() + "/1", alpha.ID() + "/2", beta.ID() + "/1", beta.ID() + "/2"}
		if isLost {
			beta.seams.InjectN(faultDropAnswer("Answers"), 1)
			want[2] = "lost " + want[2]
		}
		var got []string
		for r := range client.Publish(t.Context(), pub.GET("https://"+hostname+"/answers"), pub.Timeout(8*time.Second)) {
			res, err := r.Get()
			index, _ := frame.Of(res).Answer()
			from := fmt.Sprintf("%s/%d", frame.Of(res).FromID(), index)
			if err != nil {
				assert.Contains(err, "lost answer")
				got = append(got, "lost "+from)
				continue
			}
			body, _ := io.ReadAll(res.Body)
			assert.Equal(from, string(body))
			got = append(got, from)
		}
		slices.Sort(want)
		slices.Sort(got)
		assert.Equal(want, got)
	}
}

// TestConnector_AnswerStalls checks that an answer whose fragments stop arriving fails alone.
func TestConnector_AnswerStalls(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	const hostname = "answer.stalls.connector"
	msgIDs := make(chan string, 1)
	release := make(chan struct{})
	server, client := answersPair(t, hostname, func(w http.ResponseWriter, r *http.Request) error {
		msgIDs <- frame.Of(r).MessageID()
		<-release
		return nil
	})
	defer close(release)

	ch := client.Publish(t.Context(), pub.GET("https://"+hostname+"/answers"), pub.Timeout(8*time.Second))
	msgID := <-msgIDs
	send := func(res *http.Response, index int, count int, fragments int) {
		frame.Of(res).SetMessageID(msgID)
		frame.Of(res).SetFromID(server.ID())
		frame.Of(res).SetAnswer(index, count)
		fragger, err := httpx.NewFragResponse(res, 1024)
		assert.NoError(err)
		for f := range fragments {
			fragment, err := fragger.Fragment(f + 1)
			assert.NoError(err)
			client.onResponse(&transport.Msg{
				Subject:  subjectOfResponse(client.plane, hostname, client.hostname, client.id),
				Response: fragment,
			})
		}
	}
	send(textAnswer(strings.Repeat("1", 2000), frame.OpCodeResponse), 1, -1, 1) // Its second fragment is lost
	send(textAnswer(strings.Repeat("2", 2000), frame.OpCodeResponse), 2, -1, 2)
	client.responseDefrags.sweep(time.Now().Add(time.Hour), 0)
	send(textAnswer("3", frame.OpCodeResponse), 3, -1, 1)
	send(textAnswer("", frame.OpCodeNop), 4, 4, 1)

	var got []string
	for r := range ch {
		res, err := r.Get()
		if err != nil {
			got = append(got, "error")
			continue
		}
		body, _ := io.ReadAll(res.Body)
		got = append(got, string(body))
	}
	assert.Equal([]string{strings.Repeat("2", 2000), "error", "3"}, got)
}

// TestConnector_AnswersKnownResponders checks that a multicast completes early with responders that send several answers
// or none.
func TestConnector_AnswersKnownResponders(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)

	const hostname = "answers.known.responders.connector"
	_, client := answersPair(t, hostname, func(w http.ResponseWriter, r *http.Request) error {
		w.(httpx.Answerer).AnswerNothing()
		for i := range 3 {
			w.Write([]byte(strconv.Itoa(i)))
			err := w.(httpx.Answerer).Answer()
			if err != nil {
				return errors.Trace(err)
			}
		}
		return nil
	})
	client.ackTimeout = time.Second
	for i := range 3 {
		t0 := time.Now()
		got := answers(t, client.Publish(t.Context(), pub.GET("https://"+hostname+"/answers")))
		assert.Equal([]string{"0", "1", "2"}, got)
		if i > 0 {
			assert.True(time.Since(t0) < client.ackTimeout/2, "took %v", time.Since(t0))
		}
	}
}

// TestConnector_AnswerPassesOnUndelivered checks that an answer does not pass on the fault code undelivered, which would
// have the caller send again a request that the handler took.
func TestConnector_AnswerPassesOnUndelivered(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	ctx := t.Context()

	const hostname = "answer.passes.on.undelivered.connector"
	near, far := New(hostname), New(hostname)
	near.SetLocality("az1.dc2.west.us")
	far.SetLocality("az1.dc1.north.eu")
	var nearCalls, farCalls atomic.Int32
	near.Subscribe("Find", func(w http.ResponseWriter, r *http.Request) error {
		nearCalls.Add(1)
		return w.(httpx.Answerer).AnswerError(errors.New("missing", http.StatusNotFound, "[undelivered]"))
	}, sub.At("GET", "find"), sub.Web(), sub.NoQueue())
	far.Subscribe("Find", func(w http.ResponseWriter, r *http.Request) error {
		farCalls.Add(1)
		return nil
	}, sub.At("GET", "find"), sub.Web(), sub.NoQueue())
	caller := New("caller." + hostname)
	caller.SetLocality("az1.dc2.west.us")
	for _, con := range []*Connector{near, far, caller} {
		err := con.Startup(ctx)
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(ctx)
	}

	const url = "https://" + hostname + "/find"
	caller.localResponder.Store(url, "us-west-dc2-az1")
	res, err := caller.GET(ctx, url)
	assert.Contains(err, "missing")
	assert.Equal("", errors.FaultCode(err))
	assert.Equal(http.StatusBadGateway, errors.StatusCode(err)) // As for an error that the handler returns
	assert.Equal(near.ID(), frame.Of(res).FromID())
	assert.Equal(int32(1), nearCalls.Load())
	assert.Zero(farCalls.Load())
}

// TestConnector_AnswerErrorOutOfTime checks that an answer tells of a time budget that ran out as a returned error does.
func TestConnector_AnswerErrorOutOfTime(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	server := New("answer.error.out.of.time.connector")
	server.Subscribe("Slow", func(w http.ResponseWriter, r *http.Request) error {
		<-r.Context().Done()
		return w.(httpx.Answerer).AnswerError(errors.New("gave up", r.Context().Err()))
	}, sub.At("GET", "slow"), sub.Web(), sub.TimeBudget(200*time.Millisecond))
	client := New("client.answer.error.out.of.time.connector")
	for _, con := range []*Connector{server, client} {
		err := con.Startup(t.Context())
		if !assert.NoError(err) {
			return
		}
		defer con.Shutdown(t.Context())
	}
	_, err := client.GET(t.Context(), "https://answer.error.out.of.time.connector/slow")
	assert.Contains(err, "gave up")
	assert.Equal(http.StatusGatewayTimeout, errors.StatusCode(err))
}

// TestConnector_AnswerBeforeAck checks that a responder whose first answer came before its ack, or whose ack was lost, is awaited until
// its last answer, or until it goes silent.
func TestConnector_AnswerBeforeAck(t *testing.T) {
	t.Parallel()
	client := New("answer.before.ack.client")
	client.heartbeat = 50 * time.Millisecond
	err := client.Startup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Shutdown(t.Context())

	push := func(res *http.Response) {
		frame.Of(res).SetFromID("id-responder")
		for _, box := range client.reqs.Snapshot() {
			box.Push(res)
		}
	}
	answer := func(index int, count int, opCode string) {
		res := textAnswer(strconv.Itoa(index), opCode)
		frame.Of(res).SetAnswer(index, count)
		frame.Of(res).SetOnBehalfOf("ext-" + strconv.Itoa(index))
		push(res)
	}
	for _, test := range []struct {
		name string
		then func() // After two answers
		want int    // The status of the error for the responder, if any
	}{
		{"complete", func() { answer(3, 3, frame.OpCodeNop) }, 0},
		{"no_ack", func() {}, http.StatusGatewayTimeout},
		{"late_ack", func() {
			ack := textAnswer("", frame.OpCodeAck)
			ack.StatusCode = http.StatusAccepted
			frame.Of(ack).SetHeartbeat(client.heartbeat)
			push(ack)
		}, http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := testarossa.For(t)
			closed := client.seams.Visits(checkpointAckTimerFired)
			ch := client.Publish(t.Context(), pub.GET("https://answer.before.ack.server/x"), pub.Timeout(time.Second))
			answer(1, -1, frame.OpCodeResponse)
			assert.True(awaitVisits(client, checkpointAckTimerFired, closed+1))
			answer(2, -1, frame.OpCodeResponse)
			test.then()
			var answers []string
			var failed error
			for r := range ch {
				res, err := r.Get()
				assert.Equal("id-responder", frame.Of(res).FromID())
				if err != nil {
					failed = err
					assert.Equal("", frame.Of(res).OnBehalfOf()) // It is of the responder, and not of the one that answered first
					continue
				}
				body, _ := io.ReadAll(res.Body)
				answers = append(answers, string(body))
				clear(res.Header) // The consumer owns the response
			}
			assert.Equal([]string{"1", "2"}, answers)
			if test.want == 0 {
				assert.NoError(failed)
			} else {
				assert.Equal(test.want, errors.StatusCode(failed))
			}
		})
	}
}

// TestConnector_CancelledAfterAnswerBeforeAck checks that a unicast can be cancelled as soon as it is known who took the request, also
// if a nop among the answers tells so, ahead of the ack or in place of a lost one.
func TestConnector_CancelledAfterAnswerBeforeAck(t *testing.T) {
	t.Parallel()
	client := New("cancelled.after.answer.before.ack.client")
	err := client.Startup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Shutdown(t.Context())
	client.ackTimeout = 4 * time.Second // The time budget runs out first

	for _, isAckLost := range []bool{false, true} {
		assert := testarossa.For(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		awaiting := client.seams.Visits(checkpointAwaitingResponses)
		done := make(chan error, 1)
		go func() {
			_, err := client.Request(ctx, pub.GET("https://cancelled.after.answer.before.ack.server/x"), pub.Timeout(time.Second))
			done <- err
		}()
		assert.True(awaitVisits(client, checkpointAwaitingResponses, awaiting+1))
		nop := textAnswer("", frame.OpCodeNop)
		frame.Of(nop).SetAnswer(1, -1)
		messages := []*http.Response{nop, textAnswer("", frame.OpCodeAck)}
		if isAckLost {
			messages = messages[:1]
		}
		for _, box := range client.reqs.Snapshot() {
			for _, message := range messages {
				message.StatusCode = http.StatusAccepted
				frame.Of(message).SetFromID("id-responder")
				box.Push(message)
			}
		}
		cancel()
		err := <-done
		assert.True(errors.Is(err, context.Canceled), "%v", err)
	}
}

// TestConnector_AnswersAreSignsOfLife checks that a responder whose heartbeats are lost is not given up while its answers
// arrive.
func TestConnector_AnswersAreSignsOfLife(t *testing.T) {
	t.Parallel()
	assert := testarossa.For(t)
	const n = 10
	responder, caller := heartbeatPair(t, "answers.are.signs.of.life.connector", func(w http.ResponseWriter, r *http.Request) error {
		for i := range n {
			if i > 0 {
				time.Sleep(60 * time.Millisecond)
			}
			w.Write([]byte(strconv.Itoa(i)))
			w.(httpx.Answerer).Answer()
		}
		return nil
	})
	caller.heartbeat = 100 * time.Millisecond // A silence of 400ms
	responder.seams.InjectN(faultDropHeartbeats("Work"), 1000)
	got := answers(t, caller.Publish(t.Context(),
		pub.GET("https://answers.are.signs.of.life.connector/work"),
		pub.Timeout(8*time.Second),
	))
	assert.Len(got, n)
}

// TestConnector_NopInBusyInbox checks that a unicast whose responders all sent a nop fails with no answer also if other messages keep
// it from ending with the last nop, until it is cancelled or its time budget runs out.
func TestConnector_NopInBusyInbox(t *testing.T) {
	t.Parallel()
	const hostname = "nop.in.busy.inbox.connector"
	release := make(chan struct{})
	server, client := answersPair(t, hostname, func(w http.ResponseWriter, r *http.Request) error {
		<-release
		return nil
	})
	defer close(release)

	message := func(opCode string, fromID string, statusCode int) *http.Response {
		res := &http.Response{
			StatusCode: statusCode,
			Header:     http.Header{},
			Body:       http.NoBody,
		}
		frame.Of(res).SetOpCode(opCode)
		frame.Of(res).SetFromID(fromID)
		return res
	}
	for _, isCancelled := range []bool{true, false} {
		// Where the caller is held until its budget ran out, before it reads the last nop
		checkpoint := checkpointAckTimerFired
		if isCancelled {
			checkpoint = checkpointCallerDone
		}
		defer client.seams.Resume(checkpoint)
		for range 10 {
			assert := testarossa.For(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			closed := client.seams.Visits(checkpointAckTimerFired)
			client.seams.Break(checkpoint)
			paused := client.seams.Waiter(checkpoint)
			budget := 8 * client.networkRoundtrip
			done := make(chan error, 1)
			go func() {
				done <- errors.CatchPanic(func() error {
					_, err := client.Request(ctx, pub.GET("https://"+hostname+"/answers"), pub.Timeout(budget))
					return err
				})
			}()
			if isCancelled {
				assert.True(awaitVisits(client, checkpointAckTimerFired, closed+1))
				cancel()
			}
			select {
			case <-paused:
			case err := <-done:
				// The cancellation came before the caller awaited its replies again, which ends the request at once
				assert.True(errors.Is(err, context.Canceled))
				client.seams.Resume(checkpoint)
				continue
			}
			time.Sleep(budget)
			var wg sync.WaitGroup
			for _, box := range client.reqs.Snapshot() {
				box.Push(message(frame.OpCodeNop, server.ID(), http.StatusOK))
				for range 4 {
					wg.Go(func() {
						for range 1000 {
							if !box.Push(message(frame.OpCodeAck, "id-other", http.StatusProcessing)) {
								return // The request ended
							}
						}
					})
				}
			}
			client.seams.Resume(checkpoint)
			err := <-done
			wg.Wait()
			if !assert.Equal("undelivered", errors.FaultCode(err)) || !assert.Contains(err, "no answer") {
				break
			}
		}
	}
}
