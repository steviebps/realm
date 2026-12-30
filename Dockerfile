# syntax=docker/dockerfile:1

# realm server image: the Go binary with the web UI embedded, on distroless.
#
#   docker build -t realm .
#   docker run -p 8080:8080 realm server --dev
#   docker run -p 8080:8080 -v ./realm.json:/etc/realm/realm.json:ro realm
#
# To require authentication without setting up sign-in, make a server
# secret and an admin key (realm generate secret, realm generate admin-key),
# refer to them in the config ("auth": {"secret": "${REALM_SECRET}",
# "adminKeyHashes": ["sha256:…"]}), pass the secret in with -e REALM_SECRET,
# and make API keys through the running server:
#
#   REALM_TOKEN=$REALM_ADMIN_KEY realm client keys create --name sdk --access read
#
# The build stages run on the build machine's platform and cross-compile for
# TARGETARCH, so multi-arch builds need no emulation.

FROM --platform=$BUILDPLATFORM node:26-alpine AS ui
WORKDIR /src/http/realm-ui
COPY http/realm-ui/package.json http/realm-ui/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY http/realm-ui/ ./
# the UI's wire types are the TypeScript SDK's (type-only: nothing else of it
# reaches the bundle)
COPY sdk/typescript/src/types.ts /src/sdk/typescript/src/types.ts
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /src/http/realm-ui/dist ./http/realm-ui/dist
# The third-party notices the image ships (scripts/notices), the same for
# every architecture.
RUN --mount=type=cache,target=/root/.cache/go-build \
    go run ./scripts/notices -o THIRD_PARTY_NOTICES.md
# Declared late so the layers above are shared across architectures and versions.
ARG TARGETOS TARGETARCH
ARG VERSION=development
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -tags=ui \
      -ldflags "-s -w -X github.com/steviebps/realm/cmd.Version=${VERSION}" \
      -o /out/realm .

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.title="realm" \
      org.opencontainers.image.description="Feature flags and configuration with targeting, progressive rollout, and real-time sync" \
      org.opencontainers.image.source="https://github.com/steviebps/realm" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/realm /usr/local/bin/realm
COPY --from=build /src/LICENSE.txt /src/THIRD_PARTY_NOTICES.md /usr/share/doc/realm/
# Writable data directory for the file and boltdb backends; WORKDIR creates it
# owned by the image's nonroot user.
USER nonroot:nonroot
WORKDIR /var/lib/realm
VOLUME /var/lib/realm
EXPOSE 8080
# Asks the server for /healthz, at the port in the config file that $REALM_CONFIG
# or the default location names: it does not see the server's own flags, such
# as --config and --port.
HEALTHCHECK --interval=30s --timeout=10s --start-period=30s CMD ["/usr/local/bin/realm", "health"]
ENTRYPOINT ["/usr/local/bin/realm"]
# Reads /etc/realm/realm.json, one of realm's default config locations.
CMD ["server"]
