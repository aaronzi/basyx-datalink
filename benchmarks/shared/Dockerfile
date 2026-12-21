# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT
FROM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/modbussim internal/modbussim
COPY benchmarks/shared benchmarks/shared
RUN CGO_ENABLED=0 go build -o /fixture ./benchmarks/shared
FROM scratch
COPY --from=build /fixture /fixture
USER 65532
ENTRYPOINT ["/fixture"]
