// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build !linux

package endpoint

import (
	"context"
	"errors"

	"github.com/eclipse-basyx/basyx-datalink/internal/aid"
)

var errCANPlatform = errors.New("local SocketCAN requires Linux or configure a socketcand gateway")

func localCAN(*aid.Property, func(any, error)) (canReader, error) {
	return canReader{}, errCANPlatform
}

func sendCAN(context.Context, *aid.CAN, []byte) Outcome {
	return refused(errCANPlatform.Error(), errCANPlatform)
}
