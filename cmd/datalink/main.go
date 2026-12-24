// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Command datalink runs the AIMC mappings of a BaSyx infrastructure.
package main

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/admin"
	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/discovery"
	"github.com/eclipse-basyx/basyx-datalink/internal/dryrun"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/events"
	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox"
	"github.com/eclipse-basyx/basyx-datalink/internal/members"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/reconfig"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
)

func main() {
	luasandbox.ServeWorker()
	path := flag.String("config", os.Getenv("DATALINK_CONFIG"), "path of the configuration file")
	debug := flag.Bool("debug", false, "log at debug level")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, *path, log)
	stop()
	if err != nil {
		log.Error("DataLink stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, path string, log *slog.Logger) error {
	cfg, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("configuration: %w", err)
	}
	if v := cfg.Vault; v.Address != "" {
		roots, err := certificates("vault.ca", v.CA)
		if err != nil {
			return err
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		secrets.UseVault(&secrets.Vault{Address: v.Address, Mount: v.Mount, Token: v.Token,
			Role: v.Kubernetes.Role, AuthMount: v.Kubernetes.Mount, JWTFile: v.Kubernetes.TokenFile,
			Client: &http.Client{Timeout: 10 * time.Second, Transport: transport}, Log: log})
	}
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { log.Warn("telemetry", "error", err) }))
	if cfg.Traces.Endpoint != "" {
		provider, err := tracerProvider(ctx, cfg.Traces.Endpoint)
		if err != nil {
			return err
		}
		// The tracers follow only the first provider; run is called once per
		// process.
		otel.SetTracerProvider(provider)
		defer func() { // last, to send the spans of the stopping plans
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = provider.Shutdown(ctx)
		}()
	}

	httpClient, err := aasHTTPClient(cfg, log)
	if err != nil {
		return err
	}
	var aas aasclient.Submodels = aasclient.Repository{Server: client.Server{HTTPClient: httpClient, BaseURL: cfg.AAS.SubmodelRepository}}
	if cfg.AAS.SubmodelRepository == "" {
		aas = &aasclient.Registries{
			AAS:        client.Server{HTTPClient: httpClient, BaseURL: cfg.AAS.AASRegistry},
			Submodel:   client.Server{HTTPClient: httpClient, BaseURL: cfg.AAS.SubmodelRegistry},
			HTTPClient: httpClient,
			Origins:    cfg.AAS.Origins,
			Log:        log,
		}
	}
	if len(cfg.Allowlist) == 0 {
		log.Warn("the allowlist is empty, so no device can be reached")
	}
	pool := endpoint.NewPool(netguard.New(cfg.Allowlist), secrets.Store(cfg.Credentials), aas, log)
	pool.OPCUAQueueSize = uint32(*cfg.OPCUA.QueueSize)
	if pool.OPCUASecurity, err = opcuaSecurity(cfg); err != nil {
		return err
	}
	if pool.MQTTSecurity, err = mqttSecurity(cfg, log); err != nil {
		return err
	}
	defer pool.Close() // after the runners stop
	var replicas members.Set = members.Single("datalink")
	if cfg.Replicas.Lease == "kubernetes" {
		lease, err := kubernetesLease(cfg.Replicas.Group, log)
		if err != nil {
			return err
		}
		// Not cancelled by the signal: its Lease goes only after the plans stop.
		lctx, stop := context.WithCancel(context.WithoutCancel(ctx))
		done := make(chan struct{})
		go func() { lease.Run(lctx); close(done) }()
		// After the plans stop, so that the others take them only then.
		defer func() { stop(); <-done }()
		replicas = lease
	}
	w := writer.New(aas, cfg.AAS.Writes.MaxPerSecond, log)
	if cfg.Replicas.Lease == "kubernetes" {
		w.Owns = owned(replicas)
		w.CheckInitial = true
	}
	go w.Run(ctx)
	supervisor := runtime.NewSupervisor(pool, w, log)
	if id := cfg.DataQuality.Submodel; id != "" {
		repo := aasclient.Repository{Server: client.Server{HTTPClient: dataquality.Client(httpClient), BaseURL: cfg.AAS.SubmodelRepository}}
		go supervisor.Publish(ctx, repo, id, owned(replicas))
	}
	devices := writer.NewDevices(pool, cfg.Devices.Writes.MaxPerSecond, log)
	devices.Owns = owned(replicas)
	supervisor.Devices, supervisor.WroteTo, supervisor.Retain = devices, w.WroteTo, w.Retain
	if cfg.Metrics.Listen != "" {
		_, stopMetrics, err := serveMetrics(cfg.Metrics.Listen, supervisor.Status, w, log)
		if err != nil {
			return err
		}
		defer stopMetrics()
	}
	workers := luasandbox.NewWorkers(cfg.Lua.Workers, int64(cfg.Lua.MemoryLimitMiB)<<20, log)
	defer workers.Close() // after the plans stop
	defer supervisor.StopAll()

	options := plan.Options{
		Companion:      cfg.DataQuality,
		OutputPolicy:   cfg.OutputPolicy,
		Freshness:      cfg.Freshness,
		Queues:         cfg.AAS.Writes.Queues,
		DefaultPolling: cfg.Polling.Default,
		MinimumPolling: cfg.Polling.Minimum,
		Lua: luasandbox.Limits{
			Timeout:         cfg.Lua.Timeout,
			CallStackSize:   cfg.Lua.CallStackSize,
			RegistryMaxSize: cfg.Lua.RegistryMaxSize,
			Workers:         workers,
		},
		CAN:    cfg.Devices.CAN,
		BACnet: cfg.Devices.BACnet,
		Writes: cfg.Devices.Writes.Allow,
		Events: cfg.Events.Source != "none",
	}
	log.Info("DataLink started", "repository", cfg.AAS.SubmodelRepository,
		"aasRegistry", cfg.AAS.AASRegistry, "submodelRegistry", cfg.AAS.SubmodelRegistry,
		"events", cfg.Events.Source, "resync", cfg.Events.Resync.String())

	// The feed starts before the first discovery, so that no change between
	// the two is missed; the loop applies its events after the discovery.
	in := make(chan events.Event, 1024)
	lost := make(chan struct{}, 1)
	deliver := func(e events.Event) {
		select {
		case in <- e:
		case <-ctx.Done():
		}
	}
	missed := func() {
		select {
		case lost <- struct{}{}:
		default:
		}
	}
	switch cfg.Events.Source {
	case "feed":
		feed := &events.Feed{URL: cfg.Events.Feed.URL, Interval: cfg.Events.Feed.Interval, Client: httpClient, Log: log}
		go feed.Run(ctx, time.Now(), deliver, missed)
	case "mqtt":
		m := cfg.Events.MQTT
		broker, err := url.Parse(m.Broker)
		if err != nil {
			return fmt.Errorf("events.mqtt.broker: %w", err)
		}
		roots, err := certificates("events.mqtt.ca", m.CA)
		if err != nil {
			return err
		}
		cert, err := clientCertificate("events.mqtt", m.Certificate, m.Key, log)
		if err != nil {
			return err
		}
		source := &events.MQTT{Broker: broker, TopicPrefix: m.TopicPrefix, ClientID: m.ClientID, RootCAs: roots, ClientCertificate: cert, Log: log,
			Credential: credential("events.mqtt", m.Username, m.Password)}
		// The broker keeps sending while a discovery runs. The queue keeps
		// one event per submodel and change; past that, a full discovery
		// covers the dropped events.
		go source.Run(ctx, events.Coalesce(ctx, in, 10000, missed), missed)
	case "amqp":
		a := cfg.Events.AMQP
		broker, err := url.Parse(a.Broker)
		if err != nil {
			return fmt.Errorf("events.amqp.broker: %w", err)
		}
		roots, err := certificates("events.amqp.ca", a.CA)
		if err != nil {
			return err
		}
		cert, err := clientCertificate("events.amqp", a.Certificate, a.Key, log)
		if err != nil {
			return err
		}
		source := &events.AMQP{Broker: broker, Address: a.Address, HostName: a.HostName, RootCAs: roots, ClientCertificate: cert, Log: log,
			Credential: credential("events.amqp", a.Username, a.Password)}
		go source.Run(ctx, deliver, missed)
	case "kafka":
		k := cfg.Events.Kafka
		roots, err := certificates("events.kafka.ca", k.CA)
		if err != nil {
			return err
		}
		cert, err := clientCertificate("events.kafka", k.Certificate, k.Key, log)
		if err != nil {
			return err
		}
		source := &events.Kafka{Brokers: k.Brokers, Topic: k.Topic, TLS: k.TLS, RootCAs: roots, ClientCertificate: cert, SASL: k.SASL, Log: log,
			Credential: credential("events.kafka", k.Username, k.Password)}
		go source.Run(ctx, time.Now(), deliver, missed)
	}
	loop := &reconfig.Loop{
		Load:     loader{aas, options},
		Members:  replicas,
		Apply:    supervisor.Apply,
		Resync:   cfg.Events.Resync,
		Debounce: 500 * time.Millisecond,
		Log:      log,
		Trigger:  supervisor.Trigger,
	}
	if cfg.Admin.Listen != "" {
		_, stopAdmin, err := serveAdmin(cfg, admin.API{Browser: pool, Tester: dryrun.Tester{AAS: aas, Sources: pool, Options: options}, Plans: supervisor.Status, Ready: ready(loop.Ready, replicas), Reload: missed, Log: log})
		if err != nil {
			return err
		}
		defer stopAdmin() // before the pool closes
	}
	loop.Run(ctx, in, lost)
	return nil
}

