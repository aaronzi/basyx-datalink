// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/eclipse-basyx/basyx-datalink/internal/modbussim"
	"github.com/gosnmp/gosnmp"
	"github.com/otfabric/go-bacnet"
	bacserver "github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-ethernetip/cip"
	"github.com/otfabric/go-ethernetip/logix"
	enip "github.com/otfabric/go-ethernetip/server"
	s7 "github.com/otfabric/go-s7comm/server"
)

func listen(addr string) net.Listener {
	l, err := net.Listen("tcp", addr)
	check(err)
	return l
}

// The driver sets one positive 16-bit sequence number per sample. No
// hardware or host interfaces are used. Only the selected source changes.
func devices() {
	var httpValue, ioValue, mtValue, snmpValue atomic.Uint32
	go snmp(&snmpValue)
	frames := make(chan uint16, 1)
	go gateway(frames)
	mb := modbussim.New()
	mb.SetHolding(0, 0)
	go func() { check(mb.Serve(listen(":1502"))) }()
	plc, err := s7.New(s7.Config{})
	check(err)
	check(plc.RegisterDB(1, make([]byte, 2), s7.AreaOptions{}))
	go func() { check(plc.ListenAndServe(context.Background(), ":1102")) }()
	e, err := enip.New(enip.WithIOAddress("127.0.0.1:0"))
	check(err)
	tags := logix.NewTagServer()
	check(tags.AddTag("Reading", cip.TypeDINT))
	tags.Attach(e)
	check(e.Listen(":44818"))
	go func() { check(e.Serve()) }()
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 1234, Name: "bench", VendorID: 999})
	check(err)
	point, err := object.NewAnalogValue(object.PointConfig{Instance: 1, Name: "Reading", Units: 62})
	check(err)
	check(dev.Add(point))
	_, err = bacserver.New(dev, bacserver.WithLocalAddr("0.0.0.0:47808"))
	check(err)

	http.HandleFunc("GET /reading", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, httpValue.Load())
	})
	http.HandleFunc("GET /current", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<MTConnectStreams xmlns="urn:mtconnect.org:MTConnectStreams:2.7"><Header/><Streams><DeviceStream name="bench"><ComponentStream><Samples><Load dataItemId="S1">%d</Load></Samples></ComponentStream></DeviceStream></Streams></MTConnectStreams>`, mtValue.Load())
	})
	http.HandleFunc("GET /iolink/", func(w http.ResponseWriter, _ *http.Request) {
		v := ioValue.Load()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"getData":{"ioLink":{"valid":true,"value":[%d,%d]}}}`, v>>8, v&255)
	})
	http.HandleFunc("POST /source/{protocol}/{value}", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.ParseUint(r.PathValue("value"), 10, 15)
		if err != nil {
			http.Error(w, "invalid value", 400)
			return
		}
		v := uint16(n)
		switch r.PathValue("protocol") {
		case "http":
			httpValue.Store(uint32(v))
		case "mtconnect":
			mtValue.Store(uint32(v))
		case "iolink":
			ioValue.Store(uint32(v))
		case "snmp":
			snmpValue.Store(uint32(v))
		case "modbus":
			mb.SetHolding(0, v)
		case "s7":
			err = plc.Write(s7.AreaDB, 1, 0, binary.BigEndian.AppendUint16(nil, v))
		case "enip":
			value, e := logix.Ints(cip.TypeDINT, int64(v))
			check(e)
			err = tags.Set("Reading", value)
		case "bacnet":
			err = point.SetPresentValue(bacnet.RealValue(float32(v)))
		case "can":
			select {
			case frames <- v:
			case <-r.Context().Done():
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.WriteHeader(204)
	})
}

func snmp(value *atomic.Uint32) {
	c, err := net.ListenPacket("udp", ":1161")
	check(err)
	codec := &gosnmp.GoSNMP{}
	b := make([]byte, 65535)
	for {
		n, peer, err := c.ReadFrom(b)
		check(err)
		req, err := codec.SnmpDecodePacket(b[:n])
		if err != nil || req.PDUType != gosnmp.GetRequest || len(req.Variables) != 1 {
			continue
		}
		req.PDUType = gosnmp.GetResponse
		req.Variables[0].Type = gosnmp.Integer
		req.Variables[0].Value = int(value.Load())
		data, err := req.MarshalMsg()
		check(err)
		_, err = c.WriteTo(data, peer)
		check(err)
	}
}

// Minimal socketcand endpoint for one read-only classical CAN signal.
func gateway(frames <-chan uint16) {
	ln := listen(":29536")
	for {
		conn, err := ln.Accept()
		check(err)
		go func() {
			defer conn.Close()
			reader := bufio.NewReader(conn)
			for _, pair := range [][2]string{{"< hi >", "< open can0 >"}, {"< ok >", "< rawmode >"}} {
				_, _ = conn.Write([]byte(pair[0]))
				got, err := reader.ReadString('>')
				if err != nil || got != pair[1] {
					return
				}
			}
			_, _ = conn.Write([]byte("< ok >"))
			closed := make(chan struct{})
			go func() { _, _ = reader.ReadByte(); close(closed) }()
			for {
				select {
				case <-closed:
					return
				case v := <-frames:
					if _, err := fmt.Fprintf(conn, "< frame 123 1.0 %04X >", v); err != nil {
						return
					}
				}
			}
		}()
	}
}
