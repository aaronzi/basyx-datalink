// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package config reads DataLink's configuration: a YAML file whose scalar
// settings environment variables with the prefix DATALINK_ override.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/eclipse-aascw/aas-core3.2-golang/verification"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/dataquality"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// Parse the OPC UA UInt32 without silently truncating fractional YAML values.
type queueSize uint32

func (q *queueSize) UnmarshalText(text []byte) error {
	n, err := strconv.ParseUint(string(text), 10, 32)
	if err != nil || n == 0 {
		return errors.New("opcua.queueSize must be an integer from 1 to 4294967295")
	}
	*q = queueSize(n)
	return nil
}

// Config is DataLink's configuration.
type Config struct {
	AAS struct {
		// Either the registries, one or both, through which DataLink finds
		// the submodels, or one repository that holds them all.
		AASRegistry        string `yaml:"aasRegistry"`
		SubmodelRegistry   string `yaml:"submodelRegistry"`
		SubmodelRepository string `yaml:"submodelRepository"`
		// Origins are the origins of the submodel endpoints from descriptors
		// that DataLink calls; by default those of the registries.
		Origins []string `yaml:"origins"`
		// TLS is for the connections to the AAS servers, the event feed and
		// the identity provider of Auth.
		TLS struct {
			CA string `yaml:"ca"` // PEM file of the CAs to trust instead of the system's
			// Certificate and Key are PEM files of DataLink's client
			// certificate with its chain and of its private key, sent to
			// servers that ask for one (mTLS).
			Certificate string `yaml:"certificate"`
			Key         string `yaml:"key"`
		} `yaml:"tls"`
		// Auth is DataLink's identity toward the AAS servers; without it,
		// DataLink sends no credentials to them.
		Auth struct {
			// OIDC gets tokens with the client credentials grant.
			OIDC struct {
				TokenURL     string         `yaml:"tokenUrl"`
				ClientID     string         `yaml:"clientId"`
				ClientSecret secrets.Secret `yaml:"clientSecret"`
				// ClientKey is a private key in PEM instead of the secret,
				// for private_key_jwt; KeyID is its kid at the provider.
				// Without either, the client certificate of aas.tls
				// authenticates DataLink (tls_client_auth, RFC 8705).
				ClientKey secrets.Secret `yaml:"clientKey"`
				KeyID     string         `yaml:"keyId"`
				// AssertionAudience is the audience of the signed
				// assertion; tokenUrl if empty, the issuer for Keycloak.
				AssertionAudience string   `yaml:"assertionAudience"`
				Scopes            []string `yaml:"scopes"`
				// Audience and Resource go to the token endpoint if set:
				// Auth0 needs the audience, ADFS the resource.
				Audience string `yaml:"audience"`
				Resource string `yaml:"resource"`
			} `yaml:"oidc"`
		} `yaml:"auth"`
		Writes struct {
			MaxPerSecond float64        `yaml:"maxPerSecond"`
			Queues       map[string]int `yaml:"queues"`
		} `yaml:"writes"`
	} `yaml:"aas"`

	DataQuality  plan.Companion                          `yaml:"dataQuality"`
	OutputPolicy map[string]map[string]plan.OutputPolicy `yaml:"outputPolicy"`
	Freshness    map[string]map[string]plan.Freshness    `yaml:"freshness"`

	Polling struct {
		Default time.Duration `yaml:"default"`
		Minimum time.Duration `yaml:"minimum"`
	} `yaml:"polling"`

	Allowlist   []netguard.Entry  `yaml:"allowlist"`
	Credentials []secrets.Binding `yaml:"credentials"`

	// Device addresses and write permissions.
	Devices struct {
		CAN    []aid.CANRoute    `yaml:"can"`
		BACnet map[string]string `yaml:"bacnet"`
		// MQTT is for brokers whose AID base is mqtts://.
		MQTT struct {
			CA string `yaml:"ca"` // PEM file of the CAs to trust instead of the system's
			// Certificates are DataLink's client certificates, each sent
			// only to the broker of its origin, if that asks for one (mTLS).
			Certificates []ClientCertificate `yaml:"certificates"`
		} `yaml:"mqtt"`
		Writes struct {
			MaxPerSecond float64           `yaml:"maxPerSecond"` // per device endpoint
			Allow        []plan.WriteAllow `yaml:"allow"`
		} `yaml:"writes"`
	} `yaml:"devices"`

	OPCUA struct {
		// QueueSize is the requested number of values per monitored item.
		// A pointer distinguishes explicit YAML null from an omitted setting.
		QueueSize *queueSize `yaml:"queueSize"`
		// Certificate and Key are PEM files of DataLink's application
		// certificate, whose URI SAN is its application URI, and of its RSA
		// private key.
		Certificate string `yaml:"certificate"`
		Key         string `yaml:"key"`
		// Trust is a PEM file of the server certificates and CAs to trust.
		Trust string `yaml:"trust"`
	} `yaml:"opcua"`

	Events struct {
		Source string `yaml:"source"` // feed, mqtt, amqp, kafka or none
		Feed   struct {
			// URL is the API base of the BaSyx Go service whose event feed
			// is read; aas.submodelRepository if empty, and required with
			// registries.
			URL      string        `yaml:"url"`
			Interval time.Duration `yaml:"interval"`
		} `yaml:"feed"`
		// MQTT is the broker BaSyx Go publishes its events to
		// (BASYX_EVENTING_SINKS=mqtt).
		MQTT struct {
			Broker      string         `yaml:"broker"`      // mqtt://host:1883, or mqtts:// or tls:// with 8883 by default
			TopicPrefix string         `yaml:"topicPrefix"` // BASYX_EVENTING_TOPIC_PREFIX, basyx by default
			ClientID    string         `yaml:"clientId"`    // datalink- and a random suffix if empty
			CA          string         `yaml:"ca"`          // PEM file of the CAs to trust instead of the system's
			Username    secrets.Secret `yaml:"username"`
			Password    secrets.Secret `yaml:"password"`
			// Certificate and Key are PEM files of DataLink's client
			// certificate with its chain and of its private key, sent if the
			// broker asks for one (mTLS); they need TLS, as ca does.
			Certificate string `yaml:"certificate"`
			Key         string `yaml:"key"`
		} `yaml:"mqtt"`
		// AMQP is the broker BaSyx Go publishes its events to
		// (BASYX_EVENTING_SINKS=amqp), with a queue of DataLink's own.
		AMQP struct {
			Broker   string         `yaml:"broker"`   // amqp://host:5672, or amqps:// with 5671 by default
			Address  string         `yaml:"address"`  // the queue, such as /queues/datalink.events
			HostName string         `yaml:"hostName"` // such as vhost:basyx; the broker's host if empty
			CA       string         `yaml:"ca"`       // PEM file of the CAs to trust instead of the system's
			Username secrets.Secret `yaml:"username"`
			Password secrets.Secret `yaml:"password"`
			// Certificate and Key are PEM files of DataLink's client
			// certificate with its chain and of its private key, sent if the
			// broker asks for one (mTLS); they need TLS, as ca does.
			Certificate string `yaml:"certificate"`
			Key         string `yaml:"key"`
		} `yaml:"amqp"`
		// Kafka is the cluster BaSyx Go publishes its events to
		// (BASYX_EVENTING_SINKS=kafka).
		Kafka struct {
			Brokers  []string       `yaml:"brokers"` // host:port
			Topic    string         `yaml:"topic"`   // basyx.events by default
			TLS      bool           `yaml:"tls"`
			CA       string         `yaml:"ca"`   // PEM file of the CAs to trust instead of the system's; needs tls
			SASL     string         `yaml:"sasl"` // PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512; none if empty
			Username secrets.Secret `yaml:"username"`
			Password secrets.Secret `yaml:"password"`
			// Certificate and Key are PEM files of DataLink's client
			// certificate with its chain and of its private key, sent if the
			// broker asks for one (mTLS); they need TLS, as ca does.
			Certificate string `yaml:"certificate"`
			Key         string `yaml:"key"`
		} `yaml:"kafka"`
		Resync time.Duration `yaml:"resync"`
	} `yaml:"events"`

	// Admin is the admin API. Its callers have a bearer token of the OIDC
	// issuer, or the static token, which has every role. The probes need
	// neither; without either, the API serves only them.
	Admin struct {
		Listen string         `yaml:"listen"` // "" turns the listener off
		Token  secrets.Secret `yaml:"token"`
		OIDC   struct {
			Issuer   string `yaml:"issuer"`   // the tokens' iss
			Audience string `yaml:"audience"` // must be in the tokens' aud
			// JWKSURL is where the issuer's keys are; found by discovery at
			// the issuer if empty.
			JWKSURL    string `yaml:"jwksUrl"`
			RolesClaim string `yaml:"rolesClaim"` // a claim, or a path of claims split by dots
		} `yaml:"oidc"`
	} `yaml:"admin"`

	// Metrics is GET /metrics for Prometheus, without a token, on a port of
	// its own.
	Metrics struct {
		Listen string `yaml:"listen"` // "" turns it off, the default
	} `yaml:"metrics"`

	// Traces are sent over OTLP/HTTP: a span per evaluation, with its reads
	// as events, and a span per write.
	Traces struct {
		// Endpoint is the collector's URL for traces, such as
		// http://collector:4318/v1/traces. "" turns them off, the default.
		Endpoint string `yaml:"endpoint"`
	} `yaml:"traces"`

	// Vault is where secrets with a vault reference come from: a KV
	// version 2 engine of HashiCorp Vault or OpenBao.
	Vault struct {
		Address string `yaml:"address"` // such as https://vault:8200
		Mount   string `yaml:"mount"`   // the engine's path
		CA      string `yaml:"ca"`      // a PEM file of the CAs for address; the system's if empty
		// Token is a token from env or file, such as one Vault Agent
		// keeps. Without it, DataLink logs in with Kubernetes.
		Token      secrets.Secret `yaml:"token"`
		Kubernetes struct {
			Role      string `yaml:"role"`
			Mount     string `yaml:"mount"`     // the auth method's path
			TokenFile string `yaml:"tokenFile"` // the service account token
		} `yaml:"kubernetes"`
	} `yaml:"vault"`

	// Replicas share the AIMCs: each runs those it owns by a rendezvous
	// hash over the live replicas of its group.
	Replicas struct {
		Lease string `yaml:"lease"` // none, for one replica, or kubernetes
		Group string `yaml:"group"` // the replicas that share the AIMCs; the label of their Leases
	} `yaml:"replicas"`

	Lua struct {
		Timeout         time.Duration `yaml:"timeout"`
		CallStackSize   int           `yaml:"callStackSize"`
		RegistryMaxSize int           `yaml:"registryMaxSize"`
		// Transformations run in up to Workers processes, each with this
		// memory limit.
		Workers        int `yaml:"workers"`
		MemoryLimitMiB int `yaml:"memoryLimitMiB"`
	} `yaml:"lua"`
}

