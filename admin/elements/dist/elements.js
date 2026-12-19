// Elementos propios del dashboard (custom elements de Halogen, JS
// plano sin build): la barra de cupo de TokenHarbor y el bloque de
// endpoints con copiar. El Stat de Halogen no tiene barra de
// progreso ni bloque de código, así que estas dos cards las dibuja
// este módulo embebido en el binario (sin CDN). El registro usa el
// import map del panel (@halogenhq/core/registry es externo).
import { registerHalogenElement } from '@halogenhq/core/registry';

const style = document.createElement('style');
style.textContent = `
gollm-tokenharbor, gollm-endpoints { display: block; }
.g-th { display: flex; flex-direction: column; gap: 1rem; }
.g-th-card { display: flex; flex-direction: column; gap: 0.45rem; }
.g-th-head { display: flex; align-items: baseline; justify-content: space-between; gap: 1rem; }
.g-th-label { font-size: 0.875rem; color: var(--muted-foreground); overflow-wrap: anywhere; }
.g-th-value { font-size: 1.5rem; font-weight: 700; line-height: 1.1; white-space: nowrap; }
.g-th-bar { height: 0.625rem; border-radius: 999px; background: var(--muted); overflow: hidden; }
.g-th-fill { height: 100%; border-radius: 999px; transition: width 0.4s ease; }
.g-th-detail { font-size: 0.875rem; color: var(--muted-foreground); }
.g-th-empty { font-size: 0.875rem; color: var(--muted-foreground); }
.g-ep { display: flex; flex-direction: column; gap: 0.9rem; }
.g-ep-note { font-size: 0.875rem; color: var(--muted-foreground); margin: 0; }
.g-ep-label { font-size: 0.875rem; font-weight: 600; margin-bottom: 0.35rem; }
.g-ep-row { display: flex; gap: 0.5rem; align-items: stretch; }
.g-ep-code { flex: 1; min-width: 0; margin: 0; padding: 0.65rem 0.85rem; border-radius: 0.75rem;
  background: var(--inset, var(--muted)); border: 1px solid var(--border);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 0.875rem;
  overflow-x: auto; white-space: nowrap; }
.g-ep-copy { flex: none; display: inline-flex; align-items: center; gap: 0.4rem;
  padding: 0 1rem; border-radius: 999px; border: 1px solid var(--border);
  background: var(--secondary); color: var(--secondary-foreground, var(--foreground));
  font: inherit; font-size: 0.875rem; font-weight: 600; cursor: pointer; }
.g-ep-copy:hover { filter: brightness(1.08); }
.g-ep-copy svg { width: 1rem; height: 1rem; }
`;
document.head.append(style);

const copyIcon = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="14" height="14" x="8" y="8" rx="2" ry="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/></svg>';

async function copyText(text, btn) {
    let ok = false;
    try { await navigator.clipboard.writeText(text); ok = true; }
    catch (e) {
        const ta = document.createElement('textarea');
        ta.value = text;
        document.body.append(ta);
        ta.select();
        try { ok = document.execCommand('copy'); } catch (e2) { /* sin portapapeles */ }
        ta.remove();
    }
    if (ok && btn) {
        const label = btn.querySelector('span');
        const old = label.textContent;
        label.textContent = 'Copiado';
        setTimeout(() => { label.textContent = old; }, 1800);
    }
    return ok;
}

function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
}

// TokenHarborCards: una card por clave con barra de cupo real
// (ancho = % usado, color por nivel), valor corto y detalle.
class TokenHarborCards extends HTMLElement {
    #data = { cards: [] };

    set data(value) {
        this.#data = value || { cards: [] };
        this.#render();
    }

    set widget(value) { /* el panel lo pasa; no se usa */ }

    connectedCallback() { this.#render(); }

    #render() {
        const cards = this.#data.cards || [];
        const wrap = el('div', 'g-th');
        if (cards.length === 0) {
            wrap.append(el('p', 'g-th-empty',
                'Sin claves de TokenHarbor: añade una en Claves API y aquí verás tu cupo gratuito de 7 días.'));
        }
        for (const card of cards) {
            const box = el('div', 'g-th-card');
            const head = el('div', 'g-th-head');
            head.append(el('span', 'g-th-label', card.label));
            const value = el('span', 'g-th-value', card.value);
            if (card.color) value.style.color = card.color;
            head.append(value);
            box.append(head);
            if (typeof card.pct === 'number') {
                const bar = el('div', 'g-th-bar');
                bar.setAttribute('role', 'progressbar');
                bar.setAttribute('aria-valuemin', '0');
                bar.setAttribute('aria-valuemax', '100');
                bar.setAttribute('aria-valuenow', String(card.pct));
                bar.setAttribute('aria-label', 'Cupo free de 7 días usado');
                const fill = el('div', 'g-th-fill');
                fill.style.width = Math.max(0, Math.min(100, card.pct)) + '%';
                if (card.color) fill.style.background = card.color;
                bar.append(fill);
                box.append(bar);
            }
            if (card.detail) box.append(el('div', 'g-th-detail', card.detail));
            wrap.append(box);
        }
        this.replaceChildren(wrap);
    }
}

// EndpointsBlock: bloque de código con las base URL para conectar
// clientes, construidas desde el origen real de la página (nunca
// hardcodeadas: en un VPS sale el dominio) y botón copiar en cada
// una. OpenAI-compatible lleva /v1; Anthropic va sin /v1.
class EndpointsBlock extends HTMLElement {
    connectedCallback() { this.#render(); }

    set data(value) { this.#render(); }

    set widget(value) { /* el panel lo pasa; no se usa */ }

    #row(label, url) {
        const box = el('div');
        box.append(el('div', 'g-ep-label', label));
        const row = el('div', 'g-ep-row');
        const code = el('pre', 'g-ep-code');
        code.append(el('code', '', url));
        const btn = el('button', 'g-ep-copy');
        btn.type = 'button';
        btn.innerHTML = copyIcon;
        btn.append(el('span', '', 'Copiar'));
        btn.addEventListener('click', () => copyText(url, btn));
        row.append(code, btn);
        box.append(row);
        return box;
    }

    #render() {
        if (!this.isConnected) return;
        const origin = window.location.origin;
        const wrap = el('div', 'g-ep');
        wrap.append(el('p', 'g-ep-note',
            'Construidos desde el origen actual de esta página; en un VPS saldrá tu dominio. '
            + 'En tu cliente: Base URL la de abajo, API Key tu clave unificada, Modelo auto.'));
        wrap.append(this.#row('Base URL OpenAI-compatible', origin + '/v1'));
        wrap.append(this.#row('Base URL Anthropic (sin /v1)', origin));
        this.replaceChildren(wrap);
    }
}

customElements.define('gollm-tokenharbor', TokenHarborCards);
customElements.define('gollm-endpoints', EndpointsBlock);

// Las definiciones ya están en este módulo; el loader solo confirma.
registerHalogenElement('TokenHarborCards', 'gollm-tokenharbor', () => Promise.resolve());
registerHalogenElement('EndpointsBlock', 'gollm-endpoints', () => Promise.resolve());