// serveAdmin serves the admin API at the returned address until the
// returned func stops it, and with it the requests still running. The
// caller's authentication comes from the configuration.
func serveAdmin(cfg *config.Config, api admin.API) (string, func(), error) {
	switch o := cfg.Admin.OIDC; {
	case cfg.Admin.Token != (secrets.Secret{}):
		token, err := cfg.Admin.Token.Read()
		if err != nil {
			return "", nil, fmt.Errorf("admin.token: %w", err)
		}
		if len(token) < 16 {
			return "", nil, errors.New("admin.token must have at least 16 characters")
		}
		api.Auth = admin.Token(token)
	case o.Issuer != "":
		api.Auth = &admin.OIDC{Issuer: o.Issuer, Audience: o.Audience, JWKSURL: o.JWKSURL, RolesClaim: o.RolesClaim,
			Client: &http.Client{Timeout: 10 * time.Second}, Log: api.Log}
	default:
		api.Log.Info("the admin API serves only the probes, since neither admin.token nor admin.oidc is set")
	}
	l, err := net.Listen("tcp", cfg.Admin.Listen)
	if err != nil {
		return "", nil, fmt.Errorf("admin.listen: %w", err)
	}
	// Shutdown waits for requests but does not end them, and a browse that
	// outlived it could race with closing the pool.
	base, cancelRequests := context.WithCancel(context.Background())
	srv := &http.Server{
		BaseContext:       func(net.Listener) context.Context { return base },
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       time.Minute,
	}
	go func() { _ = srv.Serve(l) }()
	api.Log.Info("admin API listening", "address", l.Addr().String())
	return l.Addr().String(), func() {
		cancelRequests()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}, nil
}

