/* global seriesComp, headerComp, dialogEdit, loadingDialog */

import {html} from 'lit';
import { DialogComp } from './dialog.js';
import { KINDS, KIND_LABEL, api, idKey, showError } from './utils.js';

const STATUS_PATTERN = {
    series: '^(S[0-9]{2}E[0-9]{2}|E[0-9]{5})$',
    manga: '^C[0-9]{5}$'
};
const STATUS_PLACEHOLDER = {
    series: 'Next episode (S01E01 or E00001)',
    manga: 'Next chapter (C00001)'
};
const STATES = ['active', 'finished', 'dropped'];
const SEARCH_DEBOUNCE_MS = 300;

// Next episode/chapter, keeping the zero padding: S01E09 → S01E10, C00009 → C00010.
function nextUnit(kind, status) {
    if (kind === 'manga') {
        const n = status ? parseInt(status.slice(1), 10) : 0;
        return 'C' + String(n + 1).padStart(5, '0');
    }
    if (!status) {
        return 'S01E01';
    }
    const i = status.lastIndexOf('E');
    const n = status.slice(i + 1);
    return status.slice(0, i + 1) + String(parseInt(n, 10) + 1).padStart(n.length, '0');
}

function nextSeason(status) {
    const season = status ? parseInt(status.slice(1, 3), 10) : 0;
    return 'S' + String(season + 1).padStart(2, '0') + 'E01';
}

export class DialogEditComp extends DialogComp {

    static get properties() {
        return {
            mode: String, // 'add' | 'edit'
            kind: String,
            query: String,
            hits: Array,
            searching: Boolean,
            searched: Boolean,
            remoteError: String,
            selected: Object,
            entryId: String,
            title: String,
            year: Number,
            status: String,
            state: String,
            image: String, // data URL of a newly dropped cover
            coverUrl: String,
            coverBroken: Boolean,
            confirmDelete: Boolean
        };
    }

    constructor() {
        super();
        this.searchSeq = 0;
        this.reset('series');
    }

    reset(kind) {
        clearTimeout(this.searchTimer);
        // Drops responses of searches still in flight.
        this.searchSeq++;
        this.kind = kind;
        this.query = '';
        this.hits = [];
        this.searching = false;
        this.searched = false;
        this.remoteError = '';
        this.selected = null;
        this.entryId = null;
        this.title = '';
        this.year = 0;
        this.status = '';
        this.state = 'active';
        this.image = null;
        this.coverUrl = null;
        this.coverBroken = false;
        this.confirmDelete = false;
    }

    open() {
        super.show();
        if (!dialogEdit.open) {
            dialogEdit.showModal();
        }
    }

    showAdd(kind) {
        this.reset(kind);
        this.mode = 'add';
        this.open();
        this.updateComplete.then(() => document.getElementById('title-search')?.focus());
    }

    showEdit(kind, entry) {
        this.reset(kind);
        this.mode = 'edit';
        this.entryId = entry.id;
        this.title = entry.title;
        this.status = entry.status || '';
        this.state = entry.state;
        this.coverUrl = entry.img;
        this.open();
    }

    close() {
        super.close();
        clearTimeout(this.searchTimer);
        dialogEdit.close();
    }

    // ---------- search ----------

    setKind(kind) {
        if (kind === this.kind) {
            return;
        }
        const query = this.query;
        this.reset(kind);
        this.mode = 'add';
        this.query = query;
        this.scheduleSearch();
    }

    onSearchInput(e) {
        this.query = e.target.value;
        this.scheduleSearch();
    }

    scheduleSearch() {
        clearTimeout(this.searchTimer);
        const q = this.query.trim();
        if (q.length < 2) {
            this.searchSeq++;
            this.hits = [];
            this.searching = false;
            this.searched = false;
            this.remoteError = '';
            return;
        }
        this.searchTimer = setTimeout(() => this.runSearch(q), SEARCH_DEBOUNCE_MS);
    }

    runSearch(q) {
        const seq = ++this.searchSeq;
        this.searching = true;
        api('GET', `api/search?kind=${this.kind}&q=${encodeURIComponent(q)}`).then(res => {
            if (seq !== this.searchSeq) {
                return;
            }
            this.hits = res.hits || [];
            this.remoteError = res.remoteError || '';
        }).catch(err => {
            if (seq !== this.searchSeq) {
                return;
            }
            this.hits = [];
            this.remoteError = String(err);
        }).finally(() => {
            if (seq === this.searchSeq) {
                this.searching = false;
                this.searched = true;
            }
        });
    }

    choose(hit) {
        if (hit.following) {
            this.openExisting(hit);
            return;
        }
        this.selected = hit;
        this.entryId = hit.externalId;
        this.title = hit.title;
        this.year = hit.year || 0;
        this.coverUrl = hit.coverUrl || null;
        this.coverBroken = false;
        this.updateComplete.then(() => document.getElementById('status')?.focus());
    }

