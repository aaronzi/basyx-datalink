// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-core3.2-golang/types"
	"github.com/eclipse-basyx/basyx-datalink/internal/writer"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/eclipse-basyx/basyx-datalink/internal/aasclient"
	"github.com/eclipse-basyx/basyx-datalink/internal/admin"
	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/endpoint"
	"github.com/eclipse-basyx/basyx-datalink/internal/members"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
	"github.com/eclipse-basyx/basyx-datalink/internal/netguard"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/runtime"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

func TestServeAdmin(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := endpoint.NewPool(netguard.New(nil), nil, aasclient.Repository{}, log)
	file := filepath.Join(t.TempDir(), "token")
	cfg := &config.Config{}
	cfg.Admin.Listen, cfg.Admin.Token.File = "127.0.0.1:0", file

	for _, short := range []string{"", "too-short\n"} {
		if err := os.WriteFile(file, []byte(short), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := serveAdmin(cfg, admin.API{Browser: pool, Log: log}); err == nil || !strings.Contains(err.Error(), "16 characters") {
			t.Errorf("token %q: %v", short, err)
		}
	}
	cfg.Admin.Token.File = filepath.Join(t.TempDir(), "missing")
	if _, _, err := serveAdmin(cfg, admin.API{Browser: pool, Log: log}); err == nil {
		t.Error("missing token file accepted")
	}

	// A good token serves the API, which wants it, and reaches devices
	// through the pool, whose empty allowlist denies them.
	cfg.Admin.Token.File = file
	if err := os.WriteFile(file, []byte("0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, stop, err := serveAdmin(cfg, admin.API{Browser: pool, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for auth, want := range map[string]int{"": http.StatusUnauthorized, "Bearer 0123456789abcdef": http.StatusForbidden} {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/browse", strings.NewReader(`{"base": "opc.tcp://127.0.0.1:1"}`))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("token %q: %d, want %d", auth, resp.StatusCode, want)
		}
	}

	// Without a token or OIDC, only the probes are served.
	cfg.Admin.Token = secrets.Secret{}
	addr, stopProbes, err := serveAdmin(cfg, admin.API{Browser: pool, Ready: func() bool { return true }, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	defer stopProbes()
	for path, want := range map[string]int{"/readyz": http.StatusOK, "/mappings": http.StatusNotFound} {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// TestStopAdmin: stopping the admin API ends a browse that still runs, here
// on a server that accepts the connection and never answers.
func TestStopAdmin(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := silent.Accept(); err == nil {
			accepted <- c
		}
	}()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := endpoint.NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), nil, aasclient.Repository{}, log)
	defer pool.Close()
	cfg := &config.Config{}
	cfg.Admin.Listen, cfg.Admin.Token.File = "127.0.0.1:0", filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(cfg.Admin.Token.File, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, stop, err := serveAdmin(cfg, admin.API{Browser: pool, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/browse", strings.NewReader(`{"base": "opc.tcp://`+silent.Addr().String()+`"}`))
		req.Header.Set("Authorization", "Bearer 0123456789abcdef")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
		close(done)
	}()
	select {
	case c := <-accepted:
		defer func() { _ = c.Close() }()
	case <-time.After(5 * time.Second):
		t.Fatal("the browse did not connect")
	}

	start := time.Now()
	stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the browse still runs")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("stopping took %v", d)
	}
}

// TestAASIdentity: the token goes to the configured AAS servers and the
// feed, and to nothing else.
func TestAASIdentity(t *testing.T) {
	var parameters string
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parameters = r.FormValue("audience") + " " + r.FormValue("resource")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
	}))
	defer tokens.Close()
	got := map[string]string{}
	server := func(name string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got[name] = r.Header.Get("Authorization")
		}))
		t.Cleanup(s.Close)
		return s
	}
	registry, endpoint, feed, other := server("registry"), server("endpoint"), server("feed"), server("other")
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "datalink.yaml")
	text := fmt.Sprintf("aas:\n  submodelRegistry: %s/api\n  origins: [%s]\n  auth:\n    oidc: { tokenUrl: %s, clientId: d, clientSecret: { file: %s }, audience: a, resource: urn:r }\nevents:\n  source: feed\n  feed: { url: %s }\n",
		registry.URL, endpoint.URL, tokens.URL, secret, feed.URL)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := aasHTTPClient(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*httptest.Server{registry, endpoint, feed, other} {
		resp, err := c.Get(s.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	want := map[string]string{"registry": "Bearer t", "endpoint": "Bearer t", "feed": "Bearer t", "other": ""}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if parameters != "a urn:r" {
		t.Fatalf("audience and resource %q", parameters)
	}
}

func TestCertificates(t *testing.T) {
	if pool, err := certificates("x.ca", ""); pool != nil || err != nil {
		t.Fatalf("no file: %v, %v", pool, err)
	}
	dir := t.TempDir()
	ca, cert, _ := testCertificates(t, dir, "broker")
	if pool, err := certificates("x.ca", ca); pool == nil || err != nil {
		t.Fatalf("a CA: %v", err)
	}
	if _, err := certificates("x.ca", cert); err != nil {
		t.Fatalf("a server certificate: %v", err)
	}
	notPEM := filepath.Join(dir, "not.pem")
	if err := os.WriteFile(notPEM, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{notPEM, filepath.Join(dir, "missing.pem")} {
		if _, err := certificates("x.ca", path); err == nil || !strings.Contains(err.Error(), "x.ca: ") {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// TestAASClientCertificate: DataLink shows its client certificate to the AAS
// servers and the identity provider, which may authenticate it by the
// certificate alone (tls_client_auth), reads a renewed one without a
// restart, and shows none to a server that trusts other CAs.
func TestAASClientCertificate(t *testing.T) {
	serverCA, serverCert, serverKey := testCertificates(t, t.TempDir())
	clientCA, clientCert, clientKey := testCertificates(t, t.TempDir())
	renewedCA, renewedCert, renewedKey := testCertificates(t, t.TempDir())
	pair, err := tls.LoadX509KeyPair(serverCert, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	clients := x509.NewCertPool()
	for _, ca := range []string{clientCA, renewedCA} {
		data, err := os.ReadFile(ca)
		if err != nil || !clients.AppendCertsFromPEM(data) {
			t.Fatal(ca, err)
		}
	}
	// Both servers verify the client certificate.
	mtls := func(h http.HandlerFunc) *httptest.Server {
		s := httptest.NewUnstartedServer(h)
		s.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients}
		s.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshake below
		s.StartTLS()
		t.Cleanup(s.Close)
		return s
	}
	var tokenRequest string
	tokens := mtls(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		tokenRequest = fmt.Sprintf("client_id=%s secret=%t header=%q", r.PostForm.Get("client_id"), r.PostForm.Has("client_secret"), r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`)
	})
	var shown []string // the certificate of each request, and its token
	repository := mtls(func(w http.ResponseWriter, r *http.Request) {
		shown = append(shown, string(r.TLS.PeerCertificates[0].Raw)+r.Header.Get("Authorization"))
		w.Header().Set("Connection", "close") // a handshake per request
	})
	client := func(tlsSettings, auth string) (*http.Client, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "datalink.yaml")
		text := fmt.Sprintf("aas:\n  submodelRepository: %s\n  tls: { %s }\n%s", repository.URL, tlsSettings, auth)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return aasHTTPClient(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	c, err := client(fmt.Sprintf("ca: %s, certificate: %s, key: %s", serverCA, clientCert, clientKey),
		fmt.Sprintf("  auth:\n    oidc: { tokenUrl: %s/token, clientId: d }\n", tokens.URL))
	if err != nil {
		t.Fatal(err)
	}
	get := func() {
		t.Helper()
		resp, err := c.Get(repository.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	first := der(t, clientCert)
	get()
	if tokenRequest != `client_id=d secret=false header=""` {
		t.Errorf("token request: %s", tokenRequest)
	}
	replace := func(files map[string]string) {
		t.Helper()
		for from, to := range files {
			data, err := os.ReadFile(from)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(to, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The renewed certificate replaces the files.
	replace(map[string]string{renewedCert: clientCert, renewedKey: clientKey})
	get()
	// A key that does not fit, such as while a renewal writes the files one
	// after the other, keeps the last pair.
	replace(map[string]string{serverKey: clientKey})
	get()
	renewed := der(t, renewedCert) + "Bearer t"
	if len(shown) != 3 || shown[0] != first+"Bearer t" || shown[1] != renewed || shown[2] != renewed {
		t.Errorf("%d requests, not with the first and then twice the renewed certificate", len(shown))
	}
	replace(map[string]string{renewedKey: clientKey})

	// A server that asks for a certificate of another CA gets none.
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	others := x509.NewCertPool()
	others.AddCert(leaf) // a subject that no client certificate has as its issuer
	optional := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, len(r.TLS.PeerCertificates))
	}))
	optional.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: others}
	optional.StartTLS()
	defer optional.Close()
	resp, err := c.Get(optional.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "0" {
		t.Errorf("certificates shown to a server that trusts other CAs: %s", body)
	}

	// Without a certificate, the server refuses the handshake.
	if c, err = client("ca: "+serverCA, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(repository.URL); err == nil {
		t.Error("connected without a client certificate")
	}
	// A key of another certificate fails at the start.
	if _, err := client(fmt.Sprintf("ca: %s, certificate: %s, key: %s", serverCA, clientCert, serverKey), ""); err == nil || !strings.Contains(err.Error(), "aas.tls: ") {
		t.Errorf("a key of another certificate: %v", err)
	}
}

// der gives the DER of the first certificate in a PEM file.
func der(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatalf("%s has no PEM", path)
	}
	return string(block.Bytes)
}

// testCertificates writes a CA (ca.pem) and a server and client certificate
// for hosts, localhost and 127.0.0.1 that it signed (cert.pem), and its key in PKCS #8
// (key.pem), as Kafka needs it. The files can be read by any user, since
// brokers in containers run as their own.
func testCertificates(t *testing.T, dir string, hosts ...string) (ca, cert, key string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "DataLink test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2),
		Subject: pkix.Name{CommonName: "broker"}, DNSNames: append(hosts, "localhost"), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}},
		caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, cert, key = filepath.Join(dir, "ca.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for path, data := range map[string][]byte{
		ca:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		cert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}),
		key:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	} {
		if err := os.WriteFile(path, data, 0o644); err != nil { // #nosec G306 -- read by the broker's user in its container
			t.Fatal(err)
		}
	}
	return ca, cert, key
}

func TestOPCUASecurity(t *testing.T) {
	if s, err := opcuaSecurity(&config.Config{}); err != nil || s.Key != nil || s.Trust != nil {
		t.Fatalf("nothing configured: %+v, %v", s, err)
	}
	dir := t.TempDir()
	ca, ecCert, ecKey := testCertificates(t, dir)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, typ string, der []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	certificate := func(name string, uris ...*url.URL) string {
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "datalink"}, URIs: uris,
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &rsaKey.PublicKey, rsaKey)
		if err != nil {
			t.Fatal(err)
		}
		return write(name, "CERTIFICATE", der)
	}
	key := write("rsa.pem", "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey))
	withURI, withoutURI := certificate("uri.pem", &url.URL{Scheme: "urn", Opaque: "datalink"}), certificate("nouri.pem")
	notPEM := filepath.Join(dir, "not.pem")
	if err := os.WriteFile(notPEM, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		certificate, key, trust string
		want                    string // the error, or "" if read
	}{
		{withURI, key, ca, ""},
		{ecCert, ecKey, "", "must be an RSA key"},
		{withoutURI, key, "", "needs a URI"},
		{withURI, ecKey, "", "opcua.certificate and key: "},
		{withURI, key, notPEM, "has no PEM certificate"},
		{withURI, key, filepath.Join(dir, "missing.pem"), "opcua.trust: "},
	}
	for _, c := range cases {
		cfg := &config.Config{}
		cfg.OPCUA.Certificate, cfg.OPCUA.Key, cfg.OPCUA.Trust = c.certificate, c.key, c.trust
		s, err := opcuaSecurity(cfg)
		switch {
		case c.want == "" && (err != nil || s.Key == nil || len(s.Certificate) == 0 || len(s.Trust) != 1):
			t.Errorf("%s: %+v, %v", c.certificate, s, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s %s %s: %v, want %q", c.certificate, c.key, c.trust, err, c.want)
		}
	}
}

// TestServeMetrics: /metrics has the plans by state, the instruments of the
// packages and the Go runtime, without a token.
func TestServeMetrics(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	plans := func() []runtime.Status {
		return []runtime.Status{{State: "running"}, {State: "running"}, {State: "failing"}}
	}
	w := writer.New(aasclient.Repository{}, 50, log)
	addr, stop, err := serveMetrics("127.0.0.1:0", plans, w, log)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	registry, err := metrics()
	if err != nil {
		t.Fatal(err)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"datalink_source_replaced_total", "datalink_sink_replaced_total", "datalink_sink_unchanged_total", "datalink_writes_delayed_total"} {
		found := false
		for _, family := range families {
			if family.GetName() == name {
				found = len(family.Metric) == 1 && len(family.Metric[0].Label) == 0
			}
		}
		if !found {
			t.Errorf("missing unlabelled counter %s on idle scrape", name)
		}
	}
	// An instrument made before the meter provider was set.
	b := mqtttest.New(t, "")
	pool := endpoint.NewPool(netguard.New([]netguard.Entry{{Prefix: netip.MustParsePrefix("127.0.0.0/8")}}), secrets.Store{}, aasclient.Repository{}, log)
	unsubscribe, err := pool.Subscribe(t.Context(), plan.Source{ID: "t", Device: &aid.Property{Binding: aid.BindingMQTT, Base: "mqtt://" + b.Addr, Href: "t", Type: "number"}},
		func(any, error) {})
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	for i := range 1000 {
		id := fmt.Sprintf("urn:aimc#%d", i)
		p := plan.Plan{ID: id, Fingerprint: id, Sinks: []plan.Sink{{ID: id, Path: id, Submodel: "urn:sm", ValueType: types.DataTypeDefXSDString}}}
		for _, v := range []string{id, id, "new" + id} {
			if err := w.Write(t.Context(), &p, map[string]any{id: v}); err != nil {
				t.Fatal(err)
			}
		}
	}
	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	for _, want := range []string{`datalink_plans{state="running"} 2`, `datalink_plans{state="failing"} 1`, `datalink_plans{state="degraded"} 0`,
		`datalink_sources_stale 0`, `datalink_freshness_transitions_total{result="stale"} 0`, `datalink_freshness_transitions_total{result="recovered"} 0`,
		`datalink_connections{protocol="mqtt"} 1`, "go_goroutines ", "datalink_writes_pending 1000", "datalink_writes_oldest_seconds ", "datalink_sink_replaced_total ", "datalink_sink_unchanged_total "} {
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("%s: no %s in\n%s", resp.Status, want, body)
		}
	}
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "datalink_sink_") || strings.HasPrefix(line, "datalink_writes_") && !strings.HasPrefix(line, "datalink_writes_total") {
			if strings.Contains(line, "{") {
				t.Fatalf("unexpected series labels: %s", line)
			}
		}
	}
	if strings.Contains(string(body), "otel_scope_name") {
		t.Error("the metrics have scope labels")
	}
	resp, err = http.Post("http://"+addr+"/metrics", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %s", resp.Status)
	}
}

func TestTracerProvider(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer collector-token")
	type export struct {
		path, auth string
		body       []byte
	}
	got := make(chan export, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- export{r.URL.Path, r.Header.Get("Authorization"), body}
	}))
	defer collector.Close()
	provider, err := tracerProvider(context.Background(), collector.URL+"/v1/traces")
	if err != nil {
		t.Fatal(err)
	}
	_, span := provider.Tracer("test").Start(context.Background(), "evaluate")
	span.End()
	if err := provider.Shutdown(context.Background()); err != nil { // sends the batch
		t.Fatal(err)
	}
	e := <-got
	var req collectortrace.ExportTraceServiceRequest
	if err := proto.Unmarshal(e.body, &req); err != nil {
		t.Fatal(err)
	}
	if e.path != "/v1/traces" || e.auth != "Bearer collector-token" || len(req.ResourceSpans) != 1 {
		t.Fatalf("path %q, authorization %q, %d resources", e.path, e.auth, len(req.ResourceSpans))
	}
	rs := req.ResourceSpans[0]
	service := ""
	for _, a := range rs.Resource.Attributes {
		if a.Key == "service.name" {
			service = a.Value.GetStringValue()
		}
	}
	if service != "datalink" || rs.ScopeSpans[0].Spans[0].Name != "evaluate" {
		t.Errorf("service %q, spans %v", service, rs.ScopeSpans)
	}
}

func TestKubernetesLeaseOutsideAPod(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if _, err := kubernetesLease("datalink", slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || !strings.Contains(err.Error(), "Kubernetes pod") {
		t.Errorf("got %v", err)
	}
}

type notLive struct{ members.Set }

func (notLive) Live() []string { return []string{"other"} }

type twoLive struct{ members.Set }

func (twoLive) Live() []string { return []string{"datalink", "other"} }

// TestOwned: a plan belongs to its AIMC, the ID before its last #.
func TestOwned(t *testing.T) {
	single := members.Single("datalink")
	if !owned(single)("urn:a#0") || owned(notLive{single})("urn:a#0") {
		t.Error("owned does not follow the live replicas")
	}
	two := owned(twoLive{single})
	for _, aimc := range []string{"urn:a", "urn:b", "urn:c", "urn:d", "https://x/aimc#frag", "urn:e", "urn:f", "urn:g"} {
		want := members.Owner([]string{"datalink", "other"}, aimc) == "datalink"
		if two(aimc+"#3") != want {
			t.Errorf("plan of %s: owned %v", aimc, !want)
		}
	}
}

func TestReady(t *testing.T) {
	yes, no := func() bool { return true }, func() bool { return false }
	single := members.Single("datalink")
	if !ready(yes, single)() || ready(no, single)() || ready(yes, notLive{single})() {
		t.Error("ready needs an applied discovery and this replica live")
	}
}
