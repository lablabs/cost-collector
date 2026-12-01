# One image ships both binaries: /cost-agent and /cost-collector.
# The Helm chart selects the binary with `command`.
FROM --platform=$BUILDPLATFORM golang:1.27 AS builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown

WORKDIR /workspace
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    for app in cost-agent cost-collector; do \
      CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath \
        -ldflags "-s -w -X github.com/lablabs/cost-collector/internal/version.Version=${VERSION} -X github.com/lablabs/cost-collector/internal/version.Commit=${COMMIT} -X github.com/lablabs/cost-collector/internal/version.Date=${DATE}" \
        -o /out/${app} ./cmd/${app}; \
    done

FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /out/cost-agent /out/cost-collector /
USER 65532:65532
ENTRYPOINT ["/cost-collector"]
CMD ["serve"]
