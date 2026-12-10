# Fake authorizer image for the e2e tests. Build it from the repository root:
#   docker build -f test/e2e/authorizer/Dockerfile -t cost-e2e/authorizer:dev .
FROM --platform=$BUILDPLATFORM golang:1.27 AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w" \
      -o /out/authorizer ./test/e2e/authorizer

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /out/authorizer /authorizer
USER 65532:65532
ENTRYPOINT ["/authorizer"]
