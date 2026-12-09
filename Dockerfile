# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
#
# SPDX-License-Identifier: MIT

FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /datalink ./cmd/datalink

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /datalink /datalink
ENTRYPOINT ["/datalink"]
