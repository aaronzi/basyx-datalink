// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package main

import (
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/eclipse-basyx/basyx-datalink/internal/config"
	"github.com/eclipse-basyx/basyx-datalink/internal/mqtttest"
)

func TestMQTTSecurity(t *testing.T) {
	pair := mqtttest.SelfSigned(t)
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, keyFile := filepath.Join(t.TempDir(), "tls.crt"), filepath.Join(t.TempDir(), "tls.key")
	for path, block := range map[string]*pem.Block{cert: {Type: "CERTIFICATE", Bytes: pair.Certificate[0]}, keyFile: {Type: "PRIVATE KEY", Bytes: key}} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := new(config.Config)
	if s, err := mqttSecurity(cfg, log); err != nil || s.RootCAs != nil {
		t.Fatalf("the system's CAs: %+v, %v", s, err)
	}
	cfg.Devices.MQTT.CA = cert
	cfg.Devices.MQTT.Certificates = []config.ClientCertificate{{Origin: "mqtts://Broker.local:8883", Certificate: cert, Key: keyFile}}
	s, err := mqttSecurity(cfg, log)
	if err != nil || s.RootCAs == nil || s.ClientCertificates["mqtts://broker.local"] == nil {
		t.Fatalf("%+v, %v", s, err)
	}
	cfg.Devices.MQTT.Certificates[0].Key = cert
	if _, err := mqttSecurity(cfg, log); err == nil {
		t.Error("a key file without a key")
	}
	cfg.Devices.MQTT.CA = keyFile
	if _, err := mqttSecurity(cfg, log); err == nil {
		t.Error("a CA file without a certificate")
	}
}
