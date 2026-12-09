# Build context is the repo root. (It was operator/ while this lived inside the
# K8Boss monorepo; the operator is its own Go module, which is what let it be
# split out — ADR-0003 §1.)
# Must satisfy the `go` directive in go.mod. The official golang images set
# GOTOOLCHAIN=local, so a builder older than that directive does NOT silently
# download a newer toolchain — it fails `go mod download` outright. Dependabot
# bumped go.mod 1.23 -> 1.25.0 without touching this line and the image stopped
# building, while a non-fail-fast build matrix let sibling images keep
# publishing, so nothing announced it. Bump both together.
# --platform=$BUILDPLATFORM pins the builder stage to the NATIVE architecture of
# the machine running the build, and it is load-bearing, not decoration.
#
# Without it, a `--platform linux/amd64,linux/arm64` build runs this entire
# stage under QEMU emulation for the non-native target — so `go build` would
# cross-compile to arm64 from an *emulated arm64* builder, which is both
# pointless and pathologically slow: the first publish run sat on this step for
# well over 13 minutes compiling the standard library under emulation.
#
# Pinning the builder native and letting GOARCH below do the cross-compile is
# the whole reason TARGETARCH exists, and is the upstream kubebuilder pattern.
FROM --platform=$BUILDPLATFORM golang:1.26 AS builder
WORKDIR /workspace

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ cmd/
COPY api/ api/
COPY internal/ internal/

# TARGETOS/TARGETARCH are supplied by BuildKit per target platform. They are
# load-bearing for the multi-arch build in .github/workflows/ci.yml: without
# them `go build` targets the BUILDER's architecture, so the arm64 image would
# contain an amd64 binary and fail at exec with a format error that reads like a
# corrupt build rather than a wrong platform.
ARG TARGETOS
ARG TARGETARCH

# CGO off + static: the runtime image has no libc.
#
# No `-a`. It forces a rebuild of every package including the standard library,
# which in a fresh container buys nothing — the build cache starts empty anyway —
# while doubling the work on a two-platform build.
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -o manager ./cmd

# The opt-in gbocplab2 controller uses the same Helm major version as the
# existing release. Verify the official target-architecture archives.
RUN set -eu; \
    case "${TARGETARCH}" in \
      amd64) sha=6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656 ;; \
      arm64) sha=4df87b2eb63600185b960efb3eb16524e4cc50a0165555943639fae4ca462637 ;; \
      *) echo "unsupported Helm architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSLo /tmp/helm.tar.gz "https://get.helm.sh/helm-v4.3.3-linux-${TARGETARCH}.tar.gz"; \
    echo "$sha  /tmp/helm.tar.gz" | sha256sum -c -; \
    tar -xzf /tmp/helm.tar.gz -C /workspace --strip-components=1 "linux-${TARGETARCH}/helm"; \
    rm /tmp/helm.tar.gz

FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/manager .
COPY --from=builder /workspace/helm /usr/local/bin/helm
USER 65532:65532
ENTRYPOINT ["/manager"]
