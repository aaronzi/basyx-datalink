// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package members tells which replica owns an AIMC: the live replicas are
// the members of a rendezvous hash over the AIMC IDs.
package members

import (
	"crypto/sha256"
	"encoding/binary"
)

// Set is the live replicas.
type Set interface {
	// Self is this replica's name.
	Self() string
	// Live gives the names of the live replicas.
	Live() []string
	// Changed receives a value when Live changes, after Live gives the new
	// replicas. It has room for one
	// value, and a change that finds it full is dropped, since the change
	// before it has not been taken yet.
	Changed() <-chan struct{}
}

// Single is the set of one replica.
type Single string

// Self gives the replica's name.
func (s Single) Self() string { return string(s) }

// Live gives the replica alone.
func (s Single) Live() []string { return []string{string(s)} }

// Changed gives a channel that never receives.
func (Single) Changed() <-chan struct{} { return nil }

// Owner gives the live replica with the highest hash of its name and the
// key, or "" if none is live. When a replica leaves, only its keys move,
// and when one joins, it takes keys only from the others.
func Owner(live []string, key string) string {
	var owner string
	var best uint64
	for _, m := range live {
		h := sha256.Sum256([]byte(m + "\x00" + key))
		if s := binary.BigEndian.Uint64(h[:8]); owner == "" || s > best || s == best && m < owner {
			owner, best = m, s
		}
	}
	return owner
}
