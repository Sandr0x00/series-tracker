import { getCookie } from './cookies.js';

export const KINDS = ['series', 'manga'];
export const KIND_LABEL = { series: 'Series', manga: 'Manga' };

export function currentKind() {
    const kind = getCookie('kind');
    return KINDS.includes(kind) ? kind : 'series';
}

export function idKey(kind) {
    return kind === 'manga' ? 'AniListID' : 'ImdbID';
}

export function imgPath(kind, id) {
    return kind === 'manga' ? `img/manga/${id}.jpg` : `img/${id}.jpg`;
}

// api sends a JSON request and resolves with the parsed body. It rejects with
// a message string: the server's {Err} text if there is one.
export async function api(method, url, body) {
    const opts = { method };
    if (body !== undefined) {
        opts.headers = { 'Content-Type': 'application/json' };
        opts.body = JSON.stringify(body);
    }
    const response = await fetch(url, opts);
    const text = await response.text();
    let data;
    try {
        data = text ? JSON.parse(text) : null;
    } catch {
        data = null;
    }
    if (response.status === 401) {
        throw 'Your session expired, please log in again.';
    }
    if (!response.ok) {
        throw (data && data.Err) || `Request failed (HTTP ${response.status}).`;
    }
    return data;
}

export function showError(err) {
    if (err) {
        document.querySelector('dialog-error').show(String(err));
    }
}

export function isDeepEqual(object1, object2) {
    const objKeys1 = Object.keys(object1);
    const objKeys2 = Object.keys(object2);

    if (objKeys1.length !== objKeys2.length) return false;

    for (let key of objKeys1) {
        const value1 = object1[key];
        const value2 = object2[key];

        const isObjects = isObject(value1) && isObject(value2);

        if ((isObjects && !isDeepEqual(value1, value2)) ||
            (!isObjects && value1 !== value2)
        ) {
            return false;
        }
    }
    return true;
}

function isObject(object) {
    return object != null && typeof object === 'object';
}
