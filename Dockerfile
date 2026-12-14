# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
#
# SPDX-License-Identifier: MIT

# Go cross-compiles on the build platform, so arm images need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Declared after the download, so that it is shared by all platforms.
ARG TARGETOS TARGETARCH TARGETVARIANT
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags="-s -w" -o /datalink ./cmd/datalink

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /datalink /datalink
ENTRYPOINT ["/datalink"]
