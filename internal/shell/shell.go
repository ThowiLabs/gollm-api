// Package shell es el diseño único de las páginas propias:
// Material Studio LITERAL (material-ui-kit__4.html del dueño).
// Tokens, sidebar de 252px, topbar de 72px, botones pill,
// controles, chips, badges, tablas, diálogos, switch, progreso
// y tema claro/oscuro salen del kit tal cual; lo que el kit no
// tiene (cards de providers, barras de uso, pager, modal de
// clave, buscador) se adapta con sus tokens y patrones, para
// que el diseño sea uno solo y persistente en todas las vistas.
// Iconos Lucide embebidos como SVG inline (internal/icons);
// sin CDN.
package shell

import (
	"html"
	"strings"

	"go.laravel.com/web"

	"app/internal/icons"
)

// Item is one sidebar entry. Key identifies the active page and
// Section groups entries under a nav-label, como en el kit.
type Item struct {
	Key, Label, URL, Icon, Section string
}

// Items: mismas entradas y orden en todas las páginas (§43),
// agrupadas en secciones del kit (General/Proveedores/
// Enrutamiento/Sistema).
var Items = []Item{
	{"panel", "Panel", "/panel", "layout-dashboard", "General"},
	{"playground", "Playground", "/playground", "messages-square", "General"},
	{"api-keys", "Claves API", "/claves-api", "key-round", "Proveedores"},
	{"models", "Modelos", "/modelos", "sparkles", "Proveedores"},
	{"profiles", "Perfiles", "/perfiles", "users", "Enrutamiento"},
	{"fallback", "Orden auto", "/orden-auto", "route", "Enrutamiento"},
	{"profile-models", "Modelos de perfil", "/modelos-perfil", "list-ordered", "Enrutamiento"},
	{"uso", "Uso", "/uso", "activity", "Sistema"},
	{"datos", "Datos", "/datos", "database", "Sistema"},
	{"ajustes", "Ajustes", "/ajustes", "zap", "Sistema"},
	{"cuenta", "Cuenta", "/cuenta", "circle-user-round", "Sistema"},
}

// ThemeInit aplica el tema guardado antes de pintar (claro por
// defecto, como el kit; el toggle de la topbar guarda la
// preferencia en localStorage y persiste entre páginas).
const ThemeInit = `<script>try{var t=localStorage.getItem("gollm-theme");if(t==="dark"||t==="light")document.documentElement.dataset.theme=t}catch(e){}</script>`

