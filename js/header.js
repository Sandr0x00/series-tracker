/* global seriesComp */

import {html} from 'lit';
import {BaseComp} from './base.js';
import { getCookie, setCookie } from './cookies.js';
import { KINDS, KIND_LABEL, currentKind } from './utils.js';

export class HeaderComp extends BaseComp {

    static get properties() {
        return {
            reload: Number,
            autoload: Number,
            enabled: Boolean,
            search: String,
            filter: Boolean,
            kind: String
        };
    }
    constructor() {
        super();
        this.reload = 0;
        this.startAutoload();
        this.search = null;
        this.filter = getCookie('filter') === 'true';
        this.kind = currentKind();
    }

    setKind(kind) {
        this.kind = kind;
        setCookie('kind', kind);
        seriesComp.setKind(kind);
    }

    disable() {
        this.enabled = false;
    }

    enable() {
        this.enabled = true;
    }

    startAutoload() {
        // better stop the intervall before starting it, just to be safe
        this.stopAutoload();
        this.autoload = setInterval(() => {
            if (this.reload === 100) {
                this.reload = 0;
                seriesComp.loadStuff();
            }
            this.reload += 1;
        }, 60000 / 10);
    }

    stopAutoload() {
        if (this.autoload !== 0) {
            clearInterval(this.autoload);
        }
    }

    searchEvent(e) {
        this.search = e.target.value;
        seriesComp.dataFilter = [this.filter, this.search];
    }

    clearSearch() {
        this.search = '';
        seriesComp.dataFilter = [this.filter, this.search];
        this.querySelector('#search')?.focus();
    }

    doFilter() {
        this.filter = !this.filter;
        seriesComp.dataFilter = [this.filter, this.search];
    }

    render() {
        return html`
<nav id="nav" class="navbar grid grid-flow-col grid-cols-12 fixed-top ${this.enabled ? '' : 'disabled'}">
  <div class="col-span-2 sm:col-span-1">
    <button id="plus" class="nav-icon" type="button" title="Add" @click=${() => document.querySelector('dialog-edit').showAdd(this.kind)}><i class="fas fa-2x fa-plus-circle"></i></button>
  </div>
  <div class="col-span-2 sm:col-span-1">
    <div class="kind-switch" role="group" aria-label="List">
      ${KINDS.map(k => html`<button type="button" class="${k === this.kind ? 'active' : ''}" aria-pressed="${k === this.kind}" @click=${() => this.setKind(k)}>${KIND_LABEL[k]}</button>`)}
    </div>
  </div>
  <div class="">
    <a id="filter" type="button" @click=${this.doFilter}>Show all <i class="far ${this.filter ? 'fa-square' : 'fa-check-square'}"></i></a>
  </div>
  <div class="col-span-4 sm:col-span-7 search-wrap">
    <input id="search" name="search" type="text" placeholder="Search" autocomplete="off" @input=${this.searchEvent} .value=${this.search ?? ''}>
    ${this.search ? html`<button id="clearSearch" type="button" title="Clear search" aria-label="Clear search" @click=${this.clearSearch}><i class="fas fa-times"></i></button>` : ''}
  </div>
  <div class="flex justify-center">
    <svg id="refresh" class="radial-progress" viewBox="0 0 44 44" @click=${() => seriesComp.loadStuff()}>
      <path id="refresh_bg"
        d="M22 2.0845
        a 15.9155 15.9155 0 0 1 0 31.831
        a 15.9155 15.9155 0 0 1 0 -31.831"
        fill="none"
        stroke="#444";
        stroke-width="3";/>
      <path id="refresh_fg"
        d="M22 2.0845
        a 15.9155 15.9155 0 0 1 0 31.831
        a 15.9155 15.9155 0 0 1 0 -31.831"
        fill="none"
        stroke="#ddd";
        stroke-width="3";
        stroke-dasharray="${this.reload}, 100";/>
    </svg>
  </div>
  <div class="col-span-2 sm:col-span-1 justify-end">
    <button id="info" class="nav-icon" type="button" title="Info" @click=${() => document.querySelector('dialog-info').show()}><i class="fas fa-2x fa-info-circle"></i></button>
  </div>
</nav>`;
    }

}

customElements.define('header-comp', HeaderComp);