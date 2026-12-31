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
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/cfg"
	"github.com/microbus-io/fabric/dlru"
	"github.com/microbus-io/fabric/httpx"
	"github.com/microbus-io/fabric/internal/keystore"
	"github.com/microbus-io/fabric/internal/transport"
	"github.com/microbus-io/fabric/internal/utils"
	"github.com/microbus-io/fabric/lru"
	"github.com/microbus-io/fabric/service"
	"github.com/microbus-io/fabric/sub"
	"github.com/microbus-io/seamster"

	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Ensure interfaces
var (
	_ = service.Service(&Connector{})
)

/*
Connector is the base class of a microservice. It connects the microservice to the NATS messaging bus, and provides it
with communication with other microservices, configuration, logging, metrics, tracing, tickers, resource files, etc.

Set up the microservice, such as with [Connector.DefineConfig] and [Connector.Subscribe], before you call
[Connector.Startup]. Startup fails if one of these calls failed, so you may ignore their errors. Check the errors of the
calls that you make in OnStartup or later.
*/
type Connector struct {
	hostname    string
	id          string
	deployment  string
	description string
	version     int
	locality    string

	onStartup       service.StartupHandler
	onShutdown      service.ShutdownHandler
	lifetimeCtx     context.Context
	lifetimeCancel  context.CancelFunc
	runtimeCtx      context.Context
	runtimeCancel   context.CancelFunc
	lifetimeOps     atomic.Int32
	runtimeOps      atomic.Int32
	activations     atomic.Uint64
	onStartupCalled bool
	initErr         error
	startupTime     time.Time

	metricsHandler    http.Handler
	metricLock        sync.RWMutex
	meterProvider     *sdkmetric.MeterProvider
	meter             metric.Meter
	metricInstruments map[string]*metricInstrument
	meterOTLPKey      string
	stopMetricsExport context.CancelFunc

	traceProvider  atomic.Pointer[sdktrace.TracerProvider] // Handlers that outlive the drains read it and the tracer
	tracer         atomic.Pointer[trace.Tracer]
	traceProcessor *selectiveProcessor
	spanProcessor  sdktrace.SpanProcessor
	spanExporter   *discardingSpanExporter
	traceOTLPKey   string

	transportConn transport.Conn
	responseSub   *transport.Subscription
	subs          utils.SyncMap[string, *sub.Subscription]
	subsLock      sync.Mutex // Guards the transport handles of every subscription
	phase         atomic.Int32
	plane         string
	subsActivated bool // Set once the automatic subscriptions are activated, cleared once they are taken off; guarded by subsLock

	reqs              utils.SyncMap[string, *inbox]
	networkRoundtrip  time.Duration
	defaultTimeBudget time.Duration
	maxTimeBudget     time.Duration
	maxCallDepth      int
	maxFragmentSize   int64
	ackTimeout        time.Duration
	heartbeat         time.Duration // The interval of the heartbeats that a request asks for
	minHeartbeat      time.Duration // The shortest interval of the heartbeats that a responder sends

	requestDefrags  *defragCache[*httpx.DefragRequest]
	responseDefrags *defragCache[*httpx.DefragResponse]

	knownResponders           *lru.Cache[string, map[string]bool]
	knownRespondersEpoch      uint64
	knownRespondersHostEpochs map[string]uint64
	knownRespondersLock       sync.Mutex
	cachedMulticasts          *lru.Cache[string, cachedMulticast]
	postRequestData           *lru.Cache[string, string]
	localResponder            *lru.Cache[string, string]

	configs          map[string]*cfg.Config
	configDirty      map[string]bool   // Guarded by configLock
	configSetEarly   bool              // SetConfig was called before startup, guarded by configLock
	configFileValues map[string]string // The values of the config files, read once, guarded by refreshLock
	configLock       sync.Mutex
	refreshLock      chan struct{}
	configCallbacks  atomic.Int32 // The config callbacks running

	// logger is atomic because request handlers read it concurrently with Shutdown's termLogger, including
	// via in-process short-circuit deliveries from a peer connector that is shutting down at the same time.
	logger       atomic.Pointer[slog.Logger]
	logDebug     bool
	logProvider  *sdklog.LoggerProvider
	logProcessor sdklog.Processor
	logOTLPKey   string

	tickers     map[string]*tickerCallback
	tickersLock sync.Mutex

	resourcesFS fs.FS

	distribCacheNames map[string]bool // The lowercase names of the distributed caches created
	distribCacheLock  sync.Mutex
	stringBundle      map[string]map[string]string

	actorKeys *keystore.Store

	underTest     bool
	underTestName string
	seams         *seamster.Seamster
}