    // A title the user already follows opens its existing entry instead.
    openExisting(hit) {
        const kind = this.kind;
        const shown = kind === seriesComp.kind ? seriesComp.data.find(s => s.id === hit.externalId) : null;
        const entry = shown
            ? Promise.resolve(shown)
            : api('GET', `api/${kind}`).then(list => {
                const item = list.find(i => i[idKey(kind)] === hit.externalId);
                return item ? seriesComp.map(kind, item) : null;
            });
        entry.then(e => {
            if (e) {
                this.showEdit(kind, e);
            } else {
                showError(`${hit.title} is no longer in your list.`);
            }
        }).catch(err => {
            this.close();
            showError(err);
        });
    }

    // ---------- save / delete ----------

    statusValid() {
        return !this.status || new RegExp(STATUS_PATTERN[this.kind]).test(this.status);
    }

    canSave() {
        return (this.mode === 'edit' || this.selected) && this.statusValid();
    }

    save() {
        if (!this.canSave()) {
            return;
        }
        const kind = this.kind;
        const id = this.entryId;
        const newCover = this.image;
        const body = { [idKey(kind)]: id, Status: this.status || null, State: this.state };

        loadingDialog.showModal();
        // The cover goes up after the save, so it can't race the server's own cover download.
        api('POST', `api/${kind}`, body)
            .then(list => this.uploadCover(kind, id, newCover).then(() => list))
            .then(list => {
                loadingDialog.close();
                this.close();
                if (kind === seriesComp.kind) {
                    seriesComp.setItems(list);
                } else {
                    headerComp.setKind(kind);
                }
                if (newCover) {
                    seriesComp.coverChanged(id);
                }
            }).catch(err => {
                loadingDialog.close();
                this.close();
                showError(err);
            });
    }

    uploadCover(kind, id, dataUrl) {
        if (!dataUrl) {
            return Promise.resolve();
        }
        const formData = new FormData();
        formData.append('kind', kind);
        formData.append('id', id);
        formData.append('file', dataUrl);
        return fetch('api/image', { method: 'post', body: formData }).then(response => {
            if (!response.ok) {
                return response.json().then(data => Promise.reject(data.Err || 'Cover upload failed.'));
            }
        });
    }

    remove() {
        const kind = this.kind;
        const id = this.entryId;
        loadingDialog.showModal();
        api('DELETE', `api/${kind}/${encodeURIComponent(id)}`).then(() => {
            loadingDialog.close();
            this.close();
            if (kind === seriesComp.kind) {
                seriesComp.removeEntry(id);
            }
        }).catch(err => {
            loadingDialog.close();
            this.close();
            showError(err);
        });
    }

    // ---------- cover drop ----------

    handleDragOver(evt) {
        evt.stopPropagation();
        evt.preventDefault();
        evt.dataTransfer.dropEffect = 'copy';
    }

    handleFileSelect(evt) {
        evt.stopPropagation();
        evt.preventDefault();
        const file = [...evt.dataTransfer.files].find(f => f.type.match('image.*'));
        if (!file) {
            return;
        }
        const reader = new FileReader();
        reader.onload = () => {
            this.image = reader.result;
        };
        reader.readAsDataURL(file);
    }

    // ---------- rendering ----------

    onKeyup(e, onEnter) {
        if (e.key === 'Enter' && onEnter) {
            onEnter();
        } else if (e.key === 'Escape') {
            this.close();
        }
    }

    render() {
        const choosing = this.mode === 'add' && !this.selected;
        return html`
<div class="col-span-5 flex items-center gap-2">
${this.mode === 'add'
    ? html`<div class="kind-switch" role="group" aria-label="Kind">
        ${KINDS.map(k => html`<button type="button" class="${k === this.kind ? 'active' : ''}" aria-pressed="${k === this.kind}" ?disabled=${!!this.selected} @click=${() => this.setKind(k)}>${KIND_LABEL[k]}</button>`)}
      </div>`
    : html`<span class="notice">${KIND_LABEL[this.kind]}</span>`}
</div>
<div class="">
    <button id="close" type="button" title="Close" @click=${this.close}>
        <i class="fas fa-times fa-2x"></i>
    </button>
</div>
${choosing ? this.renderSearch() : this.renderEntry()}`;
    }

