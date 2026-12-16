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
Connector is the base class of a microservice.
It provides the microservice such functions as connecting to the NATS messaging bus,
communications with other microservices, logging, config, etc.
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

// NewConnector constructs a new Connector.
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
		requestDefrags:    newDefragCache[*httpx.DefragRequest](),
		responseDefrags:   newDefragCache[*httpx.DefragResponse](),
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

// New constructs a new Connector with the given hostname.
func New(hostname string) *Connector {
	c := NewConnector()
	c.SetHostname(hostname)
	return c
}

// Init enables a single-statement pattern for initializing the connector.
func (c *Connector) Init(initializer func(c *Connector) (err error)) *Connector {
	c.captureInitErr(initializer(c))
	return c
}

// ID is a unique identifier of a particular instance of the microservice
func (c *Connector) ID() string {
	return c.id
}

// SetHostname sets the hostname of the microservice, such as my.service.example, which must be valid per
// [httpx.ValidateHostname]. It must be called before the microservice starts. The relative routes of the subscriptions
// made so far move to the new hostname, and it returns an error if one of them then overlaps with another.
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
		err := c.checkSubOverlap(s)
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

// SetVersion sets the sequential version number of the microservice.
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

// Version is the sequential version number of the microservice.
func (c *Connector) Version() int {
	return c.version
}

// Deployment environments
const (
	PROD    string = "PROD"    // PROD for a production environment
	LAB     string = "LAB"     // LAB for all non-production environments such as dev integration, test, staging, etc.
	LOCAL   string = "LOCAL"   // LOCAL when developing on the local machine
	TESTING string = "TESTING" // TESTING when running inside a testing app
)

// Deployment indicates what deployment environment the microservice is running in:
// PROD for a production environment;
// LAB for all non-production environments such as dev integration, test, staging, etc.;
// LOCAL when developing on the local machine;
// TESTING when running inside a testing app.
func (c *Connector) Deployment() string {
	return c.deployment
}

// SetDeployment sets what deployment environment the microservice is running in.
// It must be set before startup, and overrides the MICROBUS_DEPLOYMENT environment variable.
// Setting an empty value will clear this override.
//
// Valid values are:
// PROD for a production environment;
// LAB for all non-production environments such as dev integration, test, staging, etc.;
// LOCAL when developing on the local machine;
// TESTING when running inside a testing app.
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

// Plane is a unique prefix set for all communications sent or received by this microservice.
// It is used to isolate communication among a group of microservices over a NATS cluster
// that is shared with other microservices.
// If not explicitly set, it is the value of the MICROBUS_PLANE environment variable. If that is not set either, it is
// a hash of the test's name under go test, the name of the project in LOCAL, and "microbus" in any other deployment.
func (c *Connector) Plane() string {
	return c.plane
}

// SetPlane sets a unique prefix for all communications sent or received by this microservice.
// A plane is used to isolate communication among a group of microservices over a NATS cluster
// that is shared with other microservices.
// It must be set before startup, and overrides the MICROBUS_PLANE environment variable.
// The plane can only contain alphanumeric case-sensitive characters.
// Setting an empty value will clear this override.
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

// SetLocality sets the geographic locality of the microservice which is used to optimize routing.
// Localities are hierarchical with the broadest identifier first, separated by hyphens, similar to AWS region/AZ
// identifiers such as "us-west-b-1" or arbitrarily "europe-italy-rome".
// DNS-style dot notation with the most specific identifier first is also accepted: "1.b.west.us" is equivalent
// to "us-west-b-1".
// Only lowercase letters, numbers and hyphens are allowed.
// The special values "AWS" or "GCP", in either case, determine the locality at startup from the cloud provider's
// meta-data servers.
// It must be set before startup, and overrides the MICROBUS_LOCALITY environment variable.
func (c *Connector) SetLocality(locality string) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	return c.captureInitErr(c.setLocality(locality))
}

// setLocality validates the locality and sets it.
func (c *Connector) setLocality(locality string) error {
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

// Locality returns the geographic locality of the microservice.
func (c *Connector) Locality() string {
	return c.locality
}

// NewDistribCache creates a cache that stores data among all the replicas of the microservice. Each replica holds at
// most maxMemory bytes of it, and each element is kept for at most maxAge from when it was stored, however often it is
// loaded. A maxMemory or maxAge of zero or less disables the cache, which then stores nothing, so that a config can
// turn it off. The name tells the microservice's caches apart: a letter followed by letters or digits, used once per
// startup, regardless of case.
// Create the cache in OnStartup and close it in OnShutdown. A cache left open when OnShutdown returns is taken off the
// bus and reported.
//
// A distributed cache is slower than a local cache, since its operations cross the network, but its capacity grows
// with the number of replicas. A load never returns a value older than one that a completed store or delete left.
// Elements can be lost at any time, among others whenever a replica joins or leaves, so cache only what can be
// computed again, and do not use the cache to share state among replicas.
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
ExternalizeURL converts an internal Microbus URL to the root-relative URL at which the HTTP ingress proxy exposes it.
The internal Microbus URL is assumed relative to the hostname of this connector. Relative URLs are returned as is.
The result has no scheme or host, so a browser resolves it against the page it is on, and it never starts with // or
\, which a browser would read as a link to another host. A link that must work outside the request, such as in an
email, needs an absolute URL, which an app configures rather than derives from a request.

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
