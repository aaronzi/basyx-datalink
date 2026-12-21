// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

// RAW mode streams all frames. Bound each message and retain bytes after
// the delimiter even if TCP coalesces the handshake and the first frame.
func (p *Pool) socketcand(ctx context.Context, c *aid.CAN) (net.Conn, *bufio.Reader, error) {
	setup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := p.guard.DialContext(setup, "tcp", c.Gateway)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := setup.Deadline()
	rd := bufio.NewReaderSize(conn, 256)
	err = conn.SetDeadline(deadline)
	for _, cmd := range []string{"", "< open " + c.Bus + " >", "< rawmode >"} {
		if err != nil {
			break
		}
		want := "< hi >"
		if cmd != "" {
			want = "< ok >"
			if _, err = io.WriteString(conn, cmd); err != nil {
				break
			}
		}
		var reply []byte
		reply, err = rd.ReadSlice('>')
		if err == nil && strings.TrimSpace(string(reply)) != want {
			err = fmt.Errorf("socketcand: expected %s", want)
		}
	}
	if err == nil {
		err = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, rd, nil
}

// socketcand uses the digit count to distinguish low extended IDs.
func gatewayID(c *aid.CAN) string {
	if c.Extended {
		return fmt.Sprintf("%08X", c.ID)
	}
	return fmt.Sprintf("%03X", c.ID)
}

func (p *Pool) gatewayCAN(ctx context.Context, d *aid.Property, deliver func(any, error)) (canReader, error) {
	conn, rd, err := p.socketcand(ctx, d.CAN)
	if err != nil {
		return canReader{}, err
	}
	prefix := "< frame " + gatewayID(d.CAN) + " "
	index, limit := 4, 8
	if d.CAN.FD {
		prefix = "< fdframe " + gatewayID(d.CAN) + " "
		index, limit = 5, 64
	}
	return canReader{conn, func() error {
		for {
			message, err := rd.ReadSlice('>')
			if err != nil {
				return err
			}
			line := strings.TrimSpace(string(message))
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) != index+2 || fields[index+1] != ">" || len(fields[index]) > 2*limit {
				deliver(nil, fmt.Errorf("socketcand: invalid frame length"))
				continue
			}
			data, err := hex.DecodeString(fields[index])
			if err != nil {
				deliver(nil, err)
				continue
			}
			deliver(decodeCAN(d, data))
		}
	}}, nil
}

func (p *Pool) sendGatewayCAN(ctx context.Context, c *aid.CAN, data []byte) Outcome {
	conn, _, err := p.socketcand(ctx, c)
	if err != nil {
		return failed(err, false)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	var cmd strings.Builder
	if c.FD {
		fmt.Fprintf(&cmd, "< fdsend %s 00 ", gatewayID(c))
	} else {
		fmt.Fprintf(&cmd, "< send %s ", gatewayID(c))
	}
	fmt.Fprintf(&cmd, "%d", len(data))
	for _, b := range data {
		fmt.Fprintf(&cmd, " %x", b)
	}
	cmd.WriteString(" >")
	if err := ctx.Err(); err != nil {
		return failed(err, false)
	}
	n, err := io.WriteString(conn, cmd.String())
	if err != nil {
		return failed(err, n > 0)
	}
	// No acknowledgement of a successful transmission in RAW mode.
	return Outcome{Result: Sent, Reached: true}
}
