# The build stage always runs on the host's architecture and cross-compiles,
# so multi-arch images need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
# Dependencies first, so source edits do not invalidate this layer.
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -mod=readonly -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/ravenbin ./cmd/ravenbin \
 && mkdir /out/data

FROM scratch
LABEL org.opencontainers.image.title="ravenbin" \
      org.opencontainers.image.description="Single-binary pastebin and diagnostic log server" \
      org.opencontainers.image.source="https://github.com/ravensrc/ravenbin" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/ravenbin /ravenbin
COPY --from=build --chown=65532:65532 /out/data /data
COPY LICENSE /LICENSE
ENV DATA_DIR=/data
USER 65532:65532
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/ravenbin", "-healthcheck"]
ENTRYPOINT ["/ravenbin"]