// Style es el CSS del kit Material Studio literal (tokens y
// componentes) más la capa de adaptación de las clases propias
// (.card, .stat, .btn-ghost, .badge.ok, .pager, .modal…) a esos
// mismos componentes. Las páginas ponen class="gshell" en
// <body>, Sidebar + <div class="main g-main"> + Topbar +
// <main class="content"> y Script antes de </body>.
const Style = `<style>
:root{
  color-scheme:light;
  --primary:#6750a4;--on-primary:#fff;--primary-container:#eaddff;--on-primary-container:#21005d;
  --secondary:#625b71;--secondary-container:#e8def8;--on-secondary-container:#1d192b;
  --tertiary:#7d5260;--tertiary-container:#ffd8e4;--on-tertiary-container:#31101d;
  --surface:#fdf7ff;--surface-dim:#ded8e1;--surface-bright:#fdf7ff;--surface-container-lowest:#fff;
  --surface-container-low:#f7f1fa;--surface-container:#f1ecf4;--surface-container-high:#ece6f0;--surface-container-highest:#e6e0e9;
  --on-surface:#1d1b20;--on-surface-variant:#49454f;--outline:#79747e;--outline-variant:#cac4d0;
  --success:#386a20;--success-bg:#d7f5c1;--warning:#785900;--warning-bg:#ffedb0;--danger:#ba1a1a;--danger-bg:#ffdad6;
  --shadow:0 1px 2px #211a2b14,0 6px 18px #211a2b0d;--radius:18px;--radius-sm:12px;
  --side:252px;font:14px/1.5 Inter,Roboto,"Segoe UI",system-ui,-apple-system,sans-serif;
}
[data-theme="dark"]{
  color-scheme:dark;
  --primary:#d0bcff;--on-primary:#381e72;--primary-container:#4f378b;--on-primary-container:#eaddff;
  --secondary:#ccc2dc;--secondary-container:#4a4458;--on-secondary-container:#e8def8;
  --tertiary:#efb8c8;--tertiary-container:#633b48;--on-tertiary-container:#ffd8e4;
  --surface:#141218;--surface-dim:#141218;--surface-bright:#3b383e;--surface-container-lowest:#0f0d13;
  --surface-container-low:#1d1a22;--surface-container:#211f26;--surface-container-high:#2b2930;--surface-container-highest:#36343b;
  --on-surface:#e6e0e9;--on-surface-variant:#cac4d0;--outline:#938f99;--outline-variant:#49454f;
  --success:#a5d68c;--success-bg:#203719;--warning:#f2ca63;--warning-bg:#493900;--danger:#ffb4ab;--danger-bg:#601410;
  --shadow:0 1px 2px #0005,0 8px 24px #0003;
}
*{box-sizing:border-box}html{scroll-behavior:smooth}body{margin:0;background:var(--surface);color:var(--on-surface);transition:background .2s,color .2s}button,input,select,textarea{font:inherit}button{cursor:pointer}a{color:inherit;text-decoration:none}svg{width:20px;height:20px;fill:none;stroke:currentColor;stroke-width:1.8;stroke-linecap:round;stroke-linejoin:round;flex:none}.icon{width:20px;height:20px}
.app{min-height:100vh}.sidebar{position:fixed;inset:0 auto 0 0;width:var(--side);padding:22px 14px;background:var(--surface-container-low);border-right:1px solid var(--outline-variant);display:flex;flex-direction:column;z-index:20;transition:transform .25s}.brand{display:flex;align-items:center;gap:12px;padding:2px 12px 25px}.brand-mark{width:38px;height:38px;border-radius:14px;background:var(--primary);color:var(--on-primary);display:grid;place-items:center;font-size:21px;font-weight:800;overflow:hidden;flex:none}.brand-mark img{width:100%;height:100%;object-fit:cover;display:block}.brand strong{font-size:16px;letter-spacing:-.3px}.brand small{display:block;color:var(--on-surface-variant);font-size:11px;margin-top:1px}.nav-label{padding:14px 12px 7px;color:var(--on-surface-variant);font-size:10px;font-weight:800;letter-spacing:1.2px;text-transform:uppercase}.nav{display:grid;gap:4px}.nav a{display:flex;align-items:center;gap:12px;min-height:42px;padding:0 14px;border-radius:100px;color:var(--on-surface-variant);font-weight:600;transition:.18s}.nav a:hover{background:var(--surface-container-high)}.nav a.active{background:var(--secondary-container);color:var(--on-secondary-container)}.nav a.active svg{stroke-width:2.2}.side-bottom{margin-top:auto;padding:14px 12px;color:var(--on-surface-variant);font-size:11px}.version{display:inline-flex;border:1px solid var(--outline-variant);border-radius:100px;padding:3px 8px;margin-top:7px}
.main{margin-left:var(--side);min-width:0;transition:margin-left .24s ease}.app.sidebar-hidden .sidebar,body.gshell.sidebar-hidden .sidebar{transform:translateX(-105%)}.app.sidebar-hidden .main,body.gshell.sidebar-hidden .main{margin-left:0}.topbar{height:72px;position:sticky;top:0;z-index:10;background:color-mix(in srgb,var(--surface) 88%,transparent);backdrop-filter:blur(16px);border-bottom:1px solid var(--outline-variant);display:flex;align-items:center;justify-content:space-between;padding:0 clamp(18px,4vw,48px);gap:18px}.top-left,.top-actions{display:flex;align-items:center;gap:12px}.eyebrow{font-size:11px;color:var(--on-surface-variant);font-weight:700;letter-spacing:.7px;text-transform:uppercase}.top-title{font-size:15px;font-weight:700}.icon-btn{width:40px;height:40px;display:grid;place-items:center;border:0;border-radius:50%;background:transparent;color:var(--on-surface-variant);transition:.2s}.icon-btn:hover{background:var(--surface-container-high)}.menu-btn{display:grid}.avatar{width:34px;height:34px;border-radius:50%;background:var(--tertiary-container);color:var(--on-tertiary-container);display:grid;place-items:center;font-weight:800;font-size:12px;overflow:hidden;flex:none}.avatar img{width:100%;height:100%;object-fit:cover;display:block}.content{max-width:1440px;margin:auto;padding:36px clamp(18px,4vw,48px) 70px}.hero{display:flex;align-items:flex-end;justify-content:space-between;gap:20px;margin-bottom:30px}.hero h1{font-size:clamp(27px,4vw,38px);line-height:1.1;letter-spacing:-1.3px;margin:7px 0 9px;font-weight:750}.hero p{margin:0;color:var(--on-surface-variant);font-size:14px;max-width:620px}.hero-actions{display:flex;gap:9px;flex-wrap:wrap}.section{margin-top:38px;scroll-margin-top:95px}.section-head{display:flex;align-items:center;justify-content:space-between;gap:14px;margin-bottom:15px}.section-head h2{margin:0;font-size:19px;letter-spacing:-.4px}.section-head p{margin:3px 0 0;color:var(--on-surface-variant);font-size:12px}.section-tag{font-size:10px;color:var(--on-surface-variant);border:1px solid var(--outline-variant);padding:4px 8px;border-radius:100px;font-weight:700;white-space:nowrap}.grid{display:grid;gap:14px}.grid.two{grid-template-columns:repeat(2,minmax(0,1fr))}.grid.three{grid-template-columns:repeat(3,minmax(0,1fr))}.grid.four{grid-template-columns:repeat(4,minmax(0,1fr))}.panel{background:var(--surface-container-low);border:1px solid var(--outline-variant);border-radius:var(--radius);padding:20px;min-width:0}.panel.white{background:var(--surface-container-lowest)}.panel-title{font-size:13px;font-weight:750;margin-bottom:14px}.muted{color:var(--on-surface-variant)}.tiny{font-size:11px}.row{display:flex;align-items:center;gap:10px;flex-wrap:wrap}.stack{display:grid;gap:12px}.spacer{height:8px}.divider{height:1px;background:var(--outline-variant);margin:15px 0}
.btn{display:inline-flex;align-items:center;justify-content:center;gap:9px;min-height:40px;padding:0 18px;border:1px solid transparent;border-radius:100px;font-weight:700;font-size:13px;letter-spacing:.1px;transition:background .18s,box-shadow .18s,transform .18s;white-space:nowrap}.btn:active{transform:scale(.97)}.btn:focus-visible,.icon-btn:focus-visible,input:focus-visible,select:focus-visible,textarea:focus-visible{outline:3px solid color-mix(in srgb,var(--primary) 42%,transparent);outline-offset:2px}.btn.filled{background:var(--primary);color:var(--on-primary);box-shadow:var(--shadow)}.btn.filled:hover{box-shadow:0 3px 9px #0002;filter:brightness(1.06)}.btn.tonal{background:var(--secondary-container);color:var(--on-secondary-container)}.btn.outlined{border-color:var(--outline);color:var(--primary);background:transparent}.btn.text{color:var(--primary);background:transparent;padding:0 12px}.btn.danger{background:var(--danger-bg);color:var(--danger)}.btn:disabled{opacity:.38;cursor:not-allowed;box-shadow:none}.fab{width:52px;height:52px;border:0;border-radius:16px;background:var(--primary-container);color:var(--on-primary-container);display:grid;place-items:center;box-shadow:var(--shadow)}.fab.round{border-radius:50%;width:48px;height:48px}.icon-demo{display:flex;gap:10px;align-items:center;flex-wrap:wrap}
.field{display:grid;gap:6px;min-width:0}.field label{font-size:12px;color:var(--on-surface-variant);font-weight:650}.input-wrap{position:relative}.input-wrap svg{position:absolute;left:14px;top:50%;transform:translateY(-50%);color:var(--on-surface-variant);width:18px;height:18px}.control{width:100%;height:48px;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:0 14px;color:var(--on-surface);outline:none;transition:.18s}.control.with-icon{padding-left:43px}.control:hover{background:var(--surface-container-highest)}.control:focus{border:2px solid var(--primary);padding-left:13px}.control.with-icon:focus{padding-left:42px}.control::placeholder{color:var(--on-surface-variant);opacity:.8}.control:disabled{opacity:.45;cursor:not-allowed}.outlined-field .control{background:transparent;border:1px solid var(--outline);border-radius:8px}.outlined-field .control:focus{border:2px solid var(--primary);padding-left:13px}.help{font-size:11px;color:var(--on-surface-variant)}textarea.control{height:94px;padding-top:12px;resize:vertical}.select{appearance:none;padding-right:40px}.select-arrow{position:absolute;right:14px;top:50%;transform:translateY(-50%);pointer-events:none}.form-grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:15px}
.chip{display:inline-flex;align-items:center;gap:7px;border:1px solid var(--outline);border-radius:9px;min-height:32px;padding:0 12px;font-size:12px;font-weight:650;color:var(--on-surface-variant);background:transparent}.chip.selected{background:var(--secondary-container);border-color:transparent;color:var(--on-secondary-container)}.chip .dot{width:7px;height:7px;border-radius:50%;background:var(--primary)}.badge{display:inline-flex;align-items:center;justify-content:center;border-radius:100px;padding:4px 9px;font-size:10px;font-weight:800;letter-spacing:.25px}.badge.primary{background:var(--primary-container);color:var(--on-primary-container)}.badge.success{background:var(--success-bg);color:var(--success)}.badge.warning{background:var(--warning-bg);color:var(--warning)}.badge.danger{background:var(--danger-bg);color:var(--danger)}.alert{display:flex;align-items:flex-start;gap:12px;padding:13px 15px;border-radius:13px;background:var(--primary-container);color:var(--on-primary-container)}.alert.success{background:var(--success-bg);color:var(--success)}.alert.warning{background:var(--warning-bg);color:var(--warning)}.alert.danger{background:var(--danger-bg);color:var(--danger)}.alert strong{display:block;font-size:12px;margin-bottom:2px}.alert p{font-size:11px;margin:0;opacity:.88}
.choice{display:flex;align-items:center;gap:10px;min-height:34px;font-size:12px;color:var(--on-surface)}input[type=checkbox],input[type=radio]{accent-color:var(--primary);width:17px;height:17px;margin:0}.switch{position:relative;width:46px;height:26px;display:inline-block;flex:none}.switch input{opacity:0;width:0;height:0}.slider{position:absolute;inset:0;border-radius:30px;background:var(--surface-container-highest);border:2px solid var(--outline);transition:.2s;cursor:pointer}.slider:before{content:"";position:absolute;width:16px;height:16px;left:3px;top:3px;background:var(--outline);border-radius:50%;transition:.2s}.switch input:checked+.slider{background:var(--primary);border-color:var(--primary)}.switch input:checked+.slider:before{width:22px;height:22px;left:20px;top:0;background:var(--on-primary)}input[type=range]{accent-color:var(--primary);width:100%}
.feature-card{background:var(--surface-container);border-radius:18px;padding:18px;display:flex;flex-direction:column;gap:12px;min-height:180px}.feature-icon{width:42px;height:42px;border-radius:13px;background:var(--secondary-container);color:var(--on-secondary-container);display:grid;place-items:center}.feature-card h3{margin:0;font-size:15px}.feature-card p{margin:0;color:var(--on-surface-variant);font-size:12px}.feature-card .card-actions{margin-top:auto;display:flex;justify-content:flex-end;gap:4px}.stat{display:flex;justify-content:space-between;align-items:flex-start;gap:10px}.stat .num{font-size:26px;font-weight:800;letter-spacing:-1px;margin-top:7px}.stat .trend{font-size:11px;color:var(--success);font-weight:750}.stat-icon{width:38px;height:38px;border-radius:12px;background:var(--primary-container);color:var(--on-primary-container);display:grid;place-items:center}
table{width:100%;border-collapse:collapse;font-size:12px}th{text-align:left;color:var(--on-surface-variant);font-size:10px;letter-spacing:.65px;text-transform:uppercase;font-weight:800;padding:11px 10px;border-bottom:1px solid var(--outline-variant)}td{padding:13px 10px;border-bottom:1px solid var(--outline-variant)}tbody tr:last-child td{border-bottom:0}tbody tr:hover{background:var(--surface-container)}.person{display:flex;align-items:center;gap:9px;font-weight:650}.mini-avatar{width:29px;height:29px;border-radius:50%;display:grid;place-items:center;background:var(--tertiary-container);color:var(--on-tertiary-container);font-size:10px;font-weight:800}
.tabs{display:flex;gap:4px;border-bottom:1px solid var(--outline-variant);overflow:auto}.tab{border:0;background:transparent;color:var(--on-surface-variant);padding:11px 16px;font-size:12px;font-weight:750;border-bottom:3px solid transparent;white-space:nowrap}.tab.active{color:var(--primary);border-color:var(--primary)}.tab-content{padding:16px 4px 2px;font-size:12px;color:var(--on-surface-variant)}.progress{height:7px;border-radius:20px;background:var(--surface-container-highest);overflow:hidden}.progress span{display:block;height:100%;width:var(--value,65%);background:var(--primary);border-radius:20px}
.linear-indeterminate{position:relative;isolation:isolate;overflow:hidden;background:var(--surface-container-highest);height:4px;border-radius:999px}
.linear-indeterminate:before{content:"";position:absolute;top:0;bottom:0;left:-32%;width:28%;border-radius:inherit;background:var(--primary);opacity:0;will-change:left,width,opacity;animation:progress-glide 3.25s cubic-bezier(.4,0,.2,1) infinite}
.linear-indeterminate:after{content:none}
@keyframes progress-glide{0%{left:-32%;width:24%;opacity:0}8%{opacity:1}44%{left:31%;width:38%;opacity:1}86%{left:100%;width:23%;opacity:1}100%{left:110%;width:18%;opacity:0}}
.circular-progress{width:42px;height:42px;display:inline-grid;place-items:center;color:var(--primary)}.circular-progress svg{width:42px;height:42px;animation:circle-rotate 2.65s linear infinite}.circular-progress circle{fill:none;stroke:currentColor;stroke-width:3.2;stroke-linecap:round;stroke-dasharray:74 120;transform-origin:24px 24px;animation:circle-dash 2.65s cubic-bezier(.4,0,.2,1) infinite}.circular-track{stroke:var(--surface-container-highest)!important;stroke-dasharray:100 100!important;animation:none!important;opacity:.9}@keyframes circle-rotate{to{transform:rotate(360deg)}}@keyframes circle-dash{0%{stroke-dasharray:8 120;stroke-dashoffset:0}50%{stroke-dasharray:66 120;stroke-dashoffset:-16}100%{stroke-dasharray:8 120;stroke-dashoffset:-96}}
.skeleton{border-radius:8px;background:linear-gradient(100deg,var(--surface-container) 0%,var(--surface-container-high) 48%,var(--surface-container) 100%);background-size:220% 100%;animation:skeleton-shimmer 3.4s cubic-bezier(.4,0,.2,1) infinite}.skeleton.line{height:11px}.skeleton.title{height:17px;width:48%}.skeleton.avatar{width:42px;height:42px;border-radius:50%;flex:none}.skeleton.card{height:88px}@keyframes skeleton-shimmer{0%{background-position:100% 0}100%{background-position:-120% 0}}
@media(prefers-reduced-motion:reduce){.linear-indeterminate:before{animation-duration:4.8s}.circular-progress svg{animation-duration:4s}.circular-progress circle:not(.circular-track){animation-duration:4s}.skeleton{animation-duration:5s}}
.sidebar-scrim{display:none}.sidebar-scrim.show{display:block;position:fixed;inset:0;background:#17131f66;backdrop-filter:blur(2px);z-index:19}.backdrop{position:fixed;inset:0;background:#17131f80;z-index:50;display:none;place-items:center;padding:18px}.backdrop.open{display:grid}.dialog{width:min(440px,100%);background:var(--surface-container);border-radius:28px;padding:25px;box-shadow:0 20px 60px #0003;animation:pop .18s ease-out}.dialog h3{margin:0 0 8px;font-size:21px}.dialog p{margin:0;color:var(--on-surface-variant);font-size:13px}.dialog-actions{display:flex;justify-content:flex-end;gap:8px;margin-top:25px}@keyframes pop{from{opacity:0;transform:translateY(8px) scale(.98)}to{opacity:1;transform:none}}.snackbar{position:fixed;bottom:24px;left:50%;transform:translate(-50%,20px);opacity:0;pointer-events:none;z-index:80;background:#322f35;color:#f4eff7;border-radius:12px;padding:12px 16px;display:flex;align-items:center;gap:16px;min-width:min(320px,calc(100vw - 32px));box-shadow:var(--shadow);transition:.25s;font-size:12px}.snackbar.show{opacity:1;transform:translate(-50%,0)}.snackbar button{border:0;background:transparent;color:#d0bcff;font-weight:800;font-size:11px}.tooltip-wrap{position:relative;display:inline-flex}.tooltip-wrap:hover:after{content:attr(data-tip);position:absolute;bottom:calc(100% + 8px);left:50%;transform:translateX(-50%);background:#322f35;color:white;padding:6px 9px;border-radius:6px;font-size:10px;white-space:nowrap;z-index:5}
.breadcrumbs{display:flex;align-items:center;gap:8px;flex-wrap:wrap;color:var(--on-surface-variant);font-size:12px}.breadcrumbs a:hover{color:var(--primary)}.breadcrumbs .current{color:var(--on-surface);font-weight:700}.crumb-sep{opacity:.55}
.segmented{display:inline-flex;gap:0;padding:4px;border:1px solid var(--outline);border-radius:999px;background:var(--surface-container-lowest)}.segment{min-height:36px;padding:0 15px;border:0;border-radius:999px;background:transparent;color:var(--on-surface-variant);font-size:12px;font-weight:700}.segment.active{background:var(--secondary-container);color:var(--on-secondary-container)}
.pagination{display:flex;align-items:center;gap:5px}.page-btn{width:34px;height:34px;border:0;border-radius:50%;background:transparent;color:var(--on-surface-variant);font-weight:700}.page-btn:hover{background:var(--surface-container-high)}.page-btn.active{background:var(--primary);color:var(--on-primary)}
.upload-zone{display:grid;place-items:center;gap:8px;min-height:135px;padding:18px;border:1.5px dashed var(--outline);border-radius:16px;background:var(--surface-container-lowest);text-align:center;cursor:pointer;transition:.18s}.upload-zone:hover,.upload-zone.dragover{border-color:var(--primary);background:var(--primary-container);color:var(--on-primary-container)}.upload-zone input{position:absolute;width:1px;height:1px;opacity:0;pointer-events:none}.upload-icon{width:42px;height:42px;border-radius:14px;display:grid;place-items:center;background:var(--secondary-container);color:var(--on-secondary-container)}
.list-item[hidden]{display:none!important}.list-item{display:flex;align-items:center;gap:12px;padding:11px 10px;border-radius:13px}.list-item:hover{background:var(--surface-container-high)}.list-leading{width:38px;height:38px;border-radius:12px;display:grid;place-items:center;background:var(--secondary-container);color:var(--on-secondary-container);flex:none}.list-copy{min-width:0;flex:1}.list-copy strong{display:block;font-size:12px}.list-copy small{display:block;color:var(--on-surface-variant);font-size:11px;margin-top:2px}
.avatar-stack{display:flex;align-items:center}.avatar-stack .avatar{border:2px solid var(--surface-container-low);margin-left:-9px}.avatar-stack .avatar:first-child{margin-left:0}.avatar.more{background:var(--surface-container-highest);color:var(--on-surface-variant)}
.rating{display:flex;align-items:center;gap:3px;color:#b58100}.rating span{font-size:19px;line-height:1}.rating small{color:var(--on-surface-variant);font-size:11px;margin-left:6px}
details.accordion{border:1px solid var(--outline-variant);border-radius:13px;background:var(--surface-container-lowest);overflow:hidden}details.accordion+details.accordion{margin-top:8px}details.accordion summary{list-style:none;display:flex;align-items:center;justify-content:space-between;gap:10px;padding:14px 15px;cursor:pointer;font-size:12px;font-weight:700}details.accordion summary::-webkit-details-marker{display:none}details.accordion summary:after{content:"⌄";font-size:18px;color:var(--on-surface-variant);transition:transform .2s}details.accordion[open] summary:after{transform:rotate(180deg)}.accordion-body{padding:0 15px 15px;color:var(--on-surface-variant);font-size:12px}
.menu-demo{position:relative;display:inline-block}.menu-popover{position:absolute;top:calc(100% + 8px);right:0;z-index:8;min-width:190px;padding:6px;background:var(--surface-container);border:1px solid var(--outline-variant);border-radius:14px;box-shadow:var(--shadow);display:none}.menu-popover.open{display:block;animation:pop .14s ease-out}.menu-popover button{display:flex;align-items:center;gap:10px;width:100%;padding:10px;border:0;border-radius:9px;background:transparent;color:var(--on-surface);text-align:left;font-size:12px}.menu-popover button:hover{background:var(--surface-container-high)}
.empty-state{display:grid;justify-items:center;text-align:center;gap:8px;padding:25px 15px;border:1px dashed var(--outline-variant);border-radius:16px}.empty-state .feature-icon{width:52px;height:52px;border-radius:17px}.empty-state strong{font-size:14px}.empty-state p{max-width:260px;margin:0;color:var(--on-surface-variant);font-size:11px}
.swatches{display:grid;grid-template-columns:repeat(5,minmax(0,1fr));gap:8px}.swatch{height:66px;border-radius:12px;padding:8px;display:flex;align-items:flex-end;font-size:10px;font-weight:750}.swatch.primary{background:var(--primary-container);color:var(--on-primary-container)}.swatch.secondary{background:var(--secondary-container);color:var(--on-secondary-container)}.swatch.tertiary{background:var(--tertiary-container);color:var(--on-tertiary-container)}.swatch.surface{background:var(--surface-container-highest);color:var(--on-surface)}.swatch.outline{background:var(--surface-container-lowest);border:1px solid var(--outline);color:var(--on-surface-variant)}
.search-box{display:flex;align-items:center;gap:10px;min-height:46px;padding:0 12px;border:1px solid var(--outline);border-radius:12px;background:var(--surface-container-lowest);color:var(--on-surface-variant)}.search-box:focus-within{border:2px solid var(--primary);padding-inline:11px}.search-box svg{width:18px;height:18px}.search-box input{width:100%;min-width:0;border:0;outline:0;background:transparent;color:var(--on-surface);font:inherit;font-size:12px}.search-box input::placeholder{color:var(--on-surface-variant)}.search-box button{width:30px;height:30px;border:0;border-radius:50%;background:transparent;color:var(--on-surface-variant);font-size:18px}.search-box button:hover{background:var(--surface-container-high)}
.stepper{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:8px}.step{position:relative;display:flex;align-items:center;gap:8px;min-width:0;color:var(--on-surface-variant)}.step:not(:last-child):after{content:"";height:1px;background:var(--outline-variant);flex:1;margin-inline:3px}.step-index{width:28px;height:28px;display:grid;place-items:center;flex:none;border:1px solid var(--outline);border-radius:50%;font-size:11px;font-weight:800}.step-label{font-size:11px;font-weight:700;white-space:nowrap}.step.done .step-index{background:var(--primary);border-color:var(--primary);color:var(--on-primary)}.step.current{color:var(--primary)}.step.current .step-index{border:2px solid var(--primary);background:var(--primary-container);color:var(--on-primary-container)}.step-panel{margin-top:18px;padding:16px;border-radius:13px;background:var(--surface-container);min-height:88px}.step-panel strong{font-size:13px}.step-panel p{margin:5px 0 0;color:var(--on-surface-variant);font-size:12px}
.timeline{list-style:none;margin:0;padding:0 0 0 8px}.timeline li{position:relative;display:grid;grid-template-columns:18px minmax(0,1fr);gap:12px;padding:0 0 19px}.timeline li:before{content:"";position:absolute;left:6px;top:16px;bottom:-1px;width:1px;background:var(--outline-variant)}.timeline li:last-child:before{display:none}.timeline-mark{position:relative;z-index:1;width:13px;height:13px;margin-top:3px;border:3px solid var(--primary);border-radius:50%;background:var(--surface-container-lowest)}.timeline-mark.success{border-color:var(--success)}.timeline-mark.warning{border-color:var(--warning)}.timeline-copy strong{font-size:12px}.timeline-copy p{margin:3px 0 0;color:var(--on-surface-variant);font-size:11px}.timeline-copy time{display:block;margin-top:4px;color:var(--on-surface-variant);font-size:10px}
.choice-cards{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:9px}.choice-card{display:grid;gap:7px;padding:13px;border:1px solid var(--outline-variant);border-radius:13px;background:var(--surface-container-lowest);color:var(--on-surface);text-align:left;cursor:pointer;transition:border-color .18s,background .18s}.choice-card:hover{border-color:var(--primary)}.choice-card[aria-pressed="true"]{border:2px solid var(--primary);padding:12px;background:var(--primary-container);color:var(--on-primary-container)}.choice-card strong{font-size:12px}.choice-card small{font-size:10px;color:var(--on-surface-variant)}.choice-card[aria-pressed="true"] small{color:var(--on-primary-container)}
.mini-chart{width:100%;height:112px;display:block}.chart-grid{stroke:var(--outline-variant);stroke-width:1;stroke-dasharray:3 4}.chart-line{fill:none;stroke:var(--primary);stroke-width:3;stroke-linecap:round;stroke-linejoin:round}.chart-area{fill:var(--primary);opacity:.12}.chart-legend{display:flex;gap:14px;flex-wrap:wrap;color:var(--on-surface-variant);font-size:10px}.legend-dot{display:inline-block;width:8px;height:8px;border-radius:50%;background:var(--primary);margin-right:5px}
.snackbar[data-type="success"]{background:#204d2c;color:#f1fff0}.snackbar[data-type="warning"]{background:#604600;color:#fff6d9}.snackbar[data-type="error"]{background:#641d1a;color:#fff0ed}.snackbar[data-type="info"]{background:#273c60;color:#edf3ff}
.footer{border-top:1px solid var(--outline-variant);margin-top:46px;padding-top:19px;color:var(--on-surface-variant);font-size:11px;display:flex;justify-content:space-between;gap:12px;flex-wrap:wrap}
@media(max-width:1050px){.grid.four{grid-template-columns:repeat(2,minmax(0,1fr))}.grid.three{grid-template-columns:repeat(2,minmax(0,1fr))}}
@media(max-width:760px){.stepper{grid-template-columns:repeat(2,minmax(0,1fr));row-gap:13px}.step:nth-child(2):after{display:none}.choice-cards{grid-template-columns:1fr}.sidebar-scrim.show{display:block}}
@media(max-width:760px){:root{--side:270px}.sidebar{transform:translateX(-102%);box-shadow:var(--shadow)}.sidebar.open,body.gshell.sidebar-hidden .sidebar.open{transform:translateX(0)}.app.sidebar-hidden .sidebar,body.gshell.sidebar-hidden .sidebar{transform:translateX(-102%)}.main,body.gshell.sidebar-hidden .main{margin-left:0}.menu-btn{display:grid}.hero{align-items:flex-start;flex-direction:column}.content{padding-top:25px}.topbar{height:64px}.grid.two,.grid.three,.grid.four{grid-template-columns:1fr}.form-grid{grid-template-columns:1fr}.swatches{grid-template-columns:repeat(3,minmax(0,1fr))}.table-wrap{overflow-x:auto}table{min-width:560px}}
@media(prefers-reduced-motion:reduce){html{scroll-behavior:auto!important}*,*:before,*:after{transition-duration:.12s!important}}
/* ---- Adaptación de clases propias a componentes del kit ---- */
body.gshell{min-height:100vh}
.sidebar .lucide{width:20px;height:20px}
.side-scroll{flex:1;min-height:0;overflow-y:auto;scrollbar-width:none}.side-scroll::-webkit-scrollbar{display:none}
.side-bottom form{margin:0 0 4px}.side-bottom .btn{width:100%}
#themeToggle .icon-sun{display:none}[data-theme="dark"] #themeToggle .icon-sun{display:block}[data-theme="dark"] #themeToggle .icon-moon{display:none}
.content h1{font-size:clamp(27px,4vw,38px);line-height:1.1;letter-spacing:-1.3px;font-weight:750}
.content h2{font-size:19px;letter-spacing:-.4px;margin:0 0 12px;display:flex;align-items:center;gap:9px}
.content h2 .lucide{width:20px;height:20px;color:var(--primary)}
.content h3{font-size:15px}
.content a{color:var(--primary)}
.content .sub{color:var(--on-surface-variant);font-size:14px;line-height:1.5}
.hero .feature-icon{margin-bottom:2px}
.hero-copy{min-width:0}
.card{background:var(--surface-container-low);border:1px solid var(--outline-variant);border-radius:var(--radius);padding:20px;min-width:0;margin:0 0 14px}
.card.compact{background:var(--surface-container);padding:18px}
.content .stat{background:var(--surface-container-lowest);border:1px solid var(--outline-variant);border-radius:var(--radius);padding:20px;display:block}
.content .stat b{display:block;font-size:26px;font-weight:800;letter-spacing:-1px;margin-top:7px;color:var(--on-surface)}
.content .stat span{color:var(--on-surface-variant);font-size:11px}
.content .stat a{color:inherit;text-decoration:none}
.btn{background:var(--primary);color:var(--on-primary);box-shadow:var(--shadow)}
.btn:hover{box-shadow:0 3px 9px #0002;filter:brightness(1.06)}
.btn.ghost,.btn-ghost,button.secondary{background:transparent;color:var(--primary);border:1px solid var(--outline);box-shadow:none}
.btn.ghost:hover,.btn-ghost:hover,button.secondary:hover{background:var(--surface-container-high);filter:none}
.btn.danger,.btn-ghost.danger,button.danger,.btn-danger{background:var(--danger-bg);color:var(--danger);border:1px solid transparent;box-shadow:none}
.btn.small{min-height:32px;padding:0 12px;font-size:12px}
.btn .lucide,.btn-ghost .lucide{width:18px;height:18px}
.content button:not(.btn):not(.btn-ghost):not(.icon-btn):not(.chip):not(.tab):not(.segment):not(.page-btn):not(.iconbtn):not(.choice-card){display:inline-flex;align-items:center;justify-content:center;gap:9px;min-height:40px;padding:0 18px;border:1px solid transparent;border-radius:100px;background:var(--primary);color:var(--on-primary);box-shadow:var(--shadow);font-weight:700;font-size:13px;transition:background .18s,box-shadow .18s,transform .18s}
.content button:not(.btn):not(.btn-ghost):not(.icon-btn):not(.chip):not(.tab):not(.segment):not(.page-btn):not(.iconbtn):not(.choice-card):hover{filter:brightness(1.06)}
.content button:disabled{opacity:.38;cursor:not-allowed;box-shadow:none}
.iconbtn{display:inline-flex;align-items:center;gap:6px;min-height:32px;padding:0 12px;border:1px solid var(--outline);border-radius:100px;background:transparent;color:var(--on-surface-variant);font-size:12px;font-weight:650}
.iconbtn:hover{background:var(--surface-container-high);color:var(--on-surface)}
.iconbtn.fav{background:var(--warning-bg);color:var(--warning);border-color:transparent}
.iconbtn .lucide{width:15px;height:15px}
.content label{font-size:12px;color:var(--on-surface-variant);font-weight:650}
.content input:not([type=checkbox]):not([type=radio]):not([type=file]):not([type=range]):not([type=color]):not([type=hidden]),.content select,.content textarea{height:48px;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:0 14px;color:var(--on-surface);outline:none;transition:.18s;font-size:14px}
.content textarea{height:auto;min-height:94px;padding-top:12px;resize:vertical}
.content input:not([type=checkbox]):not([type=radio]):not([type=file]):not([type=range]):not([type=color]):not([type=hidden]):hover,.content select:hover,.content textarea:hover{background:var(--surface-container-highest)}
.content input:not([type=checkbox]):not([type=radio]):not([type=file]):not([type=range]):not([type=color]):not([type=hidden]):focus,.content select:focus,.content textarea:focus{border:2px solid var(--primary);padding-left:13px}
.content input::placeholder,.content textarea::placeholder{color:var(--on-surface-variant);opacity:.8}
.content select{appearance:none;padding-right:40px;background-image:url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='18' height='18' viewBox='0 0 24 24' fill='none' stroke='%2349454f' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m6 9 6 6 6-6'/%3E%3C/svg%3E");background-repeat:no-repeat;background-position:right 14px center}
[data-theme="dark"] .content select{background-image:url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='18' height='18' viewBox='0 0 24 24' fill='none' stroke='%23cac4d0' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m6 9 6 6 6-6'/%3E%3C/svg%3E")}
.content td input:not([type=checkbox]):not([type=radio]),.content td select{height:40px}
.content input[type=file]{border:1.5px dashed var(--outline);border-radius:16px;background:var(--surface-container-lowest);padding:14px;color:var(--on-surface-variant);font-size:12px;max-width:100%}
.content input[type=file]:hover{border-color:var(--primary);background:var(--primary-container);color:var(--on-primary-container)}
.content input[type=color]{height:48px;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:5px}
.content .buscador{display:flex;align-items:center;gap:10px;min-height:46px;padding:0 12px;border:1px solid var(--outline);border-radius:12px;background:var(--surface-container-lowest);color:var(--on-surface-variant);max-width:460px}
.content .buscador:focus-within{border:2px solid var(--primary);padding-inline:11px}
.content .buscador svg{width:18px;height:18px}
.content .buscador input{flex:1;min-width:0;height:auto;background:transparent;border:0;border-radius:0;padding:0;font-size:12px}
.content .buscador input:hover{background:transparent}
.content .buscador input:focus{border:0;padding:0;outline:none}
.badge{background:var(--primary-container);color:var(--on-primary-container)}
.badge.ok{background:var(--success-bg);color:var(--success)}
.badge.warn{background:var(--warning-bg);color:var(--warning)}
.badge.bad,.badge.dup{background:var(--danger-bg);color:var(--danger)}
.notice,.content .alert{display:flex;align-items:flex-start;gap:12px;padding:13px 15px;border-radius:13px;background:var(--primary-container);color:var(--on-primary-container);font-size:13px;margin:0 0 14px}
.notice.ok,.content .alert.ok{background:var(--success-bg);color:var(--success)}
.notice.err,.content .alert.bad{background:var(--danger-bg);color:var(--danger)}
.content .alert.warn{background:var(--warning-bg);color:var(--warning)}
.err{color:var(--danger)}.ok{color:var(--success)}.warn{color:var(--warning)}.bad{color:var(--danger)}
.content .tabs{display:inline-flex;gap:0;padding:4px;border:1px solid var(--outline);border-radius:999px;background:var(--surface-container-lowest);overflow:visible;margin:0 0 14px}
.content .tabs a{display:inline-flex;align-items:center;min-height:36px;padding:0 15px;border-radius:999px;color:var(--on-surface-variant);font-size:12px;font-weight:700;text-decoration:none}
.content .tabs a.on{background:var(--secondary-container);color:var(--on-secondary-container)}
.pager{display:flex;align-items:center;gap:5px;margin-top:14px;flex-wrap:wrap}
.pager a{min-width:34px;height:34px;padding:0 10px;border-radius:50px;display:inline-grid;place-items:center;color:var(--on-surface-variant);font-weight:700;font-size:12px;text-decoration:none}
.pager a:hover{background:var(--surface-container-high)}
.pager a.on{background:var(--primary);color:var(--on-primary)}
.bar{height:7px;border-radius:20px;background:var(--surface-container-highest);overflow:hidden;min-width:90px}
.bar i{display:block;height:100%;background:var(--primary);border-radius:20px}
svg.bar{background:transparent;overflow:visible;border-radius:0;min-width:0}
.bar .track{fill:var(--surface-container-highest)}.bar .fill-ok{fill:var(--success)}.bar .fill-warn{fill:var(--warning)}.bar .fill-danger{fill:var(--danger)}.bar .fill-gray{fill:var(--outline)}
.v-ok{color:var(--success)}.v-warn{color:var(--warning)}.v-danger{color:var(--danger)}.v-gray{color:var(--on-surface-variant)}
.content code{background:var(--surface-container);border:1px solid var(--outline-variant);border-radius:8px;padding:2px 7px;font-size:12px;font-family:ui-monospace,Consolas,monospace}
.content pre.code{background:var(--surface-container);border:1px solid var(--outline-variant);border-radius:12px;padding:12px 14px;overflow-x:auto;margin:6px 0;font-size:12px}
.content details:not(.edit){border:1px solid var(--outline-variant);border-radius:13px;background:var(--surface-container-lowest);overflow:hidden;padding:0 15px;margin:0 0 14px}
.content details:not(.edit) summary{list-style:none;display:flex;align-items:center;justify-content:space-between;gap:10px;padding:14px 0;cursor:pointer;font-size:13px;font-weight:700}
.content details:not(.edit) summary::-webkit-details-marker{display:none}
.content details:not(.edit) summary:after{content:"⌄";font-size:18px;color:var(--on-surface-variant);transition:transform .2s}
.content details:not(.edit)[open] summary:after{transform:rotate(180deg)}
details.edit{margin-top:6px}details.edit summary{cursor:pointer;color:var(--primary);font-size:12px;font-weight:700}
.modal-back{display:none;position:fixed;inset:0;z-index:50;background:#17131f80;place-items:center;padding:18px}
.modal-back.open{display:grid}
.modal{width:min(440px,100%);background:var(--surface-container);border-radius:28px;padding:25px;box-shadow:0 20px 60px #0003;animation:pop .18s ease-out;color:var(--on-surface)}
.modal h2{margin:0 0 8px;font-size:21px;letter-spacing:-.4px}
.modal .hint{color:var(--on-surface-variant);margin:0 0 16px;font-size:13px;line-height:1.5}
.modal .row{display:flex;gap:8px;flex-wrap:wrap;justify-content:flex-end;margin-top:25px}
.keymask{font-family:ui-monospace,Consolas,monospace;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:13px 14px;font-size:13px;word-break:break-all}
.mono{font-family:ui-monospace,Consolas,monospace;font-size:12px;word-break:break-all}
.tabla{overflow-x:auto;background:var(--surface-container-low);border:1px solid var(--outline-variant);border-radius:var(--radius);padding:6px 14px;margin:0 0 14px}
td.n,th.n{text-align:right}
.platform-cell{display:flex;gap:9px;align-items:center}
.platform-cell img{width:20px;height:20px;border-radius:6px;pointer-events:none;background:var(--surface-container-lowest)}
.check,.checkrow{display:flex;gap:10px;align-items:center;min-height:34px;font-size:13px;color:var(--on-surface)}
form.inline{display:inline}
.out{white-space:pre-wrap;font-size:13px;color:var(--on-surface-variant);margin-top:12px}
.out:empty{display:none}
.out.error{color:var(--danger)}
.oculto{display:none!important}
@media(max-width:760px){.content .card,.content .tabla{overflow-x:auto}.content table{min-width:560px}}
</style>`

