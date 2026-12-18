// Heroicons (https://heroicons.com), inlined at build time via Vite's ?raw.
// The SVGs are trusted local files, so unsafeHTML is fine here.

import {html} from 'lit';
import {unsafeHTML} from 'lit/directives/unsafe-html.js';

import xMark from 'heroicons/24/outline/x-mark.svg?raw';
import plus from 'heroicons/24/outline/plus.svg?raw';
import check from 'heroicons/24/outline/check.svg?raw';
import trash from 'heroicons/24/outline/trash.svg?raw';
import externalLink from 'heroicons/24/outline/arrow-top-right-on-square.svg?raw';
import logout from 'heroicons/24/outline/arrow-right-start-on-rectangle.svg?raw';
import plusCircle from 'heroicons/24/solid/plus-circle.svg?raw';
import infoCircle from 'heroicons/24/solid/information-circle.svg?raw';
import heart from 'heroicons/24/solid/heart.svg?raw';

const SVGS = {xMark, plus, check, trash, externalLink, logout, plusCircle, infoCircle, heart};

/**
 * Render an icon. size: '' (1em, inline with text) or 'lg' (2em).
 */
export function icon(name, size = '') {
    const svg = SVGS[name].replace('<svg ', `<svg class="icon${size ? ' icon-' + size : ''}" `);
    return html`${unsafeHTML(svg)}`;
}
