// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package endpoint

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
	"golang.org/x/sys/unix"
)

// Both Linux frame layouts start with the native-endian can_id, length
// and three bytes of flags/padding. A CAN FD frame has 64 data bytes.
const canFDSize = 8 + 64

func canWireID(c *aid.CAN) uint32 {
	if c.Extended {
		return c.ID | unix.CAN_EFF_FLAG
	}
	return c.ID
}

func openCAN(c *aid.CAN, receive bool) (*os.File, error) {
	dev, err := net.InterfaceByName(c.Bus)
	if err != nil {
		return nil, err
	}
	if dev.Flags&net.FlagUp == 0 {
		return nil, fmt.Errorf("CAN interface %s is down", c.Bus)
	}
	fd, err := unix.Socket(unix.AF_CAN, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.CAN_RAW)
	if err != nil {
		return nil, err
	}
	// Match the identifier, standard/extended flag and data frames only.
	var filters []unix.CanFilter
	if receive {
		filters = []unix.CanFilter{{Id: canWireID(c), Mask: unix.CAN_EFF_FLAG | unix.CAN_RTR_FLAG | unix.CAN_EFF_MASK}}
	}
	err = unix.SetsockoptCanRawFilter(fd, unix.SOL_CAN_RAW, unix.CAN_RAW_FILTER, filters)
	if err == nil && c.FD {
		err = unix.SetsockoptInt(fd, unix.SOL_CAN_RAW, unix.CAN_RAW_FD_FRAMES, 1)
	}
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrCAN{Ifindex: dev.Index})
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), c.Bus), nil
}

func localCAN(d *aid.Property, deliver func(any, error)) (canReader, error) {
	f, err := openCAN(d.CAN, true)
	if err != nil {
		return canReader{}, err
	}
	return canReader{f, func() error { return readCAN(f, d, deliver) }}, nil
}

func readCAN(f *os.File, d *aid.Property, deliver func(any, error)) error {
	var frame [canFDSize]byte
	for {
		n, err := f.Read(frame[:])
		if err != nil {
			return err
		}
		if (n != unix.CAN_MTU && n != canFDSize) || (n == canFDSize) != d.CAN.FD || int(frame[4]) > n-8 {
			continue
		}
		deliver(decodeCAN(d, frame[8:8+int(frame[4])]))
	}
}

func sendCAN(ctx context.Context, c *aid.CAN, payload []byte) Outcome {
	f, err := openCAN(c, false)
	if err != nil {
		return failed(err, false)
	}
	defer f.Close()
	size := unix.CAN_MTU
	if c.FD {
		size = canFDSize
	}
	frame := make([]byte, size)
	binary.NativeEndian.PutUint32(frame, canWireID(c))
	frame[4] = byte(len(payload))
	copy(frame[8:], payload)
	if err := ctx.Err(); err != nil {
		return failed(err, false)
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := f.SetWriteDeadline(deadline); err != nil {
			return failed(err, false)
		}
	}
	socket := f
	stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
	defer stop()
	n, err := f.Write(frame)
	if err != nil {
		return failed(err, n > 0)
	}
	if n != size {
		return failed(io.ErrShortWrite, true)
	}
	return Outcome{Result: Sent, Reached: true}
}