// Load reads the file, applies the environment and the defaults, and checks
// the result.
func Load(path string) (*Config, error) {
	c := &Config{}
	c.AAS.Writes.MaxPerSecond = 50
	c.Devices.Writes.MaxPerSecond = 10
	c.Polling.Default = 10 * time.Second
	c.Polling.Minimum = 100 * time.Millisecond
	c.OPCUA.QueueSize = new(queueSize(1))
	c.Events.Source = "none"
	c.Events.Feed.Interval = 2 * time.Second
	c.Events.MQTT.TopicPrefix = "basyx"
	c.Events.Kafka.Topic = "basyx.events"
	c.Events.Resync = 10 * time.Minute
	c.Admin.Listen = ":8081"
	c.Admin.OIDC.RolesClaim = "realm_access.roles"
	c.Vault.Mount = "secret"
	c.Vault.Kubernetes.Mount = "kubernetes"
	c.Vault.Kubernetes.TokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	c.Replicas.Lease = "none"
	c.Replicas.Group = "datalink"
	c.Lua.Timeout = 100 * time.Millisecond
	c.Lua.CallStackSize = 256
	c.Lua.RegistryMaxSize = 65536
	c.Lua.Workers = min(4, runtime.GOMAXPROCS(0))
	c.Lua.MemoryLimitMiB = 128

	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		decoder := yaml.NewDecoder(bytes.NewReader(b))
		decoder.KnownFields(true)
		if err := decoder.Decode(c); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if c.OPCUA.QueueSize == nil {
			return nil, fmt.Errorf("%s: opcua.queueSize cannot be null", path)
		}
	}
	if err := applyEnv(reflect.ValueOf(c).Elem(), "DATALINK"); err != nil {
		return nil, err
	}
	return c, c.check()
}

