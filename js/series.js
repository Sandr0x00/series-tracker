/* global loadingDialog */

import {html} from 'lit';
import {BaseComp} from './base.js';
import { getCookie, setCookie } from './cookies.js';
import { currentKind, idKey, imgPath, isDeepEqual, showError } from './utils.js';
import tippy from 'tippy.js';

class Series extends BaseComp {

    static get properties() {
        return {
            kind: String,
            data: Array,
            filteredData: Array,
            dataFilter: Array
        };
    }

    constructor() {
        super();
        loadingDialog.showModal();
        this.kind = currentKind();
        this.raw = [];
        this.data = [];
        this.filteredData = [];
        // [hide everything that isn't active, title search]
        this.dataFilter = [getCookie('filter') === 'true', ''];
        // Cache-busting per id after a cover upload.
        this.versions = {};
        this.tooltips = [];
        this.loadStuff();
    }

    render() {
        return html`${this.filteredData.map(s => this.single(s))}`;
    }

    setKind(kind) {
        if (kind === this.kind) {
            return;
        }
        this.kind = kind;
        this.raw = [];
        this.data = [];
        loadingDialog.showModal();
        this.loadStuff();
    }

    willUpdate(changedProperties) {
        if (changedProperties.has('dataFilter') || changedProperties.has('data')) {
            let entries = this.data;
            if (this.dataFilter[0]) {
                entries = entries.filter(s => s.state === 'active');
            }
            const query = (this.dataFilter[1] || '').toLowerCase();
            if (query) {
                entries = entries.filter(s => s.title.toLowerCase().includes(query));
            }
            this.filteredData = entries;
        }
    }

    updated(changedProperties) {
        if (changedProperties.has('dataFilter')) {
            setCookie('filter', this.dataFilter[0]);
        }
        if (changedProperties.has('filteredData')) {
            this.tooltips.forEach(t => t.destroy());
            this.tooltips = this.filteredData.map(s => tippy(document.getElementById(`card-${s.id}`), {
                placement: 'top',
                arrow: true,
                content: s.title
            }));
        }
    }

    single(s) {
        // The fallback layer only shows through when the cover fails to load.
        return html`
<div class="relative seriesDiv w-full">
  <a class="absolute series display ${s.state === 'active' ? '' : 'grayscale'} ${s.state === 'dropped' ? 'dropped' : ''}" id="card-${s.id}"
     style="background-image: url('${s.img}'), url('img/unknown.jpg')"
     @click=${() => document.querySelector('dialog-edit').showEdit(this.kind, s)}>
    ${s.state === 'dropped' ? html`<span class="badge">dropped</span>` : ''}
    <span class="shadow">${s.status || ''}</span>
  </a>
</div>`;
    }

    map(kind, item) {
        const id = item[idKey(kind)];
        const version = this.versions[id];
        return {
            id,
            title: item.Title,
            status: item.Status,
            state: item.State,
            img: imgPath(kind, id) + (version ? `?v=${version}` : '')
        };
    }

    setItems(items) {
        this.raw = items;
        const data = items.map(i => this.map(this.kind, i));
        if (!isDeepEqual(this.data, data)) {
            // only update if the data is really different, otherwise all covers reload
            this.data = data;
        }
    }

    removeEntry(id) {
        this.setItems(this.raw.filter(i => i[idKey(this.kind)] !== id));
    }

    coverChanged(id) {
        this.versions[id] = Date.now();
        this.setItems(this.raw);
    }

    loadStuff() {
        const kind = this.kind;
        fetch(`api/${kind}`).then(response => {
            if (response.status === 401) {
                document.querySelector('dialog-login').show();
                return Promise.reject(null);
            }
            if (!response.ok) {
                return Promise.reject(`Loading failed (HTTP ${response.status}).`);
            }
            return response.json();
        }).then(items => {
            // The user switched kinds while this was in flight.
            if (kind !== this.kind) {
                return;
            }
            loadingDialog.close();
            this.setItems(items);
        }).catch(err => {
            loadingDialog.close();
            showError(err);
        });
    }
}

customElements.define('series-comp', Series);
