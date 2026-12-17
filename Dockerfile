# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:24-alpine AS ui
WORKDIR /src/web
RUN npm install -g pnpm@10
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /src/web/dist ./web/dist
ARG TARGETOS TARGETARCH VERSION=dev ACTION_REF=sc0rp10n-py/shiplet/action@main
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -tags ui -trimpath -ldflags "-s -w -X main.version=$VERSION -X main.actionRef=$ACTION_REF" -o /shiplet ./cmd/shiplet

# One image for both processes. The worker needs the Docker CLI, git, and what
# the Caddy repo's scripts use (bash, flock).
FROM docker:29-cli
RUN apk add --no-cache bash git util-linux-misc flock ca-certificates tzdata \
 && addgroup -g 7474 shiplet && adduser -D -H -u 7474 -G shiplet shiplet
COPY --from=build /shiplet /usr/local/bin/shiplet
ENTRYPOINT ["shiplet"]
