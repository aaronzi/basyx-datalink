// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package modbussim is a minimal Modbus TCP server for the tests and the
// demo's simulator. It answers the four read functions from its tables and
// the four write functions into them, for any unit, and an address it does
// not have with exception 2.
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
	refuse   byte // the exception for writes, 0 for none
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

// Holding gives a holding register and whether the server has it.
func (s *Server) Holding(address uint16) (uint16, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.holding[address]
	return r, ok
}

// Coil gives a coil and whether the server has it.
func (s *Server) Coil(address uint16) (bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	on, ok := s.coils[address]
	return on, ok
}

// RefuseWrites answers writes with the exception code; 0 takes them again.
func (s *Server) RefuseWrites(code byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = code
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
	switch {
	case fn == 5 || fn == 6 || fn == 15 || fn == 16:
		if s.refuse != 0 {
			return fail(s.refuse)
		}
		return s.write(pdu, fail)
	case len(pdu) != 5 || fn < 1 || fn > 4:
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

// write applies a write request to the coils or holding registers the
// server has. The caller holds s.mu.
func (s *Server) write(pdu []byte, fail func(byte) []byte) []byte {
	fn := pdu[0]
	if len(pdu) < 5 {
		return fail(3)
	}
	address := binary.BigEndian.Uint16(pdu[1:])
	switch fn {
	case 5:
		v := binary.BigEndian.Uint16(pdu[3:])
		if _, ok := s.coils[address]; !ok {
			return fail(2)
		}
		if v != 0 && v != 0xFF00 {
			return fail(3)
		}
		s.coils[address] = v == 0xFF00
		return pdu
	case 6:
		if _, ok := s.holding[address]; !ok {
			return fail(2)
		}
		s.holding[address] = binary.BigEndian.Uint16(pdu[3:])
		return pdu
	}
	quantity := binary.BigEndian.Uint16(pdu[3:])
	if len(pdu) < 6 || int(pdu[5]) != len(pdu)-6 || quantity == 0 {
		return fail(3)
	}
	data := pdu[6:]
	for i := range quantity {
		if fn == 15 {
			if _, ok := s.coils[address+i]; !ok || int(i/8) >= len(data) {
				return fail(2)
			}
		} else if _, ok := s.holding[address+i]; !ok || int(2*i+1) >= len(data) {
			return fail(2)
		}
	}
	for i := range quantity {
		if fn == 15 {
			s.coils[address+i] = data[i/8]&(1<<(i%8)) != 0
		} else {
			s.holding[address+i] = binary.BigEndian.Uint16(data[2*i:])
		}
	}
	return pdu[:5]
}