    renderSearch() {
        const q = this.query.trim();
        let notice = '';
        if (this.searching) {
            notice = 'Searching…';
        } else if (this.remoteError) {
            notice = this.hits.length ? 'Online search unavailable, showing local matches only.' : `Online search unavailable: ${this.remoteError}`;
        } else if (this.searched && q.length >= 2 && this.hits.length === 0) {
            notice = 'No matches.';
        }
        return html`
<div class="col-span-6">
    <input id="title-search" type="text" placeholder="Search ${KIND_LABEL[this.kind].toLowerCase()} by title" autocomplete="off"
        .value=${this.query} @input=${this.onSearchInput} @keyup=${e => this.onKeyup(e, this.hits.length === 1 ? () => this.choose(this.hits[0]) : null)}>
</div>
${notice ? html`<div class="col-span-6 notice">${notice}</div>` : ''}
<div class="col-span-6 search-results">
${this.hits.map(h => html`
    <button type="button" class="hit" @click=${() => this.choose(h)}>
        ${h.coverUrl
        ? html`<img src="${h.coverUrl}" alt="" loading="lazy" @error=${e => {
            e.target.style.visibility = 'hidden';
        }}>`
        : html`<span class="noimg"></span>`}
        <span class="hit-title">${h.title}</span>
        <span class="hit-year">${h.year || ''}</span>
        ${h.following
        ? html`<span class="badge">following</span>`
        : h.source === 'local' ? html`<span class="badge">known</span>` : ''}
    </button>`)}
</div>`;
    }

    renderCover() {
        const src = this.image || (this.coverBroken ? null : this.coverUrl);
        return src
            ? html`<img id="pic" src="${src}" alt="" title="Drop an image to replace the cover"
                @error=${() => {
                    this.coverBroken = true;
                }}
                @dragover=${this.handleDragOver} @drop=${this.handleFileSelect}/>`
            : html`<div id="drop_zone" @dragover=${this.handleDragOver} @drop=${this.handleFileSelect}>Drop a cover image</div>`;
    }

    renderEntry() {
        const kind = this.kind;
        const isS = /^S[0-9]{2}E[0-9]{2}$/.test(this.status);
        return html`
<div class="col-start-2 col-span-4 flex justify-center">${this.renderCover()}</div>
<div class="col-span-6 entry-title">
    ${this.title}${this.year ? html` <span class="notice">(${this.year})</span>` : ''}
</div>
${this.mode === 'add'
    ? html`<div class="col-span-6"><a type="button" @click=${() => {
        this.selected = null;
        this.image = null;
    }}>← Choose another title</a></div>`
    : ''}

<form id="form" class="grid grid-cols-6 col-span-6 gap-2" action="javascript:void(0);">
    <div class="">
    ${kind === 'series'
        ? html`<button id="SUP" type="button" title="Next season" @click=${() => {
            this.status = nextSeason(this.status);
        }} ?disabled=${this.status && !isS}>
            <i class="fas fa-plus fa-2x"></i>
        </button>`
        : ''}
    </div>
    <div class="col-span-4">
        <input id="status" name="status" type="text" pattern="${STATUS_PATTERN[kind]}" placeholder="${STATUS_PLACEHOLDER[kind]}" autocomplete="off"
            .value=${this.status} @input=${e => {
            this.status = e.target.value.trim();
        }} @keyup=${e => this.onKeyup(e, () => this.save())}>
    </div>
    <div class="">
        <button id="EUP" type="button" title="${kind === 'manga' ? 'Next chapter' : 'Next episode'}" @click=${() => {
            this.status = nextUnit(kind, this.status);
        }} ?disabled=${!this.statusValid()}>
            <i class="fas fa-plus fa-2x"></i>
        </button>
    </div>

    <div class="col-span-6 flex justify-center">
        <div class="state-switch" role="group" aria-label="State">
        ${STATES.map(s => html`<button type="button" class="${s === this.state ? 'active' : ''}" aria-pressed="${s === this.state}" @click=${() => {
            this.state = s;
        }}>${s}</button>`)}
        </div>
    </div>

    <div class="col-start-2 col-span-4">
        <button id="submit" type="button" title="Save" @click=${this.save} ?disabled=${!this.canSave()}>
            <i class="fas fa-check fa-2x"></i>
        </button>
    </div>
</form>
${this.mode === 'edit' ? this.renderDelete() : ''}`;
    }

    renderDelete() {
        return html`
<div class="col-span-6 delete-zone">
${this.confirmDelete
    ? html`<span>Remove ${this.title} from your list?</span>
        <button type="button" class="danger" @click=${this.remove}>Remove</button>
        <button type="button" @click=${() => {
            this.confirmDelete = false;
        }}>Cancel</button>`
    : html`<button type="button" class="danger" @click=${() => {
        this.confirmDelete = true;
    }}><i class="fas fa-trash-alt"></i> Remove from list</button>`}
</div>`;
    }
}

customElements.define('dialog-edit', DialogEditComp);

// Close on backdrop click. Clicks on the <dialog>'s ::backdrop fire an event
// whose `target` is the dialog element itself; clicks on anything inside
// bubble up with target=<child>, so this only catches the backdrop case.
document.getElementById('dialogEdit').addEventListener('click', (e) => {
    if (e.target === e.currentTarget) {
        document.querySelector('dialog-edit').close();
    }
});

// Escape closes a native <dialog> directly; go through close() so the header is re-enabled.
document.getElementById('dialogEdit').addEventListener('cancel', (e) => {
    e.preventDefault();
    document.querySelector('dialog-edit').close();
});
