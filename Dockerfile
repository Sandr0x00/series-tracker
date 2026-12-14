# syntax=docker/dockerfile:1.7

############ Frontend builder (JS + CSS) ############
FROM node:22-alpine AS frontend
WORKDIR /app

# Install npm deps against the lockfile.
COPY package.json package-lock.json* ./
RUN --mount=type=cache,target=/root/.npm npm ci

# Sources the JS/CSS build reads.
COPY rollup.config.js tailwind.config.js ./
COPY css ./css
COPY js ./js
COPY static ./static

# Produce static/index.js (rollup) and static/css/main.css (tailwind).
RUN npm run build-js \
 && npx tailwindcss -i ./css/main.css -o ./static/css/main.css --minify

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
COPY --from=backend  /out/series   /app/series
COPY --from=frontend /app/static   /app/static

# Writable dirs for user uploads and the bbolt DB.
RUN mkdir -p /app/static/img \
 && chown -R series:series /app

USER series
EXPOSE 8083
ENTRYPOINT ["/app/series"]