// Script: menú lateral y tema, como el kit (desktop oculta el
// sidebar; móvil lo abre como drawer con scrim; tema claro/
// oscuro persistente en localStorage).
const Script = `<script>
(function(){
var sidebar=document.getElementById("sidebar"),scrim=document.getElementById("sidebarScrim"),menu=document.getElementById("menuToggle"),mobile=window.matchMedia("(max-width: 760px)");
function sync(){if(!menu)return;var exp=mobile.matches?(sidebar&&sidebar.classList.contains("open")):!document.body.classList.contains("sidebar-hidden");menu.setAttribute("aria-expanded",String(!!exp));menu.setAttribute("aria-label",mobile.matches?(exp?"Cerrar menú":"Abrir menú"):(exp?"Ocultar menú lateral":"Mostrar menú lateral"));menu.title=menu.getAttribute("aria-label");}
function closeMobile(){if(sidebar)sidebar.classList.remove("open");if(scrim)scrim.classList.remove("show");sync();}
if(menu)menu.addEventListener("click",function(){if(mobile.matches){var opening=!(sidebar&&sidebar.classList.contains("open"));if(sidebar)sidebar.classList.toggle("open",opening);if(scrim)scrim.classList.toggle("show",opening);}else{document.body.classList.toggle("sidebar-hidden");}sync();});
if(scrim)scrim.addEventListener("click",closeMobile);
document.querySelectorAll(".nav a").forEach(function(a){a.addEventListener("click",function(){if(mobile.matches)closeMobile();});});
if(mobile.addEventListener)mobile.addEventListener("change",function(){closeMobile();sync();});
document.addEventListener("keydown",function(e){if(e.key==="Escape")closeMobile();});
var theme=document.getElementById("themeToggle");
if(theme)theme.addEventListener("click",function(){var next=document.documentElement.dataset.theme==="dark"?"light":"dark";document.documentElement.dataset.theme=next;try{localStorage.setItem("gollm-theme",next)}catch(e){}});
sync();
})();
</script>`