// metrics is the Prometheus registry and the meter provider, made once per
// process: the packages' instruments follow only the first global provider.
var metrics = sync.OnceValues(func() (*prometheus.Registry, error) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	exporter, err := otelprom.New(otelprom.WithRegisterer(registry), otelprom.WithoutScopeInfo())
	if err != nil {
		return nil, err
	}
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(exporter)))
	runtime.InitMetrics(context.Background())
	writer.InitMetrics(context.Background())
	return registry, nil
})

// tracerProvider sends spans to the collector's URL for traces, in batches.
// The OTEL_ variables set headers, certificates, the sampler and resource
// attributes; the service name is datalink unless they set one.
func tracerProvider(ctx context.Context, endpoint string) (*sdktrace.TracerProvider, error) {
	exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
	if err != nil {
		return nil, fmt.Errorf("traces: %w", err)
	}
	res, err := resource.New(ctx, resource.WithAttributes(attribute.String("service.name", "datalink")),
		resource.WithFromEnv(), resource.WithTelemetrySDK())
	if err != nil {
		return nil, fmt.Errorf("traces: %w", err)
	}
	return sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res)), nil
}

// serveMetrics serves GET /metrics for Prometheus at addr, with the plans by
// state, until the returned function is called.
func serveMetrics(addr string, plans func() []runtime.Status, w *writer.Writer, log *slog.Logger) (string, func(), error) {
	registry, err := metrics()
	if err != nil {
		return "", nil, err
	}
	meter := otel.Meter("github.com/eclipse-basyx/basyx-datalink/cmd/datalink")
	gauge, err := meter.Int64ObservableGauge("datalink.plans", metric.WithDescription("Plans on this replica by state"))
	if err != nil {
		return "", nil, err
	}
	pending, err := meter.Int64ObservableGauge("datalink.writes.pending", metric.WithDescription("Outstanding AAS writes, including the active request"))
	if err != nil {
		return "", nil, err
	}
	oldest, err := meter.Float64ObservableGauge("datalink.writes.oldest", metric.WithUnit("s"), metric.WithDescription("Age of the oldest outstanding AAS write"))
	if err != nil {
		return "", nil, err
	}
	queued, err := meter.Int64ObservableGauge("datalink.queue.pending", metric.WithDescription("Admitted updates in ordered mappings"))
	if err != nil {
		return "", nil, err
	}
	ageQueued, err := meter.Float64ObservableGauge("datalink.queue.oldest", metric.WithUnit("s"), metric.WithDescription("Age of the oldest admitted update"))
	if err != nil {
		return "", nil, err
	}
	callback, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		count, age := w.Backlog()
		o.ObserveInt64(pending, count)
		o.ObserveFloat64(oldest, age.Seconds())
		// Every state, so that a state no plan has shows as 0.
		n := map[string]int64{"starting": 0, "running": 0, "degraded": 0, "failing": 0, "invalid": 0}
		var updates int64
		var ageMax time.Duration
		for _, s := range plans() {
			n[s.State]++
			updates += int64(s.Queued)
			if s.Queued > 0 {
				ageMax = max(ageMax, time.Since(s.Oldest))
			}
		}
		o.ObserveInt64(queued, updates)
		o.ObserveFloat64(ageQueued, ageMax.Seconds())
		for state, count := range n {
			o.ObserveInt64(gauge, count, metric.WithAttributes(attribute.String("state", state)))
		}
		return nil
	}, gauge, pending, oldest, queued, ageQueued)
	if err != nil {
		return "", nil, err
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		_ = callback.Unregister()
		return "", nil, fmt.Errorf("metrics.listen: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute}
	go func() { _ = srv.Serve(l) }()
	log.Info("metrics listening", "address", l.Addr().String())
	return l.Addr().String(), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = callback.Unregister()
	}, nil
}

