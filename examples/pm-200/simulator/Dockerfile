# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
#
# SPDX-License-Identifier: MIT

# Built with the repository root as the context.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /simulator ./examples/pm-200/simulator

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /simulator /simulator
ENTRYPOINT ["/simulator"]
