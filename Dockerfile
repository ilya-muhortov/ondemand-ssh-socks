FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
WORKDIR /src
COPY main.go .
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/socks-proxy main.go

FROM alpine:3.23
RUN apk add --no-cache openssh-client && mkdir -p /var/lib/socks-proxy
COPY --from=builder /out/socks-proxy /usr/local/bin/socks-proxy
ENTRYPOINT ["/usr/local/bin/socks-proxy"]
