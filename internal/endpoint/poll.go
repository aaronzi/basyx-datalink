// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/gopcua/opcua/ua"

	"github.com/eclipse-basyx/basyx-datalink/internal/plan"
)

// pollGroup polls the sources that send the same request at the same
// interval: one request per tick, whose answer each of them decodes.
type pollGroup struct {
	src     plan.Source // whose request is sent; the same for every member
	members map[*poller]bool
	last    *polled // the newest answer, for members that join
	cancel  context.CancelFunc
	// deliveries is held while answers are given, so that a member that
	// joins never gets an older answer after a newer one.
	deliveries sync.Mutex
}

type poller struct {
	src     plan.Source
	deliver Deliver
}

type polled struct {
	raw  any
	meta Metadata
	err  error
}

// Poll reads the polled source every src.Interval and delivers its values
// until stop is called. Sources whose request and interval are the same
// share one read per tick. A source that joins others gets their newest
// value at once instead of waiting for the next tick.
func (p *Pool) Poll(src plan.Source, deliver Deliver) (stop func()) {
	key := requestKey(src) + "\x00" + src.Interval.String()
	m := &poller{src: src, deliver: deliver}
	p.mu.Lock()
	g := p.polls[key]
	if g == nil {
		ctx, cancel := context.WithCancel(context.Background())
		g = &pollGroup{src: src, members: map[*poller]bool{}, cancel: cancel}
		p.polls[key] = g
		go p.runPoll(ctx, g)
	}
	g.members[m] = true
	p.mu.Unlock()
	g.deliveries.Lock()
	p.mu.Lock()
	last := g.last // perhaps newer than when it joined, and given to it already
	p.mu.Unlock()
	if last != nil {
		m.give(last)
	}
	g.deliveries.Unlock()
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(g.members, m)
		if len(g.members) == 0 {
			g.cancel()
			if p.polls[key] == g {
				delete(p.polls, key)
			}
		}
	}
}

func (p *Pool) runPoll(ctx context.Context, g *pollGroup) {
	// Groups start together; a random offset keeps their requests to one
	// device from arriving in the same instant.
	select {
	case <-ctx.Done():
		return
	case <-time.After(rand.N(min(g.src.Interval, time.Second))):
	}
	ticker := time.NewTicker(g.src.Interval)
	defer ticker.Stop()
	for {
		raw, err := p.fetch(ctx, g.src)
		if ctx.Err() != nil {
			return
		}
		got := &polled{raw: raw, err: err, meta: Metadata{ReceivedAt: time.Now().UTC()}}
		if dv, ok := raw.(*ua.DataValue); ok {
			got.meta.OPCUAMetadata = opcuaMetadata(dv)
		}
		g.deliveries.Lock()
		p.mu.Lock()
		g.last = got
		members := slices.Collect(maps.Keys(g.members))
		p.mu.Unlock()
		for _, m := range members {
			m.give(got)
		}
		g.deliveries.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *poller) give(a *polled) {
	if a.err != nil {
		m.deliver(nil, a.meta, a.err)
		return
	}
	v, err := decode(m.src, a.raw)
	m.deliver(v, a.meta, err)
}
