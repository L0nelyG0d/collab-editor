# One image for the whole app: the Go server serving the built frontend.
#
#   docker build -t collab-editor .
#   docker run -p 8080:8080 -e DATABASE_URL=... -e JWT_SECRET=... collab-editor
#
# No secret is baked in: DATABASE_URL and JWT_SECRET come from the
# environment at run time (see docker-compose.yml and .dockerignore).

# --- frontend: npm ci, then the Vite build, plus .gz copies for the server ---
# Build stages run on the build machine's platform; only the runtime image
# is TARGETPLATFORM (EKS nodes are linux/amd64, a Mac builds on arm64).
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY frontend/ ./
RUN npm run build \
 && find dist -type f \( -name '*.js' -o -name '*.css' -o -name '*.html' -o -name '*.svg' -o -name '*.json' \) \
      -exec gzip -9 -k {} \;

# --- backend: a static binary ---
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS api
ARG TARGETOS TARGETARCH
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/server .

# --- runtime: no shell, no package manager, non-root ---
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=api /out/server /app/server
COPY --from=web /src/frontend/dist /app/web
ENV PORT=8080 STATIC_DIR=/app/web
EXPOSE 8080
USER nonroot:nonroot
HEALTHCHECK --interval=10s --timeout=5s --start-period=10s --retries=3 CMD ["/app/server", "healthcheck"]
ENTRYPOINT ["/app/server"]
