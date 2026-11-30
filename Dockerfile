# cross-compile natively instead of building under QEMU for each platform
FROM --platform=$BUILDPLATFORM golang:1.22-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/tama-router ./cmd/tama-router

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata \
  && adduser -D -H -u 10001 tama
WORKDIR /app
COPY --from=build /out/tama-router /app/tama-router
RUN mkdir -p /app/data && chown -R tama:tama /app
USER tama
ENV LISTEN_ADDR=:8080 \
    DATA_DIR=/app/data \
    PUBLIC_URL=http://localhost:8080
EXPOSE 8080
VOLUME ["/app/data"]
ENTRYPOINT ["/app/tama-router"]
