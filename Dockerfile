# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:24-alpine AS assets
WORKDIR /build
COPY package.json package-lock.json ./
RUN npm ci --omit=dev

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS compile
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/webgate/ ./cmd/webgate/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/webgate ./cmd/webgate

# The CLI for each desktop system, served by the web service so it always matches the server.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS cli
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY cmd/*.go ./cmd/
COPY internal/ ./internal/
RUN set -e; for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64; do \
        os=${target%/*}; arch=${target#*/}; name=infra-admin-$os-$arch; \
        if [ $os = windows ]; then name=$name.exe; fi; \
        CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags="-s -w" -o /out/$name .; \
    done

FROM nginx:stable-alpine AS web
COPY deploy/nginx.conf.template /etc/nginx/templates/default.conf.template
COPY cmd/webgate/web/ /usr/share/nginx/html/
COPY --from=assets /build/node_modules/@xterm/xterm/lib/xterm.js /build/node_modules/@xterm/xterm/css/xterm.css \
    /build/node_modules/@xterm/addon-fit/lib/addon-fit.js /usr/share/nginx/html/assets/
COPY --from=cli /out/ /usr/share/nginx/html/cli/
COPY deploy/install-cli.sh /usr/share/nginx/html/cli/install.sh
EXPOSE 8080

FROM alpine:3.23
RUN apk add --no-cache ca-certificates \
    && addgroup -S -g 10001 infra \
    && adduser -S -D -H -u 10001 -G infra infra \
    && install -d -m 0755 /data \
    && install -d -o infra -g infra -m 0700 /data/state
WORKDIR /app
COPY --from=compile /out/webgate /usr/local/bin/webgate
COPY --from=assets /build/node_modules/ /app/node_modules/

ENV SSHM_WEB_BIND_ADDRESS=0.0.0.0 \
    SSHM_WEB_DATA_FILE=/data/state/vms.json \
    SSHM_WEB_LOCAL_CLI=0 \
    SSHM_WEB_LOCAL_DOMAIN=0
USER 10001:10001
EXPOSE 8788
ENTRYPOINT ["/usr/local/bin/webgate"]
