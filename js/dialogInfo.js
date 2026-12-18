/* global dialogInfo */

import { html } from 'lit';
import { DialogComp } from './dialog.js';

export class DialogInfoComp extends DialogComp {

    static get properties() {
        return {
        };
    }

    constructor() {
        super();
    }

    show() {
        super.show();
        dialogInfo.showModal();
    }

    close() {
        super.close();
        dialogInfo.close();
    }

    render() {
        return html`
<div class="text-end">
    <button id="close" class="rounded btn-link" type="button" @click=${this.close}>
    <i class="fas fa-times fa-2x"></i>
    </button>
</div>
<div class="text-start">
    Made with <i class="fas fa-heart"></i> using:<br>
    <a target="_blank" href="https://fontawesome.com/">FontAwesome <i class="fas fa-external-link-alt"></i></a>,
    <a target="_blank" href="https://getbootstrap.com/">Bootstrap <i class="fas fa-external-link-alt"></i></a>,
    <a target="_blank" href="https://lit.dev/">Lit <i class="fas fa-external-link-alt"></i></a><br>
    Series data from <a target="_blank" href="https://www.omdbapi.com/">OMDb <i class="fas fa-external-link-alt"></i></a>,
    manga data from <a target="_blank" href="https://anilist.co/">AniList <i class="fas fa-external-link-alt"></i></a><br>
    <br>
    Download status: <a href="api/series?b64" download="series.txt">series.txt</a>, <a href="api/manga?b64" download="manga.txt">manga.txt</a>
    <br>
    Contribute at <a href="https://github.com/Sandr0x00/SerienTracker">GitHub</a>
    <br><br>
    <button type="button" @click=${this.logout}><i class="fas fa-sign-out-alt"></i> Log out</button>
</div>`;
    }

    logout() {
        fetch('logout', { method: 'post' }).finally(() => window.location.reload());
    }
}

customElements.define('dialog-info', DialogInfoComp);