# syntax=docker/dockerfile:1

# Build on the runner's own platform and cross-compile: the binary is static
# (no CGO), so arm64 images need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
      -o /out/acar-server . \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/acar-server /acar-server
# Owned by the image's non-root user so a fresh named volume is writable.
COPY --from=build --chown=nonroot:nonroot --chmod=700 /out/data /data
USER nonroot:nonroot
ENV ACAR_DATA_DIR=/data ACAR_LISTEN=:8080
VOLUME /data
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=10s --start-period=10s --retries=3 \
  CMD ["/acar-server", "healthcheck"]
ENTRYPOINT ["/acar-server"]
