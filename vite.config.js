import { defineConfig } from 'vite';
import tailwindcss from '@tailwindcss/vite';

// index.html lives at the repo root (Vite's `root`).
// Everything inside ./public/ is copied verbatim into ./static/ at build time
// (fonts, fontawesome.css, favicon). JS/CSS from index.html entries are
// bundled, content-hashed, and written to ./static/assets/.
//
// Runtime state (bbolt DB at ./series.db, uploaded series posters under
// ./data/img/) lives outside static/, so Vite owns static/ completely and
// safely wipes stale hashed assets on each build.
export default defineConfig({
    root: '.',
    publicDir: 'public',
    build: {
        outDir: 'static',
        assetsDir: 'assets',
        emptyOutDir: true,
        sourcemap: true,
    },
    plugins: [tailwindcss()],
    // Vite dev server with HMR. API/auth routes are proxied to the Go backend
    // running on :8083 (see `make run`).
    server: {
        proxy: {
            '/api': 'http://localhost:8083',
            '/login': 'http://localhost:8083',
            '/logout': 'http://localhost:8083',
            '/register': 'http://localhost:8083',
            // Series posters live in data/img/ on the Go side; let it serve them.
            '/img': 'http://localhost:8083',
        },
    },
});
