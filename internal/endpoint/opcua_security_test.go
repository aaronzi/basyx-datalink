// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gopcua/opcua/id"
	"github.com/gopcua/opcua/server"
	"github.com/gopcua/opcua/ua"
	"github.com/gopcua/opcua/uasc"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"github.com/eclipse-basyx/basyx-datalink/internal/opcuasim"
	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
	"github.com/eclipse-basyx/basyx-datalink/internal/secrets"
)

// testCertificate gives a certificate for 127.0.0.1 signed by parent, or by
// itself if parent is nil.
func testCertificate(t *testing.T, name string, ca bool, notAfter time.Time, parent *x509.Certificate, parentKey *rsa.PrivateKey) (*x509.Certificate, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	uri, _ := url.Parse("urn:datalink:test:" + name)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		URIs:         []*url.URL{uri},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageDataEncipherment |
			x509.KeyUsageContentCommitment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  ca,
	}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c, key
}

// securedServer serves Basic256Sha256 with SignAndEncrypt and user name
// logins, besides policy None.
func securedServer(t *testing.T, cert *x509.Certificate, key *rsa.PrivateKey, opts ...server.Option) (*opcuasim.Server, string) {
	t.Helper()
	s, host, err := opcuasim.NewLocal(context.Background(), append([]server.Option{
		server.Certificate(cert.Raw), server.PrivateKey(key),
		server.EnableSecurity("Basic256Sha256", ua.MessageSecurityModeSignAndEncrypt),
		server.EnableAuthMode(ua.UserTokenTypeUserName)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, host
}

func TestOPCUASecurityConnects(t *testing.T) {
	year := time.Now().AddDate(1, 0, 0)
	serverCert, serverKey := testCertificate(t, "server", false, year, nil, nil)
	clientCert, clientKey := testCertificate(t, "datalink", false, year, nil, nil)
	other, _ := testCertificate(t, "other", false, year, nil, nil)
	s, host := securedServer(t, serverCert, serverKey)
	s.Set("Temperature", 21.5)
	t.Setenv("OPCUA_USER", "operator")
	t.Setenv("OPCUA_PASSWORD", "secret")
	trusted := OPCUASecurity{Certificate: clientCert.Raw, Key: clientKey, Trust: []*x509.Certificate{serverCert}}
	login := &aid.Login{AID: "urn:aid", Interface: "InterfaceOPCUA", Scheme: "login_sc"}
	bound := secrets.Store{{AID: "urn:aid", Interface: "InterfaceOPCUA", Scheme: "login_sc", Origin: "opc.tcp://" + host,
		Username: secrets.Secret{Env: "OPCUA_USER"}, Password: secrets.Secret{Env: "OPCUA_PASSWORD"}}}
	secure := func(policy string, mode ua.MessageSecurityMode, login *aid.Login) plan.Source {
		src := opcuaSource(host, "ns=2;s=Temperature", "number")
		src.Device.OPCUA.Policy, src.Device.OPCUA.Mode, src.Device.OPCUA.Login = policy, mode, login
		return src
	}
	cases := []struct {
		name     string
		security OPCUASecurity
		store    secrets.Store
		src      plan.Source
		want     string // the error, or "" for 21.5
	}{
		{"anonymous", trusted, nil, secure(ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt, nil), ""},
		{"login", trusted, bound, secure(ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt, login), ""},
		{"login without a credential", trusted, nil, secure(ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt, login), "no credential is bound"},
		{"untrusted server", OPCUASecurity{Certificate: clientCert.Raw, Key: clientKey, Trust: []*x509.Certificate{other}}, nil,
			secure(ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt, nil), "is not trusted"},
		{"no client certificate", OPCUASecurity{Trust: []*x509.Certificate{serverCert}}, nil,
			secure(ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt, nil), "opcua.certificate and opcua.key are not configured"},
		{"policy not offered", trusted, nil, secure(ua.SecurityPolicyURIAes256Sha256RsaPss, ua.MessageSecurityModeSign, nil), "offers no endpoint"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pool := localPool()
			pool.OPCUASecurity, pool.secrets = c.security, c.store
			t.Cleanup(pool.Close)
			v, err := pool.Read(context.Background(), c.src)
			switch {
			case c.want == "" && (err != nil || v != 21.5):
				t.Fatalf("got %v, %v", v, err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("got %v, %v, want %q", v, err, c.want)
			}
		})
	}

	// A plan without security on the same server gets a session of its own.
	pool := localPool()
	pool.OPCUASecurity = trusted
	t.Cleanup(pool.Close)
	for _, src := range []plan.Source{opcuaSource(host, "ns=2;s=Temperature", "number"), secure(ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt, nil)} {
		if _, err := pool.Read(context.Background(), src); err != nil {
			t.Fatal(err)
		}
	}
	if len(pool.opcua) != 2 {
		t.Fatalf("%d sessions, want 2", len(pool.opcua))
	}
}

// TestOPCUASecurityCA: a server certificate issued by a trusted CA works
// end to end, whether the server sends it alone or with its chain.
func TestOPCUASecurityCA(t *testing.T) {
	year := time.Now().AddDate(1, 0, 0)
	ca, caKey := testCertificate(t, "ca", true, year, nil, nil)
	leaf, leafKey := testCertificate(t, "server", false, year, ca, caKey)
	clientCert, clientKey := testCertificate(t, "datalink", false, year, nil, nil)
	for name, sent := range map[string][]byte{"alone": leaf.Raw, "with its chain": append(slices.Clone(leaf.Raw), ca.Raw...)} {
		t.Run(name, func(t *testing.T) {
			s, host, err := opcuasim.NewLocal(context.Background(),
				server.Certificate(sent), server.PrivateKey(leafKey),
				server.EnableSecurity("Basic256Sha256", ua.MessageSecurityModeSignAndEncrypt))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			s.Set("Temperature", 21.5)
			pool := localPool()
			pool.OPCUASecurity = OPCUASecurity{Certificate: clientCert.Raw, Key: clientKey, Trust: []*x509.Certificate{ca}}
			t.Cleanup(pool.Close)
			src := opcuaSource(host, "ns=2;s=Temperature", "number")
			src.Device.OPCUA.Policy, src.Device.OPCUA.Mode = ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt
			if v, err := pool.Read(context.Background(), src); err != nil || v != 21.5 {
				t.Fatalf("got %v, %v", v, err)
			}
		})
	}
}

// TestOPCUASecuredReconnect: a secured session that is lost connects again
// only to a server whose certificate is trusted.
func TestOPCUASecuredReconnect(t *testing.T) {
	defer func(d time.Duration) { opcuaReconnect = d }(opcuaReconnect)
	opcuaReconnect = 100 * time.Millisecond
	year := time.Now().AddDate(1, 0, 0)
	serverCert, serverKey := testCertificate(t, "server", false, year, nil, nil)
	otherCert, otherKey := testCertificate(t, "other", false, year, nil, nil)
	clientCert, clientKey := testCertificate(t, "datalink", false, year, nil, nil)
	// gopcua's server lists only the endpoints of the URL asked for, so each
	// also names the proxy's, which it does not listen on.
	device, host := newProxy(t, "")
	_, port, _ := net.SplitHostPort(host)
	n, _ := strconv.Atoi(port)
	proxied := server.EndPoint("127.0.0.1", n)
	first, firstAt := securedServer(t, serverCert, serverKey, proxied)
	first.Set("Temperature", 41.5)
	impostor, impostorAt := securedServer(t, otherCert, otherKey, proxied)
	impostor.Set("Temperature", 99.0)
	restarted, restartedAt := securedServer(t, serverCert, serverKey, proxied)
	restarted.Set("Temperature", 44.5)
	device.restart(firstAt)
	pool := localPool()
	pool.OPCUAQueueSize = 4
	pool.OPCUASecurity = OPCUASecurity{Certificate: clientCert.Raw, Key: clientKey, Trust: []*x509.Certificate{serverCert}}
	t.Cleanup(pool.Close)
	src := opcuaSource(host, "ns=2;s=Temperature", "number")
	src.Sampling = 200 * time.Millisecond
	src.Device.OPCUA.Policy, src.Device.OPCUA.Mode = ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt
	got := make(chan any, 1000)
	stop, err := pool.Subscribe(context.Background(), src, func(v any, err error) {
		if err != nil {
			v = err
		}
		got <- v
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	// until gives the delivered errors until want, and fails on any other
	// value.
	until := func(want float64) []string {
		t.Helper()
		var errs []string
		for {
			select {
			case v := <-got:
				if err, ok := v.(error); ok {
					errs = append(errs, err.Error())
					continue
				}
				if v != want {
					t.Fatalf("got %v, errors %q", v, errs)
				}
				return errs
			case <-time.After(20 * time.Second):
				t.Fatalf("no %v, errors %q", want, errs)
				return nil
			}
		}
	}
	until(41.5)
	checkOPCUAItem(t, first, "Temperature", 4, src.Sampling)
	device.restart(impostorAt)
	deadline := time.After(20 * time.Second)
	for refused := false; !refused; {
		select {
		case v := <-got:
			if err, ok := v.(error); !ok {
				t.Fatalf("got %v from the impostor", v)
			} else {
				refused = strings.Contains(err.Error(), "is not trusted")
			}
		case <-deadline:
			t.Fatal("the impostor was not refused")
		}
	}
	device.restart(restartedAt)
	until(44.5)
	checkOPCUAItem(t, restarted, "Temperature", 4, src.Sampling)
}

func TestOPCUATrusted(t *testing.T) {
	year := time.Now().AddDate(1, 0, 0)
	ca, caKey := testCertificate(t, "ca", true, year, nil, nil)
	issued, _ := testCertificate(t, "server", false, year, ca, caKey)
	pinned, pinnedKey := testCertificate(t, "pinned", false, year, nil, nil)
	expired, _ := testCertificate(t, "expired", false, time.Now().Add(-time.Minute), nil, nil)
	trust := OPCUASecurity{Trust: []*x509.Certificate{ca, pinned, expired}}
	cases := []struct {
		name, host string
		der        []byte
		want       string // the error, or "" if trusted
	}{
		{"pinned", "127.0.0.1", pinned.Raw, ""},
		{"pinned for another host", "pm-200.local", pinned.Raw, "is not for pm-200.local"},
		{"issued by a trusted CA", "127.0.0.1", issued.Raw, ""},
		{"issued with its chain", "127.0.0.1", append(issued.Raw, ca.Raw...), ""},
		{"issued for another host", "pm-200.local", issued.Raw, "is not for pm-200.local"},
		{"expired", "127.0.0.1", expired.Raw, "is not valid now"},
		{"not a certificate", "127.0.0.1", issued.Raw[:10], "can not be read"},
	}
	for _, c := range cases {
		err := trust.trusted(c.der, c.host)
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if err := (OPCUASecurity{Trust: []*x509.Certificate{pinned}}).trusted(issued.Raw, "pm-200.local"); err == nil || !strings.Contains(err.Error(), "is not trusted") {
		t.Errorf("a certificate of an untrusted CA for another host: %v", err)
	}
	// A pinned device certificate is no CA, even if its key can sign.
	byDevice, _ := testCertificate(t, "server", false, year, pinned, pinnedKey)
	if err := (OPCUASecurity{Trust: []*x509.Certificate{pinned}}).trusted(byDevice.Raw, "127.0.0.1"); err == nil {
		t.Error("a certificate issued by a pinned device certificate is trusted")
	}
}

// Some PLCs reject an anonymous token unless it carries the policy ID
// advertised by the endpoint. The default gopcua server accepts any ID.
func TestBrowseOPCUAAnonymousPolicyID(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().(*net.TCPAddr)
	srv := server.New(server.EndPoint(addr.IP.String(), addr.Port),
		server.EnableSecurity("None", ua.MessageSecurityModeNone),
		server.EnableAuthMode(ua.UserTokenTypeAnonymous))
	srv.RegisterHandler(id.ActivateSessionRequest_Encoding_DefaultBinary, func(_ *uasc.SecureChannel, r ua.Request, _ uint32) (ua.Response, error) {
		req := r.(*ua.ActivateSessionRequest)
		tok, ok := req.UserIdentityToken.Value.(*ua.AnonymousIdentityToken)
		if !ok || tok.PolicyID != srv.Endpoints()[0].UserIdentityTokens[0].PolicyID {
			return nil, ua.StatusBadIdentityTokenInvalid
		}
		return &ua.ActivateSessionResponse{ResponseHeader: &ua.ResponseHeader{RequestHandle: req.RequestHeader.RequestHandle}}, nil
	})
	_ = l.Close()
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	pool := localPool()
	t.Cleanup(pool.Close)
	endpoint, err := aid.OPCUAServer("opc.tcp://" + addr.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := pool.BrowseOPCUA(t.Context(), endpoint, "i=85", ""); err != nil {
		t.Fatal(err)
	}
}

// TestBrowseSecuredOPCUA: browsing connects with the interface's security
// and login, and uses a plan's session with the same.
func TestBrowseSecuredOPCUA(t *testing.T) {
	year := time.Now().AddDate(1, 0, 0)
	serverCert, serverKey := testCertificate(t, "server", false, year, nil, nil)
	clientCert, clientKey := testCertificate(t, "datalink", false, year, nil, nil)
	s, host := securedServer(t, serverCert, serverKey)
	s.Set("Temperature", 21.5)
	t.Setenv("OPCUA_USER", "operator")
	t.Setenv("OPCUA_PASSWORD", "secret")
	pool := localPool()
	pool.OPCUASecurity = OPCUASecurity{Certificate: clientCert.Raw, Key: clientKey, Trust: []*x509.Certificate{serverCert}}
	pool.secrets = secrets.Store{{AID: "urn:aid", Interface: "InterfaceOPCUA", Scheme: "login_sc", Origin: "opc.tcp://" + host,
		Username: secrets.Secret{Env: "OPCUA_USER"}, Password: secrets.Secret{Env: "OPCUA_PASSWORD"}}}
	t.Cleanup(pool.Close)
	server, err := aid.OPCUAServer("opc.tcp://" + host)
	if err != nil {
		t.Fatal(err)
	}
	server.Policy, server.Mode = ua.SecurityPolicyURIBasic256Sha256, ua.MessageSecurityModeSignAndEncrypt
	server.Login = &aid.Login{AID: "urn:aid", Interface: "InterfaceOPCUA", Scheme: "login_sc"}
	browse := func() {
		t.Helper()
		nodes, _, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;i=85", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range nodes {
			if n.NodeID == "ns=2;s=Temperature" {
				return
			}
		}
		t.Fatalf("no Temperature in %+v", nodes)
	}
	browse()
	if len(pool.opcua) != 0 {
		t.Fatalf("browsing left %d sessions", len(pool.opcua))
	}
	// The browse logs in and checks the server's certificate.
	store, trusted := pool.secrets, pool.OPCUASecurity
	pool.secrets = nil
	if _, _, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;i=85", ""); err == nil || !strings.Contains(err.Error(), "no credential is bound") {
		t.Errorf("without the credential: %v", err)
	}
	pool.secrets = store
	other, _ := testCertificate(t, "other", false, year, nil, nil)
	pool.OPCUASecurity.Trust = []*x509.Certificate{other}
	if _, _, err := pool.BrowseOPCUA(context.Background(), server, "ns=2;i=85", ""); err == nil || !strings.Contains(err.Error(), "is not trusted") {
		t.Errorf("untrusted server: %v", err)
	}
	pool.OPCUASecurity = trusted
	src := opcuaSource(host, "ns=2;s=Temperature", "number")
	src.Device.OPCUA = &aid.OPCUA{Endpoint: server.Endpoint, Host: server.Host, NodeID: "ns=2;s=Temperature", Policy: server.Policy, Mode: server.Mode, Login: server.Login}
	if _, err := pool.Read(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	// Without the credential only the plan's session, logged in already, works.
	pool.secrets = nil
	browse()
}
