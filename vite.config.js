import { defineConfig } from 'vite';
import tailwindcss from '@tailwindcss/vite';

// index.html lives at the repo root (Vite's `root`).
// Everything inside ./public/ is copied verbatim into ./static/ at build time
// (fonts, fontawesome.css, favicon). JS/CSS from index.html entries are
// bundled, content-hashed, and written to ./static/assets/.
//
// `emptyOutDir` is intentionally false: ./static/ also holds runtime state
// (uploaded series posters under static/img/, the bbolt DB, etc.) that must
// never be wiped by a build. Stale hashed assets are swept by the clean-dist
// prebuild script (scripts/clean-dist.mjs).
export default defineConfig({
    root: '.',
    publicDir: 'public',
    build: {
        outDir: 'static',
        assetsDir: 'assets',
        emptyOutDir: false,
        sourcemap: true,
    },
    plugins: [tailwindcss()],
    // Vite dev server with HMR. API/auth routes are proxied to the Go backend
    // running on :8083 (see `make run`).
    server: {
        proxy: {
            '/api': 'http://localhost:8083',
            '/login': 'http://localhost:8083',
            '/register': 'http://localhost:8083',
        },
    },
});
