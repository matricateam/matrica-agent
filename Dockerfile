ARG GO_IMAGE=golang:1.25.11-alpine3.23@sha256:60e626bbde32def8694687d03536ea4341b19e5f068e9a630225a1dfbd0505c9
ARG RUNTIME_IMAGE=alpine:3.23.4@sha256:5b10f432ef3da1b8d4c7eb6c487f2f5a8f096bc91145e68878dd4a5019afde11

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
WORKDIR /src
ENV GOTOOLCHAIN=local

COPY go.mod go.sum ./
RUN --mount=type=secret,id=build_ca \
    if [ -f /run/secrets/build_ca ]; then export SSL_CERT_FILE=/run/secrets/build_ca; fi \
 && go mod download && go mod verify

COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS
ARG TARGETARCH
RUN GOPROXY=off CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
    go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/matrica-agent ./cmd/matrica-agent

FROM ${RUNTIME_IMAGE}
ARG APP_VERSION=dev
ARG GIT_SHA=unknown
LABEL org.opencontainers.image.title="Matrica Agent" \
      org.opencontainers.image.source="https://github.com/matricateam/matrica-agent" \
      org.opencontainers.image.version="${APP_VERSION}" \
      org.opencontainers.image.revision="${GIT_SHA}"

RUN addgroup -S -g 10001 matrica \
 && adduser -S -D -H -u 10001 -G matrica -h /var/lib/matrica matrica \
 && install -d -m 0700 -o matrica -g matrica /var/lib/matrica /var/lib/matrica/matrica-agent

ENV XDG_CONFIG_HOME=/var/lib/matrica
COPY --from=build /out/matrica-agent /usr/local/bin/matrica-agent
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/matrica-agent"]