func mappingID(id string) bool {
	at := strings.LastIndexByte(id, '#')
	index, err := strconv.Atoi(id[at+1:])
	return at > 0 && strings.TrimSpace(id[:at]) != "" && err == nil && index >= 0 && strconv.Itoa(index) == id[at+1:]
}

func (c *Config) check() error {
	var problems []string
	registries := c.AAS.AASRegistry != "" || c.AAS.SubmodelRegistry != ""
	switch {
	case registries && c.AAS.SubmodelRepository != "":
		problems = append(problems, "aas needs either registries or submodelRepository, not both")
	case !registries && c.AAS.SubmodelRepository == "":
		problems = append(problems, "aas needs aasRegistry, submodelRegistry or both, or submodelRepository")
	case registries && len(c.AAS.Origins) == 0:
		for _, u := range []string{c.AAS.AASRegistry, c.AAS.SubmodelRegistry} {
			if o := secrets.Origin(u); o != "" && !slices.Contains(c.AAS.Origins, o) {
				c.AAS.Origins = append(c.AAS.Origins, o)
			}
		}
	}
	for i, o := range c.AAS.Origins {
		if err := secrets.CheckOrigin(o); err != nil || !strings.HasPrefix(strings.ToLower(o), "http") {
			problems = append(problems, fmt.Sprintf("aas.origins[%d] %q must be http(s)://host[:port]", i, o))
			continue
		}
		c.AAS.Origins[i] = secrets.Origin(o)
	}
	problems = append(problems, pairProblems("aas.tls", c.AAS.TLS.Certificate, c.AAS.TLS.Key)...)
	problems = append(problems, pairProblems("opcua", c.OPCUA.Certificate, c.OPCUA.Key)...)
	if o := c.AAS.Auth.OIDC; o.TokenURL != "" || o.ClientID != "" || o.ClientSecret != (secrets.Secret{}) || o.ClientKey != (secrets.Secret{}) {
		u, err := url.Parse(o.TokenURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			problems = append(problems, "aas.auth.oidc.tokenUrl must be an http(s) URL")
		}
		if o.ClientID == "" {
			problems = append(problems, "aas.auth.oidc.clientId is required")
		}
		secret, key := o.ClientSecret != (secrets.Secret{}), o.ClientKey != (secrets.Secret{})
		switch {
		case secret && key:
			problems = append(problems, "aas.auth.oidc needs either clientSecret or clientKey")
		case !secret && !key && c.AAS.TLS.Certificate == "":
			problems = append(problems, "aas.auth.oidc needs clientSecret, clientKey or aas.tls.certificate")
		case !secret && !key && u != nil && u.Scheme != "https":
			problems = append(problems, "aas.auth.oidc.tokenUrl must be https when the client certificate authenticates DataLink")
		case secret && o.ClientSecret.Check() != nil, key && o.ClientKey.Check() != nil:
			problems = append(problems, "aas.auth.oidc.clientSecret and clientKey need one of env, file or vault")
		}
		if r, err := url.Parse(o.Resource); o.Resource != "" && (err != nil || !r.IsAbs() || r.Fragment != "") {
			problems = append(problems, "aas.auth.oidc.resource must be an absolute URI without a fragment")
		}
	}
	switch c.Events.Source {
	case "none":
	case "feed":
		if c.Events.Feed.URL == "" {
			c.Events.Feed.URL = c.AAS.SubmodelRepository
		}
		if c.Events.Feed.URL == "" {
			problems = append(problems, "events.feed.url is required with registries")
		}
		if c.Events.Feed.Interval <= 0 {
			problems = append(problems, "events.feed.interval must be positive")
		}
	case "mqtt":
		m := &c.Events.MQTT
		// tls:// is how BaSyx Go's BASYX_EVENTING_MQTT_BROKER asks for TLS.
		u, err := url.Parse(m.Broker)
		port := ""
		if err == nil {
			port = u.Port()
		}
		if n, perr := strconv.Atoi(port); err != nil || !slices.Contains([]string{"mqtt", "mqtts", "tls"}, u.Scheme) || u.Hostname() == "" ||
			u.User != nil || strings.Trim(u.Path, "/") != "" || port != "" && (perr != nil || n < 1 || n > 65535) {
			problems = append(problems, "events.mqtt.broker must be mqtt://host[:port], or mqtts:// or tls:// for TLS")
		} else if port == "" {
			port = "8883"
			if u.Scheme == "mqtt" {
				port = "1883"
			}
			// String escapes an IPv6 zone again.
			m.Broker = (&url.URL{Scheme: u.Scheme, Host: net.JoinHostPort(u.Hostname(), port)}).String()
		}
		if m.TopicPrefix == "" || strings.ContainsAny(m.TopicPrefix, "+#") || strings.HasSuffix(m.TopicPrefix, "/") {
			problems = append(problems, "events.mqtt.topicPrefix must be a topic without wildcards or a trailing slash")
		}
		if m.Username.Check() != nil || m.Password.Check() != nil {
			problems = append(problems, "events.mqtt.username and password need one of env, file or vault")
		}
		if (m.CA != "" || m.Certificate != "") && !strings.HasPrefix(m.Broker, "mqtts:") && !strings.HasPrefix(m.Broker, "tls:") {
			problems = append(problems, "events.mqtt.ca, certificate and key need mqtts:// or tls://")
		}
		problems = append(problems, pairProblems("events.mqtt", m.Certificate, m.Key)...)
	case "amqp":
		a := &c.Events.AMQP
		u, err := url.Parse(a.Broker)
		port := ""
		if err == nil {
			port = u.Port()
		}
		if n, perr := strconv.Atoi(port); err != nil || u.Scheme != "amqp" && u.Scheme != "amqps" || u.Hostname() == "" ||
			u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || port != "" && (perr != nil || n < 1 || n > 65535) {
			problems = append(problems, "events.amqp.broker must be amqp://host[:port], or amqps:// for TLS")
		} else if port == "" {
			port = "5671"
			if u.Scheme == "amqp" {
				port = "5672"
			}
			a.Broker = (&url.URL{Scheme: u.Scheme, Host: net.JoinHostPort(u.Hostname(), port)}).String()
		}
		if a.Address == "" {
			problems = append(problems, "events.amqp.address is required, such as /queues/datalink.events")
		}
		problems = append(problems, credentialProblems("events.amqp", a.Username, a.Password, a.Username != (secrets.Secret{}) || a.Password != (secrets.Secret{}))...)
		if (a.CA != "" || a.Certificate != "") && !strings.HasPrefix(a.Broker, "amqps:") {
			problems = append(problems, "events.amqp.ca, certificate and key need amqps://")
		}
		problems = append(problems, pairProblems("events.amqp", a.Certificate, a.Key)...)
	case "kafka":
		k := &c.Events.Kafka
		if len(k.Brokers) == 0 {
			problems = append(problems, "events.kafka.brokers is required")
		}
		for _, b := range k.Brokers {
			host, port, err := net.SplitHostPort(b)
			if n, perr := strconv.Atoi(port); err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
				problems = append(problems, fmt.Sprintf("events.kafka.brokers: %q is not host:port", b))
			}
		}
		if k.Topic == "" {
			problems = append(problems, "events.kafka.topic must not be empty")
		}
		if !slices.Contains([]string{"", "PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512"}, k.SASL) {
			problems = append(problems, "events.kafka.sasl must be PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512")
		}
		problems = append(problems, credentialProblems("events.kafka", k.Username, k.Password, k.SASL != "")...)
		if k.SASL == "" && (k.Username != (secrets.Secret{}) || k.Password != (secrets.Secret{})) {
			problems = append(problems, "events.kafka.username and password need events.kafka.sasl")
		}
		if (k.CA != "" || k.Certificate != "") && !k.TLS {
			problems = append(problems, "events.kafka.ca, certificate and key need events.kafka.tls")
		}
		problems = append(problems, pairProblems("events.kafka", k.Certificate, k.Key)...)
	default:
		problems = append(problems, fmt.Sprintf("events.source %q is not supported; use feed, mqtt, amqp, kafka or none", c.Events.Source))
	}
	if c.Polling.Minimum <= 0 || c.Polling.Default < c.Polling.Minimum {
		problems = append(problems, "polling.minimum must be positive and not above polling.default")
	}
	if c.Events.Resync <= 0 || c.Lua.Timeout <= 0 || c.Lua.CallStackSize <= 0 || c.Lua.RegistryMaxSize <= 0 {
		problems = append(problems, "events.resync and the lua limits must be positive")
	}
	if c.Lua.Workers < 1 || c.Lua.Workers > 64 {
		problems = append(problems, "lua.workers must be from 1 to 64")
	}
	// Below, transformations with large values fail.
	if c.Lua.MemoryLimitMiB < 16 || c.Lua.MemoryLimitMiB > 2048 {
		problems = append(problems, "lua.memoryLimitMiB must be from 16 to 2048")
	}
	if v := c.AAS.Writes.MaxPerSecond; !(v > 0 && v <= 10000) { // also refuses NaN
		problems = append(problems, "aas.writes.maxPerSecond must be above 0 and at most 10000")
	}
	if q := c.DataQuality; q.Submodel != "" || q.AllowValueCopy || q.Entries != nil {
		if registries || strings.TrimSpace(q.Submodel) == "" || !q.AllowValueCopy || len(q.Entries) == 0 {
			problems = append(problems, "dataQuality needs a fixed repository, submodel, entries and allowValueCopy: true")
		}
		targets := map[dataquality.Address]bool{}
		sinks := map[[2]string]bool{}
		for name, b := range q.Entries {
			key := [2]string{b.Mapping, b.Sink}
			if !verification.MatchesIDShort(name) || len(name) > 128 || !mappingID(b.Mapping) || strings.TrimSpace(b.Sink) == "" || strings.TrimSpace(b.Target.Submodel) == "" || b.Target.Submodel == q.Submodel || !dataquality.CanonicalPath(b.Target.Path) || targets[b.Target] || sinks[key] {
				problems = append(problems, "dataQuality requires unique entries with an exact mapping, sink and separate Property target")
			}
			targets[b.Target], sinks[key] = true, true
		}
	}
	for id, sinks := range c.OutputPolicy {
		if !mappingID(id) || len(sinks) == 0 {
			problems = append(problems, fmt.Sprintf("outputPolicy[%q] needs a mapping ID ending in #<index> and at least one sink", id))
		}
		for sink, policy := range sinks {
			if strings.TrimSpace(sink) == "" || policy.MaxInputSkew < 0 || policy == (plan.OutputPolicy{}) {
				problems = append(problems, fmt.Sprintf("outputPolicy[%q][%q] needs a SinkId, non-negative maxInputSkew and either a positive limit or requireGood", id, sink))
			}
		}
	}
	for id, sources := range c.Freshness {
		if !mappingID(id) || len(sources) == 0 {
			problems = append(problems, fmt.Sprintf("freshness[%q] needs a mapping ID ending in #<index> and at least one source", id))
		}
		for source, limits := range sources {
			if strings.TrimSpace(source) == "" || limits.MaxSilence < 0 || limits.MaxSourceAge < 0 || limits == (plan.Freshness{}) {
				problems = append(problems, fmt.Sprintf("freshness[%q][%q] needs a SourceId and non-negative limits with at least one positive maxSilence or maxSourceAge", id, source))
			}
		}
	}
	for id, capacity := range c.AAS.Writes.Queues {
		if !mappingID(id) || capacity < 1 {
			problems = append(problems, fmt.Sprintf("aas.writes.queues[%q] needs a mapping ID ending in #<index> and a positive capacity", id))
		}
	}
	if v := c.Devices.Writes.MaxPerSecond; !(v > 0 && v <= 10000) {
		problems = append(problems, "devices.writes.maxPerSecond must be above 0 and at most 10000")
	}
	if err := aid.CheckCANRoutes(c.Devices.CAN); err != nil {
		problems = append(problems, err.Error())
	}
	origins := map[string]bool{}
	for i, m := range c.Devices.MQTT.Certificates {
		o := secrets.Origin(m.Origin)
		if secrets.CheckOrigin(m.Origin) != nil || !strings.HasPrefix(o, "mqtts://") || m.Certificate == "" || m.Key == "" {
			problems = append(problems, fmt.Sprintf("devices.mqtt.certificates[%d] needs origin (mqtts://host[:port]), certificate and key", i))
		}
		if origins[o] {
			problems = append(problems, fmt.Sprintf("devices.mqtt.certificates[%d]: %s has a certificate already", i, o))
		}
		origins[o] = true
	}
	for i, a := range c.Devices.Writes.Allow {
		if a.AID == "" || a.Interface == "" || a.Origin == "" || len(a.From) == 0 {
			problems = append(problems, fmt.Sprintf("devices.writes.allow[%d] needs aid, interface, origin and from", i))
		}
		if strings.HasPrefix(a.Origin, "can://") {
			if !aid.ValidCANBus(strings.TrimPrefix(a.Origin, "can://")) {
				problems = append(problems, fmt.Sprintf("devices.writes.allow[%d] needs can://bus", i))
			}
		} else if strings.HasPrefix(a.Origin, "socketcand://") {
			if !slices.ContainsFunc(c.Devices.CAN, func(r aid.CANRoute) bool { return r.Origin() == a.Origin }) {
				problems = append(problems, fmt.Sprintf("devices.writes.allow[%d] needs socketcand://host:port/bus matching a CAN route", i))
			}
		} else if err := secrets.CheckOrigin(a.Origin); a.Origin != "" && err != nil {
			problems = append(problems, fmt.Sprintf("devices.writes.allow[%d]: %v", i, err))
		}
	}
	if c.Admin.Token.Check() != nil {
		problems = append(problems, "admin.token needs one of env, file or vault")
	}
	if o := c.Admin.OIDC; o.Issuer != "" || o.Audience != "" || o.JWKSURL != "" {
		if o.Issuer == "" || o.Audience == "" || o.RolesClaim == "" {
			problems = append(problems, "admin.oidc needs issuer, audience and rolesClaim")
		}
		if c.Admin.Token != (secrets.Secret{}) {
			problems = append(problems, "admin.token and admin.oidc can not be used together")
		}
		// The keys come from jwksUrl, or by discovery from the issuer.
		keys, name := o.JWKSURL, "admin.oidc.jwksUrl"
		if keys == "" {
			keys, name = o.Issuer, "admin.oidc.issuer"
		}
		if !SecureURL(keys) {
			problems = append(problems, name+" must be an https URL, or http on localhost")
		}
	}
	if e := c.Traces.Endpoint; e != "" {
		// The exporter ignores user info, so it is refused rather than dropped.
		u, err := url.Parse(e)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil {
			problems = append(problems, "traces.endpoint must be an http or https URL without user info")
		}
	}
	for i, b := range c.Credentials {
		if b.AID == "" || b.Interface == "" || b.Scheme == "" {
			problems = append(problems, fmt.Sprintf("credentials[%d] needs aid, interface, scheme and origin", i))
		}
		if err := secrets.CheckOrigin(b.Origin); err != nil {
			problems = append(problems, fmt.Sprintf("credentials[%d]: %v", i, err))
		}
		// A psk scheme's key, such as SNMP's community, or a user name and password.
		names, values := []string{"username", "password"}, []secrets.Secret{b.Username, b.Password}
		if b.Key.Set() {
			if b.Username.Set() || b.Password.Set() {
				problems = append(problems, fmt.Sprintf("credentials[%d] needs either key or username and password", i))
			}
			names, values = []string{"key"}, []secrets.Secret{b.Key}
		}
		for j, v := range values {
			if !v.Set() || v.Check() != nil {
				problems = append(problems, fmt.Sprintf("credentials[%d].%s needs one of env, file or vault", i, names[j]))
			}
		}
	}
	// As vault secrets list and vault auth list show them, such as secret/.
	c.Vault.Mount, c.Vault.Kubernetes.Mount = strings.Trim(c.Vault.Mount, "/"), strings.Trim(c.Vault.Kubernetes.Mount, "/")
	if v := c.Vault; v.Address != "" {
		if !SecureURL(v.Address) {
			problems = append(problems, "vault.address must be an https URL, or http on localhost")
		}
		if v.Mount == "" || v.Token.Vault != (secrets.VaultRef{}) || v.Token.Check() != nil {
			problems = append(problems, "vault needs a mount, and a token from env or file if any")
		}
		if !v.Token.Set() && (v.Kubernetes.Role == "" || v.Kubernetes.Mount == "" || v.Kubernetes.TokenFile == "") {
			problems = append(problems, "vault needs a token or a kubernetes role")
		}
	} else if usesVault(reflect.ValueOf(*c)) {
		problems = append(problems, "secrets with a vault reference need vault.address")
	}
	if !slices.Contains([]string{"none", "kubernetes"}, c.Replicas.Lease) {
		problems = append(problems, "replicas.lease must be none or kubernetes")
	}
	// Every replica runs this configuration: they would share one AMQP queue's
	// messages, or take over each other's MQTT session.
	if c.Replicas.Lease == "kubernetes" && (c.Events.Source == "amqp" || c.Events.Source == "mqtt" && c.Events.MQTT.ClientID != "") {
		problems = append(problems, "replicas.lease kubernetes needs every replica to get all events: use feed, kafka, or mqtt without a clientId")
	}
	if !group.MatchString(c.Replicas.Group) {
		problems = append(problems, "replicas.group must be lower-case letters, digits and dashes, at most 40")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// group is a label value that leaves room in a Lease's name for the pod's.
var group = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,38}[a-z0-9])?$`)

// usesVault tells whether a secret in v comes from Vault.
func usesVault(v reflect.Value) bool {
	switch {
	case !v.CanInterface():
	case v.Type() == reflect.TypeFor[secrets.Secret]():
		return v.Interface().(secrets.Secret).Vault != secrets.VaultRef{}
	case v.Kind() == reflect.Struct:
		for i := range v.NumField() {
			if usesVault(v.Field(i)) {
				return true
			}
		}
	case v.Kind() == reflect.Slice:
		for i := range v.Len() {
			if usesVault(v.Index(i)) {
				return true
			}
		}
	}
	return false
}

// applyEnv overrides each scalar field with the variable named after its
// path, such as DATALINK_POLLING_DEFAULT for polling.default.
func applyEnv(v reflect.Value, prefix string) error {
	for i := range v.NumField() {
		field, value := v.Type().Field(i), v.Field(i)
		tag, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		name := prefix + "_" + strings.ToUpper(tag)
		if value.Kind() == reflect.Struct {
			if err := applyEnv(value, name); err != nil {
				return err
			}
			continue
		}
		text, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		var err error
		switch v := value.Interface().(type) {
		case *queueSize:
			err = v.UnmarshalText([]byte(text))
		case time.Duration:
			var d time.Duration
			if d, err = time.ParseDuration(text); err == nil {
				value.SetInt(int64(d))
			}
		case string:
			value.SetString(text)
		case int:
			var n int
			if n, err = strconv.Atoi(text); err == nil {
				value.SetInt(int64(n))
			}
		case bool:
			var b bool
			if b, err = strconv.ParseBool(text); err == nil {
				value.SetBool(b)
			}
		case float64:
			var f float64
			if f, err = strconv.ParseFloat(text, 64); err == nil {
				value.SetFloat(f)
			}
		default:
			err = errors.New("lists are set in the configuration file only")
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// SecureURL tells whether the URL is https, or http on localhost, with no
// user info: the URLs the admin API's keys may come from.
func SecureURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http" && loopback(u.Hostname()))
}

// loopback tells whether host is localhost or a loopback address.
func loopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return host == "localhost" || err == nil && ip.IsLoopback()
}

// ClientCertificate is a client certificate for one origin: PEM files of the
// certificate with its chain and of its private key.
type ClientCertificate struct {
	Origin      string `yaml:"origin"`
	Certificate string `yaml:"certificate"`
	Key         string `yaml:"key"`
}

// pairProblems checks that a client certificate and its key are set
// together.
func pairProblems(section, certificate, key string) []string {
	if (certificate == "") != (key == "") {
		return []string{section + ".certificate and " + section + ".key go together"}
	}
	return nil
}

// credentialProblems checks a user name and password that are used
// together: both set if needed, each from one of env, file or vault.
func credentialProblems(section string, user, password secrets.Secret, needed bool) []string {
	var problems []string
	if user.Check() != nil || password.Check() != nil {
		problems = append(problems, section+".username and password need one of env, file or vault")
	}
	if needed && (!user.Set() || !password.Set()) {
		problems = append(problems, section+".username and password are both required")
	}
	return problems
}
