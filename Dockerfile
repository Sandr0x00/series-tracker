# syntax=docker/dockerfile:1.7

############ Frontend builder (JS + CSS) ############
FROM node:26-alpine AS frontend
WORKDIR /app

# pnpm via corepack: respects the "packageManager" field in package.json
# so CI, Docker, and dev machines all converge on the same pnpm version.
RUN corepack enable

# Install deps against the lockfile.
COPY package.json pnpm-lock.yaml* ./
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile

# Sources the Vite build reads.
COPY vite.config.js index.html ./
COPY css ./css
COPY js ./js
COPY public ./public

# Vite: bundle + hash JS/CSS into static/assets/, write static/index.html
# with refs to the hashed filenames, copy public/* into static/ verbatim.
RUN pnpm build-js

############ Backend builder (Go) ############
FROM golang:1.26-alpine AS backend
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY src/ ./src/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -ldflags="-s -w" -trimpath -o /out/series ./src

############ Runtime ############
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -u 10001 series

WORKDIR /app
COPY --from=backend  /out/series            /app/series
COPY --from=frontend /app/static            /app/static
# Ship the default placeholder so a bind-mounted empty data/img/ still has one.
COPY               data/img/unknown.jpg    /app/data/img/unknown.jpg

# bbolt DB (series.db) and user uploads (data/img/) are written at runtime.
RUN chown -R series:series /app

USER series
EXPOSE 8083
ENTRYPOINT ["/app/series"]