// owned tells whether this replica owns a plan's AIMC as the replicas are
// now, without waiting for the plans that moved to stop.
func owned(replicas members.Set) func(planID string) bool {
	return func(planID string) bool {
		aimc := planID
		if i := strings.LastIndexByte(planID, '#'); i >= 0 {
			aimc = planID[:i]
		}
		return members.Owner(replicas.Live(), aimc) == replicas.Self()
	}
}

// ready is readyz: a discovery applied, and this replica live, so that a
// rolling update stops an old pod only once a new one runs its share.
func ready(applied func() bool, replicas members.Set) func() bool {
	return func() bool { return applied() && slices.Contains(replicas.Live(), replicas.Self()) }
}

// kubernetesLease is the membership of the pod by a Lease in its namespace,
// with its service account.
func kubernetesLease(group string, log *slog.Logger) (*members.Lease, error) {
	const account = "/var/run/secrets/kubernetes.io/serviceaccount/"
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("replicas.lease kubernetes needs to run in a Kubernetes pod")
	}
	namespace, err := os.ReadFile(account + "namespace")
	if err != nil {
		return nil, fmt.Errorf("replicas.lease: %w", err)
	}
	roots, err := certificates("replicas.lease", account+"ca.crt")
	if err != nil {
		return nil, err
	}
	name, err := os.Hostname() // the pod's name
	if err != nil {
		return nil, fmt.Errorf("replicas.lease: %w", err)
	}
	return &members.Lease{API: "https://" + net.JoinHostPort(host, port), Namespace: strings.TrimSpace(string(namespace)),
		Group: group, Name: name, TokenFile: account + "token", Log: log,
		Client: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}}, nil
}

