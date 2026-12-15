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
      -ldflags "-s -w -X github.com/1450digital/portal/internal/version.Version=${VERSION}" \
      -o /portal ./cmd/portal
# A new volume takes its owner from the image's directory: make it nonroot's.
RUN mkdir /data /backups && chown 65532:65532 /data /backups

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /portal /portal
COPY --from=build --chown=65532:65532 /data /data
COPY --from=build --chown=65532:65532 /backups /backups
# The relay holds ciphertext and public keys only; still, back it up. It
# copies its database to /backups every 6 hours and keeps the last 28 (a
# week); copy them off the host too.
VOLUME /data /backups
EXPOSE 8740
USER nonroot:nonroot
ENTRYPOINT ["/portal", "relay", "--addr", ":8740", "--data", "/data", "--backup-dir", "/backups"]
