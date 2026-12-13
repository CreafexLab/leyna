# Example: a distroless Node.js app that reads its Leyna bundle at start.
# The image contains no secrets and no shell. At runtime, mount the host's
# /run/leyna/<binding> read-only at /run/secrets and add the binding's reader
# group (see docs/coolify.md).
#
# Build the leyna binary for the target platform first, e.g.
#   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o leyna ./cmd/leyna
# or download a release binary and verify it against SHA256SUMS.
FROM scratch AS leyna
COPY leyna /leyna

FROM node:22-bookworm-slim AS build
WORKDIR /app
COPY package*.json ./
RUN npm ci --omit=dev
COPY . .

FROM gcr.io/distroless/nodejs22-debian12:nonroot
WORKDIR /app
COPY --from=build /app /app
COPY --from=leyna /leyna /usr/local/bin/leyna
# exec-file reads the bundle, validates it (size, names, required values,
# reserved names), merges it into the environment and execs the command
# directly — no shell, no network. It exits 78 if the bundle is missing or
# invalid, so the container fails closed and the restart policy retries.
ENTRYPOINT ["/usr/local/bin/leyna", "exec-file", "/run/secrets/bundle.json", \
            "--required", "DATABASE_URL", "--required", "STRIPE_SECRET_KEY", "--"]
CMD ["/nodejs/bin/node", "server.js"]
