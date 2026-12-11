// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package modbussim is a minimal Modbus TCP server for the tests and the
// demo's simulator. It answers the four read functions from its tables, for
// any unit, and an address it does not have with exception 2.
package modbussim

import (
	"encoding/binary"
	"io"
	"math"
	"net"
	"sync"
)

// Server holds the coils, discrete inputs and registers it serves.
type Server struct {
	mu       sync.Mutex
	coils    map[uint16]bool
	discrete map[uint16]bool
	holding  map[uint16]uint16
	input    map[uint16]uint16
	requests int
}

// New creates an empty server.
func New() *Server {
	return &Server{coils: map[uint16]bool{}, discrete: map[uint16]bool{}, holding: map[uint16]uint16{}, input: map[uint16]uint16{}}
}

// SetHolding sets holding registers from the address on.
func (s *Server) SetHolding(address uint16, registers ...uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range registers {
		s.holding[address+uint16(i)] = r
	}
}

// SetInput sets input registers from the address on.
func (s *Server) SetInput(address uint16, registers ...uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range registers {
		s.input[address+uint16(i)] = r
	}
}

// SetCoil sets a coil.
func (s *Server) SetCoil(address uint16, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.coils[address] = on
}

// SetDiscrete sets a discrete input.
func (s *Server) SetDiscrete(address uint16, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discrete[address] = on
}

// SetFloat sets a float32 in two holding registers, most significant word
// and byte first.
func (s *Server) SetFloat(address uint16, f float32) {
	bits := math.Float32bits(f)
	s.SetHolding(address, uint16(bits>>16), uint16(bits))
}

// Requests gives how many requests the server answered.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Serve answers the connections of the listener until it is closed.
func (s *Server) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go s.handle(conn)
	}
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	for {
		header := make([]byte, 7)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		length := binary.BigEndian.Uint16(header[4:])
		if length < 2 || length > 254 {
			return
		}
		pdu := make([]byte, length-1)
		if _, err := io.ReadFull(conn, pdu); err != nil {
			return
		}
		resp := s.answer(pdu)
		out := append(header[:4:4], 0, 0, header[6])
		binary.BigEndian.PutUint16(out[4:], uint16(len(resp)+1))
		if _, err := conn.Write(append(out, resp...)); err != nil {
			return
		}
	}
}

func (s *Server) answer(pdu []byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	fn := pdu[0]
	fail := func(code byte) []byte { return []byte{fn | 0x80, code} }
	if len(pdu) != 5 || fn < 1 || fn > 4 {
		return fail(1)
	}
	address, quantity := binary.BigEndian.Uint16(pdu[1:]), binary.BigEndian.Uint16(pdu[3:])
	if quantity == 0 || fn <= 2 && quantity > 2000 || fn > 2 && quantity > 125 {
		return fail(3)
	}
	if fn <= 2 {
		bits := map[byte]map[uint16]bool{1: s.coils, 2: s.discrete}[fn]
		data := make([]byte, (quantity+7)/8)
		for i := range quantity {
			on, ok := bits[address+i]
			if !ok {
				return fail(2)
			}
			if on {
				data[i/8] |= 1 << (i % 8)
			}
		}
		return append([]byte{fn, byte(len(data))}, data...)
	}
	registers := map[byte]map[uint16]uint16{3: s.holding, 4: s.input}[fn]
	data := make([]byte, 2*quantity)
	for i := range quantity {
		r, ok := registers[address+i]
		if !ok {
			return fail(2)
		}
		binary.BigEndian.PutUint16(data[2*i:], r)
	}
	return append([]byte{fn, byte(len(data))}, data...)
}
