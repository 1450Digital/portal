# Portal relay: one static binary on distroless, as a non-root user.
# Build from the repository root:
#   docker build -f deploy/relay/Dockerfile -t portal-relay .
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/mohamed-aalabou/portal/internal/version.Version=${VERSION}" \
      -o /portal ./cmd/portal
# A new volume takes its owner from the image's directory: make it nonroot's.
RUN mkdir /data && chown 65532:65532 /data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /portal /portal
COPY --from=build --chown=65532:65532 /data /data
# The relay holds ciphertext and public keys only; still, back this up.
VOLUME /data
EXPOSE 8740
USER nonroot:nonroot
ENTRYPOINT ["/portal", "relay", "--addr", ":8740", "--data", "/data"]