// loader reads the plans from the repository or through the registries.
type loader struct {
	aas     aasclient.Submodels
	options plan.Options
}

func (l loader) All(ctx context.Context, owns func(id string) bool) (map[string][]plan.Plan, error) {
	return discovery.Plans(ctx, l.aas, l.options, owns)
}

func (l loader) One(ctx context.Context, id string) ([]plan.Plan, error) {
	return discovery.AIMC(ctx, l.aas, id, l.options)
}

// aasHTTPClient is the client toward the AAS servers and the event feed,
// with DataLink's identity if one is configured. Its TLS settings hold for
// the identity provider too, so that the client certificate can
// authenticate DataLink there and bind its tokens (RFC 8705).
func aasHTTPClient(cfg *config.Config, log *slog.Logger) (*http.Client, error) {
	// Runners poll AAS sources and the writer patches sinks on one server,
	// more than the default transport's two idle connections per host.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 32
	roots, err := certificates("aas.tls.ca", cfg.AAS.TLS.CA)
	if err != nil {
		return nil, err
	}
	cert, err := clientCertificate("aas.tls", cfg.AAS.TLS.Certificate, cfg.AAS.TLS.Key, log)
	if err != nil {
		return nil, err
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, GetClientCertificate: cert}
	c := &http.Client{Timeout: 30 * time.Second, Transport: transport}
	if o := cfg.AAS.Auth.OIDC; o.TokenURL != "" {
		t := &aasclient.OIDC{Base: transport, Origins: aasOrigins(cfg), TokenURL: o.TokenURL,
			ClientID: o.ClientID, Scopes: o.Scopes, Audience: o.Audience, Resource: o.Resource,
			TokenClient: &http.Client{Timeout: 30 * time.Second, Transport: transport}}
		switch {
		case o.ClientKey != (secrets.Secret{}):
			t.Key, t.KeyID, t.AssertionAudience = o.ClientKey.Read, o.KeyID, o.AssertionAudience
		case o.ClientSecret != (secrets.Secret{}):
			t.Secret = o.ClientSecret.Read
		}
		c.Transport = t
	}
	return c, nil
}