// NewConnector constructs a new Connector without a hostname. Set one with [Connector.SetHostname] before you subscribe
// endpoints or start up the microservice.
func NewConnector() *Connector {
	c := &Connector{
		id:                idPrefix + strings.ToLower(utils.RandomIdentifier(10)),
		configs:           map[string]*cfg.Config{},
		configDirty:       map[string]bool{},
		refreshLock:       make(chan struct{}, 1),
		networkRoundtrip:  300 * time.Millisecond,
		defaultTimeBudget: 15 * time.Minute,
		maxTimeBudget:     15 * time.Minute,
		ackTimeout:        300 * time.Millisecond,
		heartbeat:         5 * time.Second,
		minHeartbeat:      time.Second,
		maxCallDepth:      64,
		tickers:           map[string]*tickerCallback{},
		knownResponders:   lru.New[string, map[string]bool](64<<10, 24*time.Hour), // 64KB
		cachedMulticasts:  lru.New[string, cachedMulticast](64<<10, 300*time.Millisecond),
		postRequestData:   lru.New[string, string](256<<10, time.Minute), // 256KB
		localResponder:    lru.New[string, string](64<<10, 24*time.Hour), // 64KB
		metricInstruments: map[string]*metricInstrument{},
		requestDefrags:    newDefragCache[*httpx.DefragRequest]("undelivered"),
		responseDefrags:   newDefragCache[*httpx.DefragResponse]("severed"),
		maxFragmentSize:   1 << 20, // 1MB
	}
	c.lifetimeCtx, c.lifetimeCancel = context.WithCancel(context.Background())
	c.runtimeCtx, c.runtimeCancel = context.WithCancel(c.lifetimeCtx)
	c.underTestName, c.underTest = utils.Testing()
	c.seams = seamster.New(c.underTest)
	c.actorKeys = keystore.New(c.fetchActorKeys, c.goLifetime, keystore.FetchTimeout(c.jwksFetchTimeout))
	c.defineCommonMetrics()
	c.SetResFSDir(".")
	return c
}

// New constructs a new Connector with the given hostname, such as my.service.example. If the hostname is not valid, New
// still returns a Connector, but the Connector fails to start up.
func New(hostname string) *Connector {
	c := NewConnector()
	c.SetHostname(hostname)
	return c
}

// Init calls the initializer with the connector and returns the connector, so that you can create and set up a
// microservice in a single statement. Call it before the microservice starts up. If the initializer returns an error,
// the microservice fails to start up.
func (c *Connector) Init(initializer func(c *Connector) (err error)) *Connector {
	c.captureInitErr(initializer(c))
	return c
}

// ID returns the unique identifier of this replica of the microservice. A request whose hostname is the ID, a dot and
// the hostname of the microservice reaches this replica only.
func (c *Connector) ID() string {
	return c.id
}

/*
SetHostname sets the hostname of the microservice, such as my.service.example. It must be called before the microservice
starts up. The relative routes of the subscriptions made so far move to the new hostname, and SetHostname returns an
error if one of them then overlaps with another.

A hostname consists of segments of lowercase letters, digits and hyphens, separated by single dots, and has at most 252
characters. It may not start with id-, loc- or ext-, which are reserved, nor be "all" or "null", nor end in ".all".
*/
func (c *Connector) SetHostname(hostname string) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	if err := httpx.ValidateHostname(hostname); err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	c.hostname = hostname
	// The routes of the subscriptions made so far are relative to the hostname
	c.subsLock.Lock()
	defer c.subsLock.Unlock()
	for _, s := range c.subs.Values() {
		err := s.RefreshHostname(hostname)
		if err != nil {
			return c.captureInitErr(errors.Trace(err))
		}
	}
	for _, s := range c.subs.Values() {
		err := c.checkPrivatePort(s)
		if err != nil {
			return c.captureInitErr(errors.Trace(err))
		}
		err = c.checkSubOverlap(s)
		if err != nil {
			return c.captureInitErr(errors.Trace(err))
		}
	}
	return nil
}

// Hostname returns the hostname of the microservice.
// A microservice is addressable by its hostname.
func (c *Connector) Hostname() string {
	return c.hostname
}

// SetDescription sets a human-friendly description of the microservice.
func (c *Connector) SetDescription(description string) error {
	c.description = description
	return nil
}

// Description returns the human-friendly description of the microservice.
func (c *Connector) Description() string {
	return c.description
}

// SetVersion sets the sequential version number of the microservice. It must be called before the microservice starts
// up. A negative version is an error.
func (c *Connector) SetVersion(version int) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	if version < 0 {
		return c.captureInitErr(errors.New("negative version '%d'", version))
	}
	c.version = version
	return nil
}

