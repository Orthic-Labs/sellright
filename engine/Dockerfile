# syntax=docker/dockerfile:1
# The API image of the Go engine. Build context: the repository root. It serves the same port, volumes, user and commands
# as packages/api/Dockerfile, so deploy/compose.yaml runs either one; see engine/README.md.
# Node is in the runtime image for two things only: the image codec (sharp) and the files under /app/dist, which replace
# themselves with the engine.

FROM golang:1.27.0-bookworm AS build
WORKDIR /src
COPY engine/go.mod engine/go.sum ./
RUN go mod download
COPY engine/cmd cmd
COPY engine/internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/sellright-engine ./cmd/sellright-engine

FROM node:26.15.0-bookworm-slim AS codec
WORKDIR /codec
# The version packages/api uses (pnpm-lock.yaml): both engines must store the same bytes.
RUN npm init --yes >/dev/null && npm install --omit=dev --save-exact sharp@0.35.5

FROM node:26.15.0-bookworm-slim AS runtime

ENV NODE_ENV=production
ENV PORT=3300
ENV SELLRIGHT_MIGRATIONS_DIR=/app/drizzle
ENV IMAGE_CODEC="node /app/image-codec.mjs /app/codec/package.json"
WORKDIR /app

COPY --from=build /out/sellright-engine /usr/local/bin/sellright-engine
COPY --from=codec --chown=node:node /codec ./codec
COPY --chown=node:node engine/scripts/image-codec.mjs ./image-codec.mjs
COPY --chown=node:node packages/api/drizzle ./drizzle
# What tells sellright.sh which engine a container holds.
COPY --chown=node:node engine/appliance/ENGINE ./ENGINE
COPY --chown=node:node engine/appliance/run.js ./run.js
RUN mkdir -p dist/scripts \
 && cp run.js dist/index.js \
 && for name in migrate bootstrap setup-link seed-admin agent-token maintenance-cli gen-signing-key totp-secrets functional-check; do \
      cp run.js "dist/scripts/$name.js"; \
    done \
 && rm run.js

RUN mkdir -p /app/var/assets /app/var/downloads /app/var/state /app/var/catalog \
 && chown -R node:node /app/var

USER node
EXPOSE 3300

HEALTHCHECK --interval=30s --timeout=4s --start-period=20s --retries=3 \
  CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/${PORT:-3300} && printf 'GET /v1/health HTTP/1.0\\r\\nHost: localhost\\r\\n\\r\\n' >&3 && timeout 3 head -n 1 <&3 | grep -q ' 200 '"]

CMD ["sh", "-c", "node dist/scripts/migrate.js && node dist/scripts/bootstrap.js && exec node dist/index.js"]