// MenuButton es el icon-btn de menú del kit (la topbar ya lo
// lleva; se conserva para superficies sin topbar).
var MenuButton = `<button type="button" class="icon-btn menu-btn" id="menuToggle" aria-label="Ocultar menú lateral" aria-controls="sidebar" aria-expanded="true" title="Ocultar o mostrar menú lateral">` + icons.SVG("menu") + `</button>`

// NavHTML renders the grouped navigation (nav-label + nav por
// sección, activo en secondary-container) shared by Sidebar
// and the playground.
func NavHTML(active string) string {
	var b strings.Builder
	section := ""
	for _, it := range Items {
		if it.Section != section {
			if section != "" {
				b.WriteString(`</nav>`)
			}
			section = it.Section
			b.WriteString(`<div class="nav-label">` + html.EscapeString(section) + `</div><nav class="nav" aria-label="` + html.EscapeString(section) + `">`)
		}
		cls, current := "", ""
		if it.Key == active {
			cls, current = ` class="active"`, ` aria-current="page"`
		}
		b.WriteString(`<a href="` + it.URL + `"` + cls + current + `>` + icons.SVG(it.Icon) + it.Label + `</a>`)
	}
	if section != "" {
		b.WriteString(`</nav>`)
	}
	return b.String()
}

// Sidebar renders the kit sidebar literal: brand con el logo
// del dueño en el brand-mark, navegación por secciones y
// side-bottom con cerrar sesión y la píldora de versión.
func Sidebar(active, csrfToken string) string {
	return `<aside class="sidebar" id="sidebar">` +
		`<div class="brand"><div class="brand-mark"><img src="/favicon.svg" alt="GoLLM-API"></div><div><strong>GoLLM-API</strong><small>gateway de providers free</small></div></div>` +
		`<div class="side-scroll">` + NavHTML(active) + `</div>` +
		`<div class="side-bottom"><form method="post" action="/logout"><input type="hidden" name="_token" value="` +
		html.EscapeString(csrfToken) +
		`"><button type="submit" class="btn outlined">` + icons.SVG("log-out") + `Cerrar sesión</button></form>` +
		`Diseño Material Studio.<br><span class="version">Material 3 inspired · GoLLM-API</span></div>` +
		`</aside><div class="sidebar-scrim" id="sidebarScrim" aria-hidden="true"></div>`
}

// Topbar renders the kit topbar literal: menú, eyebrow +
// título de la vista, toggle de tema y avatar con el logo.
func Topbar(title string) string {
	return `<header class="topbar"><div class="top-left">` + MenuButton +
		`<div><div class="eyebrow">Panel de administración</div><div class="top-title">` + html.EscapeString(title) + `</div></div></div>` +
		`<div class="top-actions"><button class="icon-btn" id="themeToggle" type="button" aria-label="Cambiar tema" title="Cambiar tema"><span class="icon-moon">` + icons.SVG("moon") + `</span><span class="icon-sun">` + icons.SVG("sun") + `</span></button>` +
		`<div class="avatar"><img src="/favicon.svg" alt="GoLLM-API"></div></div></header>`
}

// Page envuelve una página propia con no-store: HTML de sesión
// con CSS/JS inline, nunca se cachea (una pestaña vieja no debe
// servir el diseño ni el JS anterior).
func Page(doc string) *web.Response {
	res := web.HTML(doc)
	res.WithHeader("Cache-Control", "no-store")
	return res
}
