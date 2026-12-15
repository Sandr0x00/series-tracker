import js from '@eslint/js';
import globals from 'globals';

// Flat config (ESLint 9+). Replaces the old .eslintrc.json + .eslintignore.
export default [
    {
        ignores: [
            'node_modules/**',
            'dist/**',
            // Vite build output
            'static/**',
            // Verbatim-copied vendor assets
            'public/**',
            // Runtime state (not source)
            'data/**',
        ],
    },
    js.configs.recommended,
    {
        languageOptions: {
            sourceType: 'module',
            ecmaVersion: 2022,
            globals: {
                ...globals.browser,
            },
        },
        rules: {
            'no-compare-neg-zero': 'error',
            'no-alert': 'error',
            eqeqeq: ['error', 'always', { null: 'ignore' }],
            'no-var': 'error',
            'no-trailing-spaces': 'error',
            quotes: ['error', 'single', { avoidEscape: true }],
            'brace-style': ['error', '1tbs'],
            semi: ['warn', 'always'],
        },
    },
];
