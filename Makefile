# Load variables from .env (same file docker-compose reads) and pass them
# through to recipes' child processes. `-include` doesn't fail if .env is
# missing. Keep .env entries as plain KEY=value, unquoted.
-include .env
export OMDB COOKIEKEY DEV

.PHONY: test build-js build-go build dev upgrade install rebuild run clean

upgrade:
	ncu -u
	go get -u ./...
	go mod tidy

install:
	npm install

# Vite build: bundles + hashes JS/CSS, writes static/index.html referencing them,
# and copies public/* into static/ verbatim.
build-js:
	npm run build-js

build-go:
	go build -o series -v ./src

build: build-js build-go

# Dev server with HMR on :5173, proxying /api, /login, /register to :8083.
# Run `make run` in another shell for the Go backend.
dev:
	npm run dev

test:
	go test -v ./src

rebuild: build run

run:
	./series

clean:
	rm -rf node_modules static/assets static/index.html
