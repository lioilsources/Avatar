# syntax=docker/dockerfile:1
# Kontext buildu je kořen repa (kvůli data/):
#   docker build -f api/Dockerfile -t avatar-api .
# Multi-arch: docker buildx build --platform linux/arm64,linux/amd64 -f api/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src/api
COPY api/go.mod api/go.sum ./
RUN go mod download
COPY api/ ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/avatar-api ./cmd/avatar-api

# Statická binárka, žádný shell. Healthcheck je podpříkaz binárky.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/avatar-api /avatar-api
COPY data/ /app/data/
ENV AVATAR_MODE=api \
    AVATAR_LISTEN_ADDR=:8092 \
    AVATAR_DATA_DIR=/app/data \
    AVATAR_STORAGE_DIR=/data \
    AVATAR_DB_PATH=/data/db/avatar.db
EXPOSE 8092
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/avatar-api", "healthcheck"]
ENTRYPOINT ["/avatar-api"]
