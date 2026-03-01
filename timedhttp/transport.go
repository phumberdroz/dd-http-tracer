package timedhttp

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"

	"github.com/DataDog/dd-trace-go/v2/ddtrace/ext"
	"github.com/DataDog/dd-trace-go/v2/ddtrace/tracer"
)

// Config lets you customize the timed transport.
type Config struct {
	Base           http.RoundTripper
	Service        string
	RequestSpan    string
	ResourceNamer  func(*http.Request) string
}

const (
	defaultRequestSpanName = "http.client.request"
	defaultServiceName    = "whatsmyip-demo"
	defaultComponent      = "net/http"
)

// Option customizes a [Transport].
type Option func(*Transport)

// NewTransport creates a round-tripper that creates a parent request span and explicit child spans
// for timing phases (dns, connect, tls, send, first byte).
func NewTransport(opts ...Option) *Transport {
	cfg := &Config{
		Base:        http.DefaultTransport,
		Service:     defaultServiceName,
		RequestSpan: defaultRequestSpanName,
		ResourceNamer: func(req *http.Request) string {
			if req == nil {
				return defaultRequestSpanName
			}
			return fmt.Sprintf("%s %s", req.Method, req.URL.Path)
		},
	}
	t := &Transport{
		config: cfg,
	}

	for _, opt := range opts {
		opt(t)
	}

	if t.Base == nil {
		t.Base = http.DefaultTransport
	}
	if t.config == nil {
		t.config = cfg
	}
	if t.config.Base == nil {
		t.config.Base = http.DefaultTransport
	}

	return t
}

// NewClient wraps a [Transport] in an [http.Client].
func NewClient(opts ...Option) *http.Client {
	return &http.Client{
		Transport: NewTransport(opts...),
	}
}

// WithService sets the Datadog service tag on created spans.
func WithService(service string) Option {
	return func(t *Transport) {
		t.config.Service = service
	}
}

// WithRoundTripper sets the underlying transport.
func WithRoundTripper(rt http.RoundTripper) Option {
	return func(t *Transport) {
		t.config.Base = rt
	}
}

// WithRequestSpanName overrides the request span operation.
func WithRequestSpanName(name string) Option {
	return func(t *Transport) {
		t.config.RequestSpan = name
	}
}

// WithResourceNamer customizes the resource tag for request spans.
func WithResourceNamer(namer func(*http.Request) string) Option {
	return func(t *Transport) {
		t.config.ResourceNamer = namer
	}
}

// Transport is an importable round-tripper that creates explicit child spans for timing.
type Transport struct {
	config *Config
	Base   http.RoundTripper
}

func (t *Transport) resolveTransport() http.RoundTripper {
	if t.Base != nil {
		return t.Base
	}
	if t.config != nil && t.config.Base != nil {
		return t.config.Base
	}
	return http.DefaultTransport
}

func (t *Transport) resolveService() string {
	if t.config == nil {
		return defaultServiceName
	}
	if t.config.Service == "" {
		return defaultServiceName
	}
	return t.config.Service
}

func (t *Transport) resolveRequestSpan() string {
	if t.config == nil || t.config.RequestSpan == "" {
		return defaultRequestSpanName
	}
	return t.config.RequestSpan
}

func (t *Transport) resolveResourceNamer(req *http.Request) func(*http.Request) string {
	if t.config == nil || t.config.ResourceNamer == nil {
		return func(req *http.Request) string {
			return fmt.Sprintf("%s %s", req.Method, req.URL.Path)
		}
	}
	return t.config.ResourceNamer
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.resolveTransport()

	requestSpan, tracedCtx := tracer.StartSpanFromContext(
		req.Context(),
		t.resolveRequestSpan(),
		tracer.Tag(ext.SpanKind, "client"),
		tracer.Tag(ext.Component, defaultComponent),
		tracer.Tag(ext.ServiceName, t.resolveService()),
		tracer.Tag(ext.HTTPMethod, req.Method),
		tracer.Tag(ext.HTTPURL, req.URL.String()),
		tracer.Tag(ext.ResourceName, t.resolveResourceNamer(req)(req)),
	)
	defer requestSpan.Finish()

	collector := newHTTPClientTimingCollector(tracedCtx, t.resolveService())
	collector.startTiming(&collector.send, map[string]interface{}{"http.send.started": true})

	withTrace := req.WithContext(httptrace.WithClientTrace(tracedCtx, collector.clientTrace(req.URL.Host)))
	resp, err := base.RoundTrip(withTrace)

	if err != nil {
		requestSpan.SetTag(ext.Error, true)
		requestSpan.SetTag(ext.ErrorMsg, err.Error())
		collector.finishOpenSpans(err)
		return nil, err
	}

	requestSpan.SetTag(ext.HTTPCode, resp.StatusCode)
	collector.finishOpenSpans(nil)
	return resp, nil
}

type timingPhase struct {
	span     *tracer.Span
	active   bool
	started  time.Time
	op       string
	errStage string
}