// Version returns the sequential version number of the microservice.
func (c *Connector) Version() int {
	return c.version
}

// Deployment environments of a microservice, as returned by [Connector.Deployment].
const (
	PROD    string = "PROD"    // PROD for a production environment
	LAB     string = "LAB"     // LAB for all non-production environments such as dev integration, test, staging, etc.
	LOCAL   string = "LOCAL"   // LOCAL when developing on the local machine
	TESTING string = "TESTING" // TESTING when running inside a testing app
)

/*
Deployment returns the deployment environment that the microservice is running in:
  - PROD for a production environment
  - LAB for all non-production environments such as dev integration, test, staging, etc.
  - LOCAL when developing on the local machine
  - TESTING when running inside a testing app

If not explicitly set, it is the value of the MICROBUS_DEPLOYMENT environment variable. If that is not set either, it is
TESTING under go test, PROD if MICROBUS_NATS names a server that is not on the local machine, and LOCAL otherwise. Until
the microservice starts up, only a value that was explicitly set is returned.
*/
func (c *Connector) Deployment() string {
	return c.deployment
}

/*
SetDeployment sets what deployment environment the microservice is running in. It must be called before the microservice
starts up, and overrides the MICROBUS_DEPLOYMENT environment variable. Setting an empty value clears this override.
Adding the microservice to an application replaces the value with that of the application.

Valid values, in either case, are:
  - PROD for a production environment
  - LAB for all non-production environments such as dev integration, test, staging, etc.
  - LOCAL when developing on the local machine
  - TESTING when running inside a testing app
*/
func (c *Connector) SetDeployment(deployment string) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	return c.captureInitErr(c.setDeployment(deployment))
}

// setDeployment validates the deployment and sets it.
func (c *Connector) setDeployment(deployment string) error {
	deployment = strings.ToUpper(deployment)
	if deployment != "" && deployment != PROD && deployment != LAB && deployment != LOCAL && deployment != TESTING {
		return errors.New("invalid deployment '%s'", deployment)
	}
	c.deployment = deployment
	return nil
}

/*
Plane returns the prefix of all communications sent or received by this microservice. It is used to isolate
communication among a group of microservices over a NATS cluster that is shared with other microservices.

An application that runs with RunInTest sets a random plane. If none is explicitly set, it is the value of the
MICROBUS_PLANE environment variable. If that is not set either, it is unique to the running test under go test.
Otherwise, in LOCAL, it is the lowercase name of the directory of the project's go.mod, or a hash of that name if it
contains characters other than letters and digits. In any other deployment, or if there is no go.mod, it is "microbus".
Until the microservice starts up, only a value that was explicitly set is returned.
*/
func (c *Connector) Plane() string {
	return c.plane
}

/*
SetPlane sets a unique prefix for all communications sent or received by this microservice. A plane is used to isolate
communication among a group of microservices over a NATS cluster that is shared with other microservices, so set the
same plane on all the microservices of the group.

SetPlane must be called before the microservice starts up, and overrides the MICROBUS_PLANE environment variable. The
plane can only contain letters and digits, and is case-sensitive. Setting an empty value clears this override. Adding the
microservice to an application replaces the plane with that of the application.
*/
func (c *Connector) SetPlane(plane string) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	return c.captureInitErr(c.setPlane(plane))
}

// setPlane validates the plane and sets it.
func (c *Connector) setPlane(plane string) error {
	if match, _ := regexp.MatchString(`^[0-9a-zA-Z]*$`, plane); !match {
		return errors.New("invalid plane: %s", plane)
	}
	c.plane = plane
	return nil
}

/*
SetLocality sets the geographic locality of the microservice, which is used to optimize routing. It must be called
before the microservice starts up, and overrides the MICROBUS_LOCALITY environment variable. Setting an empty value
clears this override.

Localities are hierarchical with the broadest identifier first, separated by hyphens, similar to AWS region/AZ
identifiers such as "us-west-b-1" or arbitrarily "europe-italy-rome". Only lowercase letters, numbers and hyphens are
allowed. DNS-style dot notation with the most specific identifier first is also accepted: "1.b.west.us" is equivalent to
"us-west-b-1".

The special values "AWS" or "GCP", in either case, determine the locality at startup from the cloud provider's meta-data
servers. If the servers do not provide it, the microservice fails to start up.
*/
func (c *Connector) SetLocality(locality string) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	return c.captureInitErr(c.setLocality(locality))
}