// aasOrigins are the origins DataLink sends its AAS identity to: those of
// the configured servers, the event feed and aas.origins, never one taken
// from AAS content alone.
func aasOrigins(cfg *config.Config) []string {
	var out []string
	for _, u := range append([]string{cfg.AAS.SubmodelRepository, cfg.AAS.AASRegistry, cfg.AAS.SubmodelRegistry,
		cfg.Events.Feed.URL}, cfg.AAS.Origins...) {
		if o := secrets.Origin(u); o != "" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

// clientCertificate gives DataLink's client certificate for
// tls.Config.GetClientCertificate, or nil if certificate is empty. The pair
// is read for every handshake, so that a renewed certificate is used without
// a restart, and once now, so that a wrong one fails early.
func clientCertificate(setting, certificate, key string, log *slog.Logger) (func(*tls.CertificateRequestInfo) (*tls.Certificate, error), error) {
	if certificate == "" {
		return nil, nil
	}
	var last atomic.Pointer[tls.Certificate]
	load := func(cri *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		c, err := tls.LoadX509KeyPair(certificate, key)
		switch {
		case err == nil:
			last.Store(&c)
		case last.Load() == nil:
			return nil, fmt.Errorf("%s: %w", setting, err)
		default:
			// Such as between the writes of a renewal that writes the
			// certificate and the key one after the other.
			log.Warn("using the last client certificate that could be read", "error", fmt.Errorf("%s: %w", setting, err))
		}
		cert := last.Load()
		// As Go does with Certificates: a server that trusts other CAs
		// gets none, rather than one it refuses.
		if cri != nil && cri.SupportsCertificate(cert) != nil {
			return new(tls.Certificate), nil
		}
		return cert, nil
	}
	if _, err := load(nil); err != nil {
		return nil, err
	}
	return load, nil
}

// certificates reads the CAs of a PEM file, or gives nil for the system's
// if path is empty.
func certificates(setting, path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", setting, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("%s: %s has no PEM certificate", setting, path)
	}
	return pool, nil
}

// mqttSecurity reads the CAs and client certificates for mqtts devices.
func mqttSecurity(cfg *config.Config, log *slog.Logger) (endpoint.MQTTSecurity, error) {
	m := cfg.Devices.MQTT
	roots, err := certificates("devices.mqtt.ca", m.CA)
	if err != nil {
		return endpoint.MQTTSecurity{}, err
	}
	s := endpoint.MQTTSecurity{RootCAs: roots, ClientCertificates: map[string]func(*tls.CertificateRequestInfo) (*tls.Certificate, error){}}
	for i, c := range m.Certificates {
		cert, err := clientCertificate(fmt.Sprintf("devices.mqtt.certificates[%d]", i), c.Certificate, c.Key, log)
		if err != nil {
			return endpoint.MQTTSecurity{}, err
		}
		s.ClientCertificates[secrets.Origin(c.Origin)] = cert
	}
	return s, nil
}

// opcuaSecurity reads DataLink's OPC UA application certificate, its key and
// the trust list.
// shortcut: they are read once at the start; a renewed certificate needs a
// restart until someone needs it read again.
func opcuaSecurity(cfg *config.Config) (endpoint.OPCUASecurity, error) {
	var s endpoint.OPCUASecurity
	if o := cfg.OPCUA; o.Certificate != "" {
		pair, err := tls.LoadX509KeyPair(o.Certificate, o.Key)
		if err != nil {
			return s, fmt.Errorf("opcua.certificate and key: %w", err)
		}
		key, ok := pair.PrivateKey.(*rsa.PrivateKey)
		if !ok {
			return s, fmt.Errorf("opcua.key must be an RSA key, as OPC UA's security policies need")
		}
		if leaf, err := x509.ParseCertificate(pair.Certificate[0]); err != nil || len(leaf.URIs) == 0 {
			return s, fmt.Errorf("opcua.certificate needs a URI in its subject alternative names, DataLink's application URI")
		}
		s.Certificate, s.Key = pair.Certificate[0], key
	}
	if cfg.OPCUA.Trust == "" {
		return s, nil
	}
	data, err := os.ReadFile(cfg.OPCUA.Trust)
	if err != nil {
		return s, fmt.Errorf("opcua.trust: %w", err)
	}
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return s, fmt.Errorf("opcua.trust: %w", err)
		}
		s.Trust = append(s.Trust, c)
	}
	if len(s.Trust) == 0 {
		return s, fmt.Errorf("opcua.trust: %s has no PEM certificate", cfg.OPCUA.Trust)
	}
	return s, nil
}

// credential reads a broker's user name and password, at each connection.
func credential(section string, user, password secrets.Secret) func() (string, string, error) {
	return func() (string, string, error) {
		u, err := user.Read()
		if err != nil {
			return "", "", fmt.Errorf("%s.username: %w", section, err)
		}
		p, err := password.Read()
		if err != nil {
			return "", "", fmt.Errorf("%s.password: %w", section, err)
		}
		return u, p, nil
	}
}
