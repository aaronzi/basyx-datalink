// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Command simulator stands in for the PM-200 power meter of the demo: it
// serves the REST API of the demo's AID with basic auth, and publishes power
// and energy to MQTT once a second.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	start := time.Now()
	user, password := os.Getenv("PM200_USER"), os.Getenv("PM200_PASSWORD")

	mux := http.NewServeMux()
	for i, phase := range []string{"l1", "l2", "l3"} {
		mux.HandleFunc("GET /api/measurements/voltage/"+phase, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, 229+float64(i)+rand.Float64())
		})
	}
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"state": "running", "uptime": int(time.Since(start).Seconds())})
	})
	server := &http.Server{Addr: ":8080", ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u+":"+p), []byte(user+":"+password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="PM-200"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})}
	go func() {
		if err := server.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	broker := &url.URL{Scheme: "mqtt", Host: os.Getenv("MQTT_BROKER")}
	cm, err := autopaho.NewConnection(ctx, autopaho.ClientConfig{
		ServerUrls:   []*url.URL{broker},
		KeepAlive:    30,
		ClientConfig: paho.ClientConfig{ClientID: "pm-200-simulator"},
	})
	if err != nil {
		log.Fatal(err)
	}
	energy := 15422.8
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = server.Close()
			return
		case <-ticker.C:
		}
		power := 1800 + rand.Float64()*100
		energy += power / 3600 / 1000
		for topic, value := range map[string]float64{"pm200/000417/power": power, "pm200/000417/energy": energy} {
			payload := strconv.FormatFloat(value, 'f', 3, 64)
			if _, err := cm.Publish(ctx, &paho.Publish{Topic: topic, QoS: 1, Payload: []byte(payload)}); err != nil {
				fmt.Fprintln(os.Stderr, "publish:", err)
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