// setLocality validates the locality and sets it.
func (c *Connector) setLocality(locality string) error {
	if locality == "" {
		c.locality = ""
		return nil
	}
	switch strings.ToUpper(locality) {
	case "AWS", "GCP":
		locality = strings.ToLower(locality)
	}
	if strings.Contains(locality, ".") {
		// DNS-style dot notation: reverse segment order so the broadest identifier comes first,
		// then join with hyphens. This is the canonical hyphen-form that gets validated and stored.
		parts := strings.Split(locality, ".")
		for i := range len(parts) / 2 {
			parts[i], parts[len(parts)-1-i] = parts[len(parts)-1-i], parts[i]
		}
		locality = strings.Join(parts, "-")
	}
	if err := httpx.ValidateHostname(locality); err != nil {
		return errors.Trace(err)
	}
	c.locality = locality
	return nil
}

// Locality returns the geographic locality of the microservice, with the broadest identifier first, such as
// "us-west-b-1". It is empty if no locality is set. One that comes from the MICROBUS_LOCALITY environment variable or the
// cloud provider is known once OnStartup is called.
func (c *Connector) Locality() string {
	return c.locality
}

/*
NewDistribCache creates a cache that stores data among all the replicas of the microservice. Create the cache in
OnStartup and close it in OnShutdown. A cache left open when OnShutdown returns is taken off the bus and logged.

The name tells the microservice's caches apart. It is a letter followed by letters or digits, and can be used only once,
regardless of case, even after the cache is closed. Each replica holds at most maxMemory bytes of the cache, and each
element is kept for at most maxAge from when it was stored, however often it is loaded. A maxMemory or maxAge of zero or
less disables the cache, which then stores nothing, so that a config can turn it off.

A distributed cache is slower than a local cache, since its operations cross the network, but its capacity grows with
the number of replicas. A load does not return a value older than one that a completed store or delete left, other than
after a rare failure, such as when a replica is cut off from NATS. Elements can be lost at any time, among others
whenever a replica joins or leaves, so cache only what can be computed again, and do not use the cache to share state
among replicas.
*/
func (c *Connector) NewDistribCache(ctx context.Context, name string, maxMemory int, maxAge time.Duration) (cache *dlru.Cache, err error) {
	key := strings.ToLower(name)
	c.distribCacheLock.Lock()
	if c.distribCacheNames[key] {
		c.distribCacheLock.Unlock()
		return nil, errors.New("cache name '%s' is already used", name)
	}
	if c.distribCacheNames == nil {
		c.distribCacheNames = map[string]bool{}
	}
	c.distribCacheNames[key] = true
	c.distribCacheLock.Unlock()

	cache, err = dlru.NewCache(ctx, c, name)
	if err == nil {
		err = cache.SetMaxMemory(maxMemory)
		if err == nil {
			err = cache.SetMaxAge(maxAge)
		}
		if err != nil {
			cache.Close(ctx)
		}
	}
	if err != nil {
		c.distribCacheLock.Lock()
		delete(c.distribCacheNames, key)
		c.distribCacheLock.Unlock()
		return nil, errors.Trace(err)
	}
	return cache, nil
}

/*
ExternalizeURL converts an internal Microbus URL to the root-relative URL at which the HTTP ingress proxy exposes it. A
path that starts with / is taken to be on the hostname of this microservice. A URL that is relative to the current page
is returned as is.

The result has no scheme or host, so a browser resolves it against the page it is on, and it never starts with // or \,
which a browser would read as a link to another host. A link that must work outside the request, such as in an email,
needs an absolute URL, which an app configures rather than derives from a request.

Examples:
  - https://my.host/my/path -> /my.host/my/path
  - //other.host:123/other/path -> /other.host:123/other/path
  - /my/path -> /my.host/my/path
  - ../my-other/path -> ../my-other/path
*/
func (c *Connector) ExternalizeURL(ctx context.Context, internalURL string) string {
	// Read the URL as a browser would: without tabs and newlines, and without leading or trailing spaces and controls
	u := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, internalURL)
	u = strings.TrimFunc(u, func(r rune) bool { return r <= ' ' })
	scheme, rest, found := strings.Cut(u, ":")
	if found && isURLScheme(scheme) {
		return "/" + strings.TrimLeft(rest, `/\`)
	}
	if strings.HasPrefix(u, "//") || strings.HasPrefix(u, `\`) || strings.HasPrefix(u, `/\`) {
		return "/" + strings.TrimLeft(u, `/\`)
	}
	if strings.HasPrefix(u, "/") {
		return "/" + c.hostname + u
	}
	return u
}

// isURLScheme reports whether the text is a URL scheme: a letter followed by letters, digits, +, - or dots.
func isURLScheme(text string) bool {
	if text == "" {
		return false
	}
	for i, c := range text {
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && (c < '0' || c > '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}