type httpClientTimingCollector struct {
	service string
	ctx     context.Context
	mu      sync.Mutex

	send      timingPhase
	dns       timingPhase
	getConn   timingPhase
	connect   timingPhase
	tls       timingPhase
	firstByte timingPhase
}

func newHTTPClientTimingCollector(ctx context.Context, service string) *httpClientTimingCollector {
	return &httpClientTimingCollector{
		service: service,
		ctx:     ctx,
		send: timingPhase{
			op:       "http.client.send",
			errStage: "http.send.error",
		},
		dns: timingPhase{
			op:       "http.client.dns",
			errStage: "http.dns.error",
		},
		getConn: timingPhase{
			op:       "http.client.get_conn",
			errStage: "http.get_conn.error",
		},
		connect: timingPhase{
			op:       "http.client.connect",
			errStage: "http.connect.error",
		},
		tls: timingPhase{
			op:       "http.client.tls",
			errStage: "http.tls.error",
		},
		firstByte: timingPhase{
			op:       "http.client.first_byte",
			errStage: "http.first_byte.error",
		},
	}
}

func (c *httpClientTimingCollector) clientTrace(host string) *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GetConn: func(hostPort string) {
			c.startTiming(&c.getConn, map[string]interface{}{
				"network.destination.name": host,
				"network.destination.port": hostPort,
			})
		},
		GotConn: func(info httptrace.GotConnInfo) {
			c.finishTiming(&c.getConn, nil, map[string]interface{}{
				"http.got_conn.reused":    info.Reused,
				"http.got_conn.was_idle":  info.WasIdle,
				"http.got_conn.idle_time_ms": info.IdleTime.Milliseconds(),
			})
		},
		DNSStart: func(info httptrace.DNSStartInfo) {
			c.startTiming(&c.dns, map[string]interface{}{
				"http.dns.host": info.Host,
			})
		},
		DNSDone: func(info httptrace.DNSDoneInfo) {
			c.finishTiming(&c.dns, info.Err, map[string]interface{}{
				"http.dns.count": len(info.Addrs),
			})
		},
		ConnectStart: func(network, addr string) {
			c.startTiming(&c.connect, map[string]interface{}{
				"network.type":  network,
				"network.dest":  addr,
				"phase":         "connect",
				"net.protocol":  network,
			})
		},
		ConnectDone: func(network, addr string, err error) {
			c.finishTiming(&c.connect, err, map[string]interface{}{
				"network.type": network,
				"network.dest": addr,
			})
		},
		TLSHandshakeStart: func() {
			c.startTiming(&c.tls, nil)
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			c.finishTiming(&c.tls, err, nil)
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			c.finishTiming(&c.send, info.Err, nil)
			if info.Err != nil {
				c.startTiming(&c.firstByte, map[string]interface{}{
					"http.first_byte.started": false,
				})
				c.finishTiming(&c.firstByte, info.Err, map[string]interface{}{
					"error": "wrote_request_failed",
				})
				return
			}
			c.startTiming(&c.firstByte, map[string]interface{}{
				"http.first_byte.started": true,
			})
		},
		GotFirstResponseByte: func() {
			c.finishTiming(&c.firstByte, nil, map[string]interface{}{
				"http.first_byte.received": true,
			})
		},
	}
}

func (c *httpClientTimingCollector) startTiming(phase *timingPhase, tags map[string]interface{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if phase.active {
		return
	}
	phase.active = true
	phase.started = time.Now()

	opts := []tracer.StartSpanOption{
		tracer.Tag(ext.ServiceName, c.service),
		tracer.Tag(ext.Component, defaultComponent),
		tracer.Tag("timing.phase", phase.op),
	}
	for key, value := range tags {
		opts = append(opts, tracer.Tag(key, value))
	}

	span, _ := tracer.StartSpanFromContext(c.ctx, phase.op, opts...)
	phase.span = span
}

func (c *httpClientTimingCollector) finishTiming(phase *timingPhase, err error, tags map[string]interface{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !phase.active || phase.span == nil {
		return
	}
	for key, value := range tags {
		phase.span.SetTag(key, value)
	}
	if err != nil {
		phase.span.SetTag(ext.Error, true)
		phase.span.SetTag(ext.ErrorMsg, err.Error())
		phase.span.SetTag(phase.errStage, err.Error())
	}
	phase.span.SetTag("duration_ms", time.Since(phase.started).Milliseconds())
	phase.span.Finish()
	phase.active = false
	phase.span = nil
}

func (c *httpClientTimingCollector) finishOpenSpans(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	finishOpen := func(phase *timingPhase) {
		if !phase.active || phase.span == nil {
			return
		}
		if err != nil {
			phase.span.SetTag(ext.Error, true)
			phase.span.SetTag(ext.ErrorMsg, err.Error())
		}
		phase.span.SetTag("duration_ms", time.Since(phase.started).Milliseconds())
		phase.span.Finish()
		phase.active = false
		phase.span = nil
	}

	finishOpen(&c.send)
	finishOpen(&c.getConn)
	finishOpen(&c.dns)
	finishOpen(&c.connect)
	finishOpen(&c.tls)
	finishOpen(&c.firstByte)
}
