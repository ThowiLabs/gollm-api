package playground

import (
	"html"
	"strings"

	"app/internal/shell"
)

// page is the whole playground UI: server-rendered shell, inline
// CSS/JS, no build step and no framework. It lives at the
// top-level route /playground (not under /admin): Halogen's
// renderer treats sidebar URLs under the panel path as Inertia
// visits and renders this plain HTML page broken inside a sheet,
// while a URL outside the panel path is a plain link and navigates
// full-page. Material Studio literal (shell): mismo sidebar,
// topbar y tokens que el resto de vistas. It talks to the JSON/SSE endpoints in
// handler.go with the session cookie + CSRF header.
func page(csrfToken string) string {
	out := strings.ReplaceAll(pageHTML, "__NAV__", shell.NavHTML("playground"))
	out = strings.Replace(out, "__THEME_INIT__", shell.ThemeInit, 1)
	out = strings.Replace(out, "__SHELL_STYLE__", shell.Style, 1)
	return strings.ReplaceAll(out, "__CSRF__", html.EscapeString(csrfToken))
}

const pageHTML = `<!DOCTYPE html>
<html lang="es">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
__THEME_INIT__
<title>Playground · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
__SHELL_STYLE__
<style>
html,body{height:100%}
body{display:flex;height:100dvh;overflow:hidden;font-size:14px}
button:disabled{opacity:.38;cursor:wait}
.side-actions{padding:0 0 10px}
.side-actions #newBtn{width:100%}
#backdrop{display:none}
#backdrop.open{display:block;position:fixed;inset:0;background:#17131f66;backdrop-filter:blur(2px);z-index:19}
main.main{flex:1;display:flex;flex-direction:column;min-width:0;height:100dvh}
.topbar{flex:none}
.topbar .top-left{min-width:0}
#model{height:40px;max-width:30rem;flex:1;min-width:10rem;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:0 40px 0 14px;color:var(--on-surface);outline:none;appearance:none;background-image:url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='18' height='18' viewBox='0 0 24 24' fill='none' stroke='%2349454f' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m6 9 6 6 6-6'/%3E%3C/svg%3E");background-repeat:no-repeat;background-position:right 14px center}
[data-theme="dark"] #model{background-image:url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='18' height='18' viewBox='0 0 24 24' fill='none' stroke='%23cac4d0' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m6 9 6 6 6-6'/%3E%3C/svg%3E")}
#model:hover{background-color:var(--surface-container-highest)}
#model:focus{border:2px solid var(--primary);padding-left:13px}
.picon{width:18px;height:18px;border-radius:6px;background:var(--surface-container-lowest);padding:1px;object-fit:contain;flex:none}
#modelIcon{width:22px;height:22px;border-radius:6px}
.bubble .meta .picon{width:15px;height:15px}
#settingsBtn{position:relative;flex:none}
#settingsBtn .dot{display:none;width:7px;height:7px;border-radius:50%;background:var(--primary);position:absolute;top:6px;right:6px}
#settingsBtn.on .dot{display:block}
#settingsOverlay{display:none;position:fixed;inset:0;z-index:50;background:#17131f80;place-items:center;padding:18px}
#settingsOverlay.open{display:grid}
.settings-card{width:min(440px,100%)}
.settings-card h2{margin:0 0 8px;font-size:21px;letter-spacing:-.4px}
.settings-card .sub{color:var(--on-surface-variant);font-size:13px;margin:0 0 16px}
.settings-card .field{margin-bottom:16px}
.settings-card input[type=number]{width:8rem;height:48px;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:0 14px;color:var(--on-surface);outline:none}
.settings-card textarea{width:100%;height:94px;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:12px 14px;color:var(--on-surface);outline:none;resize:vertical}
.settings-card input[type=number]:focus,.settings-card textarea:focus{border:2px solid var(--primary);padding-left:13px}
.settings-card .hint{color:var(--on-surface-variant);font-size:11px;margin-top:6px}
.settings-actions{display:flex;gap:8px;justify-content:flex-end;margin-top:25px}
#chat{flex:1;overflow-y:auto;scroll-behavior:smooth;scrollbar-width:thin;padding:36px clamp(18px,4vw,48px) 18px}
.thread{max-width:56rem;margin:0 auto;display:flex;flex-direction:column;gap:20px}
.row{display:flex;gap:12px;align-items:flex-start;flex-wrap:nowrap}
.row.user{flex-direction:row-reverse}
.row .avatar{margin-top:2px}
.row.assistant .avatar{background:transparent}
.row.user .avatar{background:var(--tertiary-container);color:var(--on-tertiary-container)}
.bubble{max-width:min(44rem,88%);padding:13px 15px;border-radius:var(--radius);white-space:pre-wrap;word-break:break-word;overflow-wrap:anywhere;line-height:1.55}
.row.user .bubble{background:var(--primary-container);color:var(--on-primary-container);border-bottom-right-radius:5px}
.row.assistant .bubble{background:var(--surface-container-low);border:1px solid var(--outline-variant);border-bottom-left-radius:5px}
.bubble.error{background:var(--danger-bg);border:1px solid transparent;color:var(--danger)}
.bubble .meta{margin-top:10px;padding-top:8px;border-top:1px solid var(--outline-variant);color:var(--on-surface-variant);font-size:11px;white-space:normal;display:flex;gap:6px;flex-wrap:wrap;align-items:center}
.bubble .meta .dot{color:var(--primary)}
.bubble details{color:var(--on-surface-variant);font-size:13px;margin-bottom:8px;white-space:pre-wrap}
.bubble summary{cursor:pointer;color:var(--on-surface-variant);font-size:12px;font-weight:700}
.msg-col{display:flex;flex-direction:column;max-width:min(44rem,88%);min-width:0}
.msg-col .bubble{max-width:100%}
.msg-actions{display:flex;gap:2px;margin-top:5px;padding:0 4px;opacity:.62;transition:opacity .15s}
.row:hover .msg-actions,.msg-actions:focus-within{opacity:1}
.row.user .msg-actions{justify-content:flex-end}
.msg-actions button{display:inline-flex;align-items:center;justify-content:center;width:32px;height:32px;background:transparent;border:0;color:var(--on-surface-variant);border-radius:50%;padding:0}
.msg-actions button:hover{color:var(--on-surface);background:var(--surface-container-high)}
.msg-actions svg{width:16px;height:16px}
.editbox{width:min(34rem,80vw)}
.editbox textarea{width:100%;box-sizing:border-box;background:transparent;color:inherit;border:0;outline:none;padding:0;font:inherit;line-height:1.55;min-height:24px;max-height:50vh;overflow-y:auto;resize:none}
.editbox .edit-btns{display:flex;gap:8px;margin-top:8px;justify-content:flex-end}
.typing{display:inline-flex;gap:5px;padding:4px 2px}
.typing i{width:7px;height:7px;border-radius:50%;background:var(--primary);animation:blink 1.2s infinite}
.typing i:nth-child(2){animation-delay:.18s}
.typing i:nth-child(3){animation-delay:.36s}
@keyframes blink{0%,80%,100%{opacity:.25;transform:translateY(0)}40%{opacity:1;transform:translateY(-3px)}}
.hero{margin:auto;text-align:center;max-width:34rem;padding:8vh 10px 4vh;display:block}
.hero .mark{width:64px;height:64px;margin:0 auto 16px;display:block;border-radius:18px}
.hero h2{margin:0 0 9px;font-size:clamp(27px,4vw,38px);line-height:1.1;letter-spacing:-1.3px;font-weight:750}
.hero p{color:var(--on-surface-variant);margin:0 auto;font-size:14px;line-height:1.55}
.hero b{color:var(--primary)}
.composer-wrap{padding:14px clamp(18px,4vw,48px) 16px;flex:none}
.composer{max-width:56rem;margin:0 auto;display:flex;gap:10px;align-items:flex-end;background:var(--surface-container-lowest);border:1px solid var(--outline);border-radius:28px;padding:10px 10px 10px 16px;box-shadow:var(--shadow)}
.composer:focus-within{border:2px solid var(--primary);padding:9px 9px 9px 15px}
#input{flex:1;background:transparent;border:0;color:var(--on-surface);font:inherit;resize:none;min-height:26px;max-height:180px;padding:5px 0;line-height:1.5}
#input:focus{outline:none}
#input::placeholder{color:var(--on-surface-variant);opacity:.8}
#sendBtn{flex:none;width:48px;height:48px;border-radius:50%;border:0;background:var(--primary);color:var(--on-primary);display:grid;place-items:center;box-shadow:var(--shadow)}
#sendBtn:hover:not(:disabled){filter:brightness(1.06)}
#attachBtn{flex:none}
#chips{display:none;max-width:56rem;margin:0 auto 10px;gap:8px;flex-wrap:wrap}
#chips.open{display:flex}
.chip{height:auto;min-height:32px;padding:6px 8px 6px 6px;max-width:16rem;background:var(--surface-container-low)}
.chip img{width:38px;height:38px;object-fit:cover;border-radius:9px}
.chip .fic{width:38px;height:38px;border-radius:12px;background:var(--secondary-container);color:var(--on-secondary-container);display:grid;place-items:center}
.chip .nm{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.chip .sz{color:var(--on-surface-variant);font-size:11px;display:block}
.chip button{background:transparent;border:0;color:var(--on-surface-variant);padding:3px;border-radius:50%;display:grid;place-items:center}
.chip button:hover{color:var(--danger);background:var(--danger-bg)}
.chip button .lucide{width:15px;height:15px}
#attachWarn{display:none;max-width:56rem;margin:0 auto 10px}
#attachWarn.open{display:flex}
#dropOverlay{display:none;position:fixed;inset:14px;z-index:40;border:1.5px dashed var(--primary);border-radius:16px;background:color-mix(in srgb,var(--primary-container) 92%,transparent);color:var(--on-primary-container);place-items:center;font-size:19px;font-weight:700;pointer-events:none}
#dropOverlay.open{display:grid}
.bubble .imgs{display:flex;gap:8px;flex-wrap:wrap;margin-bottom:8px}
.bubble .md{display:block;white-space:normal;line-height:1.6}
.bubble .md strong{font-weight:750}
.bubble .md>*:first-child{margin-top:0}
.bubble .md>*:last-child{margin-bottom:0}
.bubble .md p{margin:.55em 0}
.bubble .md h1,.bubble .md h2,.bubble .md h3,.bubble .md h4{margin:.9em 0 .4em;line-height:1.3;letter-spacing:-.4px}
.bubble .md h1{font-size:1.35em}.bubble .md h2{font-size:1.22em}.bubble .md h3{font-size:1.1em}
.bubble .md ul,.bubble .md ol{margin:.5em 0;padding-left:1.5em}
.bubble .md li{margin:.22em 0}
.bubble .md a{color:var(--primary);text-decoration:underline;text-underline-offset:2px}
.bubble .md code{background:var(--surface-container);border:1px solid var(--outline-variant);border-radius:8px;padding:.08em .35em;font-family:ui-monospace,Consolas,monospace;font-size:.88em}
.bubble .md blockquote{margin:.6em 0;padding:.2em 0 .2em 14px;border-left:3px solid var(--primary);color:var(--on-surface-variant)}
.bubble .md hr{border:0;border-top:1px solid var(--outline-variant);margin:1em 0}
.bubble .md table{border-collapse:collapse;margin:.7em 0;display:block;overflow-x:auto;max-width:100%;font-size:12px}
.bubble .md th,.bubble .md td{border:1px solid var(--outline-variant);padding:11px 10px;text-align:left}
.bubble .md th{background:var(--surface-container);font-weight:800}
.codewrap{position:relative;margin:.7em 0}
.codewrap pre{background:#211f26;border:1px solid var(--outline-variant);border-radius:12px;padding:13px 14px;overflow-x:auto;margin:0}
.bubble .md .codewrap pre code{background:transparent;border:0;border-radius:0;padding:0;font-size:13px;line-height:1.55}
.codewrap .copy{position:absolute;top:7px;right:7px;background:var(--surface-container-high);border:1px solid var(--outline-variant);color:var(--on-surface-variant);border-radius:100px;padding:4px 10px;font-size:11px;font-weight:700}
.codewrap .copy:hover{color:var(--on-surface);background:var(--surface-container-highest)}
.codewrap .copy .lucide{width:13px;height:13px;vertical-align:-2px;margin-right:4px}
.codewrap .codelang{position:absolute;top:9px;left:13px;color:#cac4d0;font-size:10px;font-weight:800;letter-spacing:.65px;text-transform:uppercase;pointer-events:none}
.codewrap:has(.codelang) pre{padding-top:34px}
/* syntax highlighting chroma github-dark (clases, sin CDN) */
/* Background */ .bg { color: #e6edf3;  }
/* PreWrapper */ .chroma { color: #e6edf3;  -webkit-text-size-adjust: none; }
/* Error */ .chroma .err { color: #f85149 }
/* LineLink */ .chroma .lnlinks { outline: none; text-decoration: none; color: inherit }
/* LineTableTD */ .chroma .lntd { vertical-align: top; padding: 0; margin: 0; border: 0; }
/* LineTable */ .chroma .lntable { border-spacing: 0; padding: 0; margin: 0; border: 0; }
/* LineHighlight */ .chroma .hl {  -webkit-user-select: none; user-select: none; margin-right: 0.4em; padding: 0 0.4em 0 0.4em;color: #737679 }
/* LineNumbers */ .chroma .ln { white-space: pre; -webkit-user-select: none; user-select: none; margin-right: 0.4em; padding: 0 0.4em 0 0.4em;color: #6e7681 }
/* Line */ .chroma .line { display: flex; }
/* Keyword */ .chroma .k { color: #ff7b72 }
/* KeywordConstant */ .chroma .kc { color: #79c0ff }
/* KeywordDeclaration */ .chroma .kd { color: #ff7b72 }
/* KeywordNamespace */ .chroma .kn { color: #ff7b72 }
/* KeywordPseudo */ .chroma .kp { color: #79c0ff }
/* KeywordReserved */ .chroma .kr { color: #ff7b72 }
/* KeywordType */ .chroma .kt { color: #ff7b72 }
/* NameClass */ .chroma .nc { color: #f0883e; font-weight: bold }
/* NameConstant */ .chroma .no { color: #79c0ff; font-weight: bold }
/* NameDecorator */ .chroma .nd { color: #d2a8ff; font-weight: bold }
/* NameEntity */ .chroma .ni { color: #ffa657 }
/* NameException */ .chroma .ne { color: #f0883e; font-weight: bold }
/* NameLabel */ .chroma .nl { color: #79c0ff; font-weight: bold }
/* NameNamespace */ .chroma .nn { color: #ff7b72 }
/* NameProperty */ .chroma .py { color: #79c0ff }
/* NameTag */ .chroma .nt { color: #7ee787 }
/* NameVariable */ .chroma .nv { color: #79c0ff }
/* NameVariableClass */ .chroma .vc { color: #79c0ff }
/* NameVariableGlobal */ .chroma .vg { color: #79c0ff }
/* NameVariableInstance */ .chroma .vi { color: #79c0ff }
/* NameVariableMagic */ .chroma .vm { color: #79c0ff }
/* NameFunction */ .chroma .nf { color: #d2a8ff; font-weight: bold }
/* NameFunctionMagic */ .chroma .fm { color: #d2a8ff; font-weight: bold }
/* Literal */ .chroma .l { color: #a5d6ff }
/* LiteralDate */ .chroma .ld { color: #79c0ff }
/* LiteralString */ .chroma .s { color: #a5d6ff }
/* LiteralStringAffix */ .chroma .sa { color: #79c0ff }
/* LiteralStringBacktick */ .chroma .sb { color: #a5d6ff }
/* LiteralStringChar */ .chroma .sc { color: #a5d6ff }
/* LiteralStringDelimiter */ .chroma .dl { color: #79c0ff }
/* LiteralStringDoc */ .chroma .sd { color: #a5d6ff }
/* LiteralStringDouble */ .chroma .s2 { color: #a5d6ff }
/* LiteralStringEscape */ .chroma .se { color: #79c0ff }
/* LiteralStringHeredoc */ .chroma .sh { color: #79c0ff }
/* LiteralStringInterpol */ .chroma .si { color: #a5d6ff }
/* LiteralStringOther */ .chroma .sx { color: #a5d6ff }
/* LiteralStringRegex */ .chroma .sr { color: #79c0ff }
/* LiteralStringSingle */ .chroma .s1 { color: #a5d6ff }
/* LiteralStringSymbol */ .chroma .ss { color: #a5d6ff }
/* LiteralNumber */ .chroma .m { color: #a5d6ff }
/* LiteralNumberBin */ .chroma .mb { color: #a5d6ff }
/* LiteralNumberFloat */ .chroma .mf { color: #a5d6ff }
/* LiteralNumberHex */ .chroma .mh { color: #a5d6ff }
/* LiteralNumberInteger */ .chroma .mi { color: #a5d6ff }
/* LiteralNumberIntegerLong */ .chroma .il { color: #a5d6ff }
/* LiteralNumberOct */ .chroma .mo { color: #a5d6ff }
/* Operator */ .chroma .o { color: #ff7b72; font-weight: bold }
/* OperatorWord */ .chroma .ow { color: #ff7b72; font-weight: bold }
/* OperatorReserved */ .chroma .or { color: #ff7b72; font-weight: bold }
/* Comment */ .chroma .c { color: #8b949e; font-style: italic }
/* CommentHashbang */ .chroma .ch { color: #8b949e; font-style: italic }
/* CommentMultiline */ .chroma .cm { color: #8b949e; font-style: italic }
/* CommentSingle */ .chroma .c1 { color: #8b949e; font-style: italic }
/* CommentSpecial */ .chroma .cs { color: #8b949e; font-weight: bold; font-style: italic }
/* CommentPreproc */ .chroma .cp { color: #8b949e; font-weight: bold; font-style: italic }
/* CommentPreprocFile */ .chroma .cpf { color: #8b949e; font-weight: bold; font-style: italic }
/* GenericDeleted */ .chroma .gd { color: #ffa198;  font-weight: bold }
/* GenericInserted */ .chroma .gi { color: #56d364; background-color: #0f5323 }
/* GenericOutput */ .chroma .go { color: #8b949e }
/* GenericPrompt */ .chroma .gp { color: #8b949e }
/* GenericStrong */ .chroma .gs { font-weight: bold }
/* GenericSubheading */ .chroma .gu { color: #79c0ff }
/* GenericTraceback */ .chroma .gt { color: #ff7b72 }
/* GenericUnderline */ .chroma .gl { text-decoration: underline }
/* TextWhitespace */ .chroma .w { color: #6e7681 }
.bubble .imgs img{max-width:260px;max-height:260px;border-radius:12px;border:1px solid var(--outline-variant);display:block}
.composer-hint{max-width:56rem;margin:9px auto 0;text-align:center;color:var(--on-surface-variant);font-size:11px}
@media(max-width:760px){
  .topbar{padding:0 14px}
  #chat{padding:20px 14px 14px}
  .composer-wrap{padding:10px 12px 12px}
  .bubble{max-width:92%}
  .topbar .eyebrow{display:none}
}
</style>
</head>
<body class="gshell">
<aside class="sidebar" id="side">
  <div class="brand"><div class="brand-mark"><img src="/favicon.svg" alt="GoLLM-API"></div><div><strong>GoLLM-API</strong><small>gateway de providers free</small></div></div>
  <div class="side-scroll"><div class="side-actions"><button id="newBtn" class="btn filled"><svg class="lucide lucide-square-pen" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.375 2.625a1 1 0 0 1 3 3l-9.013 9.014a2 2 0 0 1-.853.505l-2.873.84a.5.5 0 0 1-.62-.62l.84-2.873a2 2 0 0 1 .506-.852z"/></svg> Nueva conversación</button></div>
  __NAV__</div>
  <div class="side-bottom"><form method="post" action="/logout"><input type="hidden" name="_token" value="__CSRF__"><button type="submit" class="btn outlined"><svg class="lucide lucide-log-out" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/></svg> Cerrar sesión</button></form>Diseño Material Studio.<br><span class="version">Material 3 inspired · GoLLM-API</span></div>
</aside>
<div class="sidebar-scrim" id="backdrop" aria-hidden="true"></div>
<main class="main">
  <header class="topbar">
    <button class="icon-btn menu-btn" id="sideBtn" type="button" aria-label="Ocultar menú lateral" aria-controls="side" aria-expanded="true" title="Ocultar o mostrar menú lateral"><svg class="lucide lucide-menu" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 6h16"/><path d="M4 12h16"/><path d="M4 18h16"/></svg></button><div><div class="eyebrow">General</div><div class="top-title">Playground</div></div>
    <img id="modelIcon" class="picon" alt="" width="22" height="22" hidden>
    <select id="model" title="Modelo"></select>
    <button class="icon-btn" id="settingsBtn" type="button" title="Ajustes de la conversación"><svg class="lucide lucide-sliders-horizontal" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 5H3"/><path d="M12 19H3"/><path d="M14 3v4"/><path d="M16 17v4"/><path d="M21 12h-9"/><path d="M21 19h-5"/><path d="M21 5h-7"/><path d="M8 10v4"/><path d="M8 12H3"/></svg> Ajustes<span class="dot" aria-hidden="true"></span></button>
    <button class="icon-btn" id="themeToggle" type="button" aria-label="Cambiar tema" title="Cambiar tema"><span class="icon-moon"><svg class="lucide lucide-moon" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"/></svg></span><span class="icon-sun"><svg class="lucide lucide-sun" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="4"/><path d="M12 2v2"/><path d="M12 20v2"/><path d="m4.93 4.93 1.41 1.41"/><path d="m17.66 17.66 1.41 1.41"/><path d="M2 12h2"/><path d="M20 12h2"/><path d="m6.34 17.66-1.41 1.41"/><path d="m19.07 4.93-1.41 1.41"/></svg></span></button>
    <div class="avatar"><img src="/favicon.svg" alt="GoLLM-API"></div>
  </header>
  <div id="settingsOverlay" role="dialog" aria-modal="true" aria-labelledby="settingsTitle">
    <div class="settings-card dialog">
      <h2 id="settingsTitle">Ajustes</h2>
      <p class="sub">Se aplican a esta conversación.</p>
      <div class="field">
        <label for="tempInput">Temperatura</label>
        <input id="tempInput" type="number" min="0" max="2" step="0.1" placeholder="def.">
        <div class="hint">Vacío = la del proveedor. 0 es determinista; 2, muy creativo.</div>
      </div>
      <div class="field">
        <label for="systemInput">System prompt</label>
        <textarea id="systemInput" placeholder="System prompt opcional para esta conversación"></textarea>
      </div>
      <div class="settings-actions">
        <button class="btn text" id="settingsCancel" type="button">Cancelar</button>
        <button class="btn filled" id="settingsSave" type="button">Guardar</button>
      </div>
    </div>
  </div>
  <div id="chat"><div class="thread" id="thread">
    <div class="hero" id="hero">
      <img class="mark" src="/favicon.svg" alt="GoLLM-API">
      <h2>¿Qué probamos?</h2>
      <p>Elige modelo — <b>auto</b> prueba primero tus favoritos ★ y salta los providers sin cuota — y escribe. Mismo routing, failover y registro que <b>/v1</b>.</p>
    </div>
  </div></div>
  <div class="composer-wrap">
    <div id="attachWarn" class="alert warning"></div>
    <div id="chips"></div>
    <form class="composer" id="composer">
      <button id="attachBtn" class="icon-btn" type="button" title="Adjuntar imágenes, PDF o archivos de texto"><svg class="lucide lucide-paperclip" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m16 6-8.414 8.586a2 2 0 0 0 2.829 2.829l8.414-8.586a4 4 0 1 0-5.657-5.657l-8.379 8.551a6 6 0 1 0 8.485 8.485l8.379-8.551"/></svg></button>
      <input id="fileInput" type="file" multiple hidden
        accept="image/png,image/jpeg,image/webp,image/gif,application/pdf,.pdf,.txt,.md,.csv,.json,.log,.go,.py,.js,.ts,.tsx,.jsx,.html,.css,.xml,.yml,.yaml,.toml,.ini,.sh,.sql,.rs,.java,.c,.cpp,.h">
      <textarea id="input" rows="1" placeholder="Escribe un mensaje…"></textarea>
      <button id="sendBtn" type="submit" title="Enviar (Enter)"><svg class="lucide lucide-arrow-up" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m5 12 7-7 7 7"/><path d="M12 19V5"/></svg></button>
    </form>
    <p class="composer-hint">Enter envía · Shift+Enter salto de línea · adjunta, arrastra o pega imágenes, PDF y archivos de texto</p>
  </div>
  <div id="dropOverlay">Suelta para adjuntar</div>
</main>
<script>
// Iconos SVG inline (nodos Lucide embebidos): el sidebar y los
// botones estáticos ya viajan como <svg> en el HTML, y los iconos
// creados por JS se sustituyen desde ICON_SVG. Sin CDN: con el
// script defer del CDN, createIcons era no-op si tardaba
// o fallaba y los iconos del sidebar desaparecían al entrar.
const ICON_SVG = {
  "pencil": "<svg class=\"lucide lucide-pencil\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z\"/><path d=\"m15 5 4 4\"/></svg>",
  "refresh-cw": "<svg class=\"lucide lucide-refresh-cw\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8\"/><path d=\"M21 3v5h-5\"/><path d=\"M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16\"/><path d=\"M8 16H3v5\"/></svg>",
  "file-type": "<svg class=\"lucide lucide-file-type\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M6 22a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h8a2.4 2.4 0 0 1 1.704.706l3.588 3.588A2.4 2.4 0 0 1 20 8v12a2 2 0 0 1-2 2z\"/><path d=\"M14 2v5a1 1 0 0 0 1 1h5\"/><path d=\"M11 18h2\"/><path d=\"M12 12v6\"/><path d=\"M9 13v-.5a.5.5 0 0 1 .5-.5h5a.5.5 0 0 1 .5.5v.5\"/></svg>",
  "file-text": "<svg class=\"lucide lucide-file-text\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M6 22a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h8a2.4 2.4 0 0 1 1.704.706l3.588 3.588A2.4 2.4 0 0 1 20 8v12a2 2 0 0 1-2 2z\"/><path d=\"M14 2v5a1 1 0 0 0 1 1h5\"/><path d=\"M10 9H8\"/><path d=\"M16 13H8\"/><path d=\"M16 17H8\"/></svg>",
  "x": "<svg class=\"lucide lucide-x\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M18 6 6 18\"/><path d=\"m6 6 12 12\"/></svg>",
  "copy": "<svg class=\"lucide lucide-copy\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><rect width=\"14\" height=\"14\" x=\"8\" y=\"8\" rx=\"2\" ry=\"2\"/><path d=\"M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2\"/></svg>",
  "check": "<svg class=\"lucide lucide-check\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M20 6 9 17l-5-5\"/></svg>"
};
function refreshIcons(){
  document.querySelectorAll("i[data-lucide]").forEach(el => {
    const svg = ICON_SVG[el.getAttribute("data-lucide")];
    if (svg) el.outerHTML = svg;
  });
}
window.addEventListener("DOMContentLoaded", refreshIcons);
const CSRF = "__CSRF__";
const $ = id => document.getElementById(id);
let conversationId = Number(localStorage.getItem("playground.conversationId") || 0) || 0;
let sending = false;
let messages = []; // transcript guardado, para editar/regenerar por índice
let attachments = [];
let settingsTemp = ""; // temperatura guardada ("" = defecto del proveedor)
let settingsSystem = ""; // system prompt guardado
function refreshSettingsDot(){
  $("settingsBtn").classList.toggle("on", settingsTemp !== "" || settingsSystem.trim() !== "");
} // {kind:"image",name,size,dataUrl} | {kind:"file",name,size,text} | {kind:"pdf",name,size,data}
const modelVision = new Map();
const modelPlatform = new Map(); // id del modelo -> plataforma (favicon del picker)
// El select nativo no admite imágenes en las opciones: el favicon
// del modelo elegido va junto al picker, y en la meta de cada
// respuesta junto al provider que sirvió.
function platformIcon(platform, cls) {
  const img = document.createElement("img");
  img.className = "picon" + (cls ? " " + cls : "");
  img.src = "/assets/platforms/" + encodeURIComponent(platform);
  img.alt = "";
  img.width = 18; img.height = 18;
  return img;
}
function updateModelIcon() {
  const platform = modelPlatform.get($("model").value);
  const icon = $("modelIcon");
  if (platform) { icon.src = "/assets/platforms/" + encodeURIComponent(platform); icon.hidden = false; }
  else icon.hidden = true; // auto: aún no hay provider
}
const MAX_IMAGE_BYTES = 1200000, MAX_TEXT_BYTES = 100000, MAX_PDF_BYTES = 10485760;

async function api(path, opts) {
  opts = opts || {};
  opts.headers = Object.assign({"X-CSRF-TOKEN": CSRF, "Content-Type": "application/json"}, opts.headers || {});
  const res = await fetch(path, opts);
  if (res.status === 401) { location.href = "/login"; throw new Error("sesión expirada"); }
  return res;
}

async function loadModels() {
  const res = await api("/playground/models");
  const data = await res.json();
  const sel = $("model");
  sel.innerHTML = "";
  const groups = new Map();
  for (const m of data.models) {
    const key = m.id === "auto" ? "" : (m.favorite ? "★ Favoritos" : (m.provider || m.platform));
    if (!groups.has(key)) {
      const g = key ? document.createElement("optgroup") : sel;
      if (key) { g.label = key; sel.appendChild(g); }
      groups.set(key, g);
    }
    const o = document.createElement("option");
    o.value = m.id;
    let label = (m.favorite ? "★ " : "") + m.displayName;
    if (m.id !== "auto") label += " · " + (m.provider || m.platform);
    if (m.stars) label += " · " + m.stars.toFixed(1) + "★";
    if (m.vision) label += " · visión";
    if (!m.hasKey && !m.id.startsWith("auto")) { label += " (sin key)"; o.disabled = true; }
    o.textContent = label;
    modelVision.set(m.id, !!m.vision);
    if (m.platform && !m.id.startsWith("auto")) modelPlatform.set(m.id, m.platform);
    groups.get(key).appendChild(o);
  }
  const saved = localStorage.getItem("playground.model");
  if (saved && [...sel.options].some(o => o.value === saved && !o.disabled)) sel.value = saved;
  else sel.value = "auto";
  updateModelIcon();
}

function scrollChat() {
  const chat = $("chat");
  chat.scrollTop = chat.scrollHeight;
}

// Markdown de respuestas: lo renderiza el servidor (goldmark +
// sanitizado) vía POST /playground/render; aquí solo se inserta el
// HTML ya seguro y se añade el botón copiar a cada bloque de código.
async function renderMarkdownInto(body, text) {
  try {
    const res = await api("/playground/render", {method: "POST", body: JSON.stringify({text: text})});
    if (!res.ok) throw new Error("HTTP " + res.status);
    const data = await res.json();
    body.classList.add("md");
    body.innerHTML = data.html;
    enhanceCodeBlocks(body);
  } catch (err) {
    body.classList.remove("md");
    body.textContent = text;
  }
}
function enhanceCodeBlocks(root) {
  root.querySelectorAll("pre").forEach(pre => {
    if (pre.parentElement.classList.contains("codewrap")) return;
    const wrap = document.createElement("div");
    wrap.className = "codewrap";
    pre.parentElement.insertBefore(wrap, pre);
    wrap.appendChild(pre);
    const lang = ((pre.closest(".codeblock") || {}).dataset || {}).lang ||
      ((pre.querySelector("code") || {}).className || "").replace("language-", "");
    if (lang) {
      const tag = document.createElement("span");
      tag.className = "codelang";
      tag.textContent = lang;
      wrap.appendChild(tag);
    }
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "copy";
    btn.innerHTML = '<i data-lucide="copy"></i>Copiar';
    btn.onclick = async () => {
      try {
        await navigator.clipboard.writeText(pre.innerText);
        btn.innerHTML = '<i data-lucide="check"></i>Copiado';
      } catch (err) {
        btn.textContent = "Error";
      }
      refreshIcons();
      setTimeout(() => { btn.innerHTML = '<i data-lucide="copy"></i>Copiar'; refreshIcons(); }, 1600);
    };
    wrap.appendChild(btn);
    refreshIcons();
  });
}

function bubble(role, content, meta, reasoning, isError, images, index, metaPlatform) {
  const hero = $("hero");
  if (hero) hero.remove();
  const row = document.createElement("div");
  row.className = "row " + role;
  const avatar = document.createElement("div");
  avatar.className = "avatar";
  if (role === "user") { avatar.textContent = "Tú"; }
  else { const im = document.createElement("img"); im.src = "/favicon.svg"; im.alt = "GoLLM-API"; avatar.appendChild(im); }
  const div = document.createElement("div");
  div.className = "bubble" + (isError ? " error" : "");
  if (reasoning) {
    const d = document.createElement("details");
    d.open = true; // razonamiento expandido por defecto
    const s = document.createElement("summary");
    s.textContent = "Razonamiento";
    d.append(s, document.createTextNode(reasoning));
    div.appendChild(d);
  }
  if (images && images.length) {
    const wrap = document.createElement("div");
    wrap.className = "imgs";
    for (const src of images) {
      const img = document.createElement("img");
      img.src = src.startsWith("attachment:")
        ? "/playground/attachments/" + src.slice("attachment:".length)
        : src;
      img.alt = "imagen adjunta";
      img.loading = "lazy";
      wrap.appendChild(img);
    }
    div.appendChild(wrap);
  }
  const body = document.createElement("span");
  body.textContent = content;
  div.appendChild(body);
  if (role === "assistant" && !isError && content) renderMarkdownInto(body, content);
  if (meta) div.appendChild(metaEl(meta, metaPlatform));
  const col = document.createElement("div");
  col.className = "msg-col";
  col.appendChild(div);
  if (index !== null && index !== undefined && conversationId && content) {
    const actions = document.createElement("div");
    actions.className = "msg-actions";
    const iconBtn = (icon, title, onclick) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.title = title;
      btn.setAttribute("aria-label", title);
      btn.innerHTML = '<i data-lucide="' + icon + '"></i>';
      btn.onclick = onclick;
      return btn;
    };
    actions.appendChild(iconBtn("copy", "Copiar mensaje", async ev => {
      const btn = ev.currentTarget;
      try { await navigator.clipboard.writeText(content); } catch (e) { return; }
      btn.innerHTML = '<i data-lucide="check"></i>';
      btn.title = "Copiado";
      refreshIcons();
      setTimeout(() => {
        btn.innerHTML = '<i data-lucide="copy"></i>';
        btn.title = "Copiar mensaje";
        refreshIcons();
      }, 1400);
    }));
    if (role === "user") {
      actions.appendChild(iconBtn("pencil",
        "Editar mensaje y reenviar (trunca la conversación desde aquí)",
        () => startEdit(row, div, body, index)));
    } else if (role === "assistant" && index === messages.length - 1 && !isError) {
      actions.appendChild(iconBtn("refresh-cw", "Regenerar la última respuesta",
        () => regenerate(row)));
    }
    col.appendChild(actions);
  }
  row.append(avatar, col);
  refreshIcons();
  $("thread").appendChild(row);
  scrollChat();
  return {div, body};
}

function metaEl(text, platform) {
  const m = document.createElement("div");
  m.className = "meta";
  text.split(" · ").forEach((part, i) => {
    if (platform && part === platform) m.appendChild(platformIcon(platform));
    if (i > 0) {
      const dot = document.createElement("span");
      dot.className = "dot";
      dot.textContent = "●";
      m.appendChild(dot);
    }
    const span = document.createElement("span");
    span.textContent = part;
    m.appendChild(span);
  });
  return m;
}

function metaText(ev) {
  const parts = [];
  if (ev.model) parts.push(ev.model);
  if (ev.platform) parts.push(ev.platform);
  if (ev.keyLabel) parts.push("key: " + ev.keyLabel);
  if (ev.latencyMs) parts.push((ev.latencyMs / 1000).toFixed(1) + " s");
  if (ev.inputTokens || ev.outputTokens) parts.push(ev.inputTokens + "→" + ev.outputTokens + " tokens");
  // tok/s de salida sobre la latencia total (incluye TTFT/failover)
  if (ev.outputTokens && ev.latencyMs) {
    const rate = ev.outputTokens / (ev.latencyMs / 1000);
    parts.push((rate >= 10 ? Math.round(rate) : rate.toFixed(1)) + " tok/s");
  }
  return parts.join(" · ");
}

async function openConversation(id) {
  const res = await api("/playground/conversations/" + id);
  if (!res.ok) return;
  const c = await res.json();
  conversationId = c.id;
  localStorage.setItem("playground.conversationId", String(c.id));
  if (c.model) { $("model").value = c.model; updateModelIcon(); }
  settingsSystem = c.systemPrompt || ""; refreshSettingsDot();
  $("thread").innerHTML = "";
  messages = c.messages || [];
  messages.forEach((m, i) => {
    bubble(m.role, m.content, m.meta ? metaText({model: m.meta.model, platform: m.meta.platform, keyLabel: m.meta.keyLabel, latencyMs: m.meta.latency, inputTokens: m.meta.inputTokens, outputTokens: m.meta.outputTokens}) : "", m.reasoning || "", !!m.isError, m.images || [], i, m.meta ? m.meta.platform : "");
  });
}

async function newConversation() {
  // Sin historial: Nueva borra la conversación anterior (con sus
  // adjuntos, en el servidor) y abre una limpia.
  if (sending) return;
  const previous = conversationId;
  conversationId = 0;
  messages = [];
  attachments = [];
  renderChips();
  localStorage.removeItem("playground.conversationId");
  $("thread").innerHTML =
    '<div class="hero" id="hero"><img class="mark" src="/favicon.svg" alt="GoLLM-API"><h2>Conversación nueva</h2>' +
    '<p>Se guarda al enviar el primer mensaje.</p></div>';
  closeSide();
  $("input").focus();
  if (previous) {
    try { await api("/playground/conversations/" + previous, {method: "DELETE"}); } catch (err) {}
  }
}

function closeSide() {
  $("side").classList.remove("open");
  $("backdrop").classList.remove("open");
}

function growInput() {
  const input = $("input");
  input.style.height = "auto";
  input.style.height = Math.min(input.scrollHeight, 180) + "px";
}

$("newBtn").onclick = newConversation;
$("sideBtn").onclick = () => {
  if (window.matchMedia("(max-width: 760px)").matches) {
    const opening = !$("side").classList.contains("open");
    $("side").classList.toggle("open", opening);
    $("backdrop").classList.toggle("open", opening);
    $("sideBtn").setAttribute("aria-expanded", String(opening));
  } else {
    document.body.classList.toggle("sidebar-hidden");
    $("sideBtn").setAttribute("aria-expanded", String(!document.body.classList.contains("sidebar-hidden")));
  }
};
$("backdrop").onclick = closeSide;
$("themeToggle").onclick = () => {
  const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
  document.documentElement.dataset.theme = next;
  try { localStorage.setItem("gollm-theme", next); } catch (err) {}
};
$("settingsBtn").onclick = () => {
  $("tempInput").value = settingsTemp;
  $("systemInput").value = settingsSystem;
  $("settingsOverlay").classList.add("open");
  $("tempInput").focus();
};
function closeSettings(){ $("settingsOverlay").classList.remove("open"); }
$("settingsCancel").onclick = closeSettings;
$("settingsOverlay").addEventListener("click", ev => {
  if (ev.target === $("settingsOverlay")) closeSettings();
});
document.addEventListener("keydown", ev => {
  if (ev.key === "Escape") closeSettings();
});
$("settingsSave").onclick = () => {
  settingsTemp = $("tempInput").value;
  settingsSystem = $("systemInput").value;
  refreshSettingsDot();
  closeSettings();
};
$("model").onchange = () => { localStorage.setItem("playground.model", $("model").value); updateModelIcon(); };
$("input").addEventListener("input", growInput);
$("input").addEventListener("keydown", ev => {
  if (ev.key === "Enter" && !ev.shiftKey) { ev.preventDefault(); $("composer").requestSubmit(); }
});


function fmtSize(n){ return n < 1024 ? n + " B" : n < 1048576 ? Math.round(n/1024) + " KB" : (n/1048576).toFixed(1) + " MB"; }

function renderChips() {
  const box = $("chips");
  box.innerHTML = "";
  box.classList.toggle("open", attachments.length > 0);
  attachments.forEach((a, i) => {
    const chip = document.createElement("div");
    chip.className = "chip";
    if (a.kind === "image") {
      const img = document.createElement("img");
      img.src = a.dataUrl;
      chip.appendChild(img);
    } else {
      const fic = document.createElement("span");
      fic.className = "fic";
      fic.innerHTML = '<i data-lucide="' + (a.kind === "pdf" ? "file-type" : "file-text") + '"></i>';
      chip.appendChild(fic);
    }
    const nm = document.createElement("span");
    nm.className = "nm";
    nm.textContent = a.name;
    const sz = document.createElement("span");
    sz.className = "sz";
    sz.textContent = fmtSize(a.size);
    nm.appendChild(sz);
    const del = document.createElement("button");
    del.type = "button";
    del.title = "Quitar";
    del.innerHTML = '<i data-lucide="x"></i>';
    del.onclick = () => { attachments.splice(i, 1); renderChips(); };
    chip.append(nm, del);
    box.appendChild(chip);
  });
  updateVisionWarn();
  refreshIcons();
}

function updateVisionWarn() {
  const warn = $("attachWarn");
  const hasImage = attachments.some(a => a.kind === "image");
  const model = $("model").value;
  let text = "";
  if (hasImage && model === "auto") {
    text = "Con imagen adjunta, auto preferirá modelos con visión entre los que tienen key.";
  } else if (hasImage && !modelVision.get(model)) {
    text = "El modelo elegido no marca visión en el catálogo: puede ignorar la imagen o fallar. Elige uno con «visión» o usa auto.";
  }
  warn.textContent = text;
  warn.classList.toggle("open", !!text);
}
$("model").addEventListener("change", updateVisionWarn);

function readAsDataUrl(file) {
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(r.result);
    r.onerror = reject;
    r.readAsDataURL(file);
  });
}

// Downscale/re-encode until the image fits the original's 1.2 MB cap,
// like the original composer.
async function fitImage(file) {
  let dataUrl = await readAsDataUrl(file);
  const approxBytes = () => Math.floor((dataUrl.length - dataUrl.indexOf(",")) * 3 / 4);
  if (approxBytes() <= MAX_IMAGE_BYTES && ["image/png","image/jpeg","image/webp","image/gif"].includes(file.type)) {
    return dataUrl;
  }
  const img = new Image();
  await new Promise((resolve, reject) => { img.onload = resolve; img.onerror = reject; img.src = dataUrl; });
  let scale = Math.min(1, 1568 / Math.max(img.width, img.height));
  for (let attempt = 0; attempt < 6; attempt++) {
    const canvas = document.createElement("canvas");
    canvas.width = Math.max(1, Math.round(img.width * scale));
    canvas.height = Math.max(1, Math.round(img.height * scale));
    canvas.getContext("2d").drawImage(img, 0, 0, canvas.width, canvas.height);
    dataUrl = canvas.toDataURL("image/jpeg", 0.85 - attempt * 0.1);
    if (approxBytes() <= MAX_IMAGE_BYTES) return dataUrl;
    scale *= 0.75;
  }
  return dataUrl;
}

const TEXT_EXT = /\.(txt|md|csv|json|log|go|py|js|ts|tsx|jsx|html|css|xml|yml|yaml|toml|ini|sh|sql|rs|java|c|cpp|h)$/i;
async function addFiles(fileList) {
  for (const file of fileList) {
    try {
      if (file.type.startsWith("image/")) {
        if (attachments.filter(a => a.kind === "image").length >= 8) {
          alert("Máximo 8 imágenes por mensaje.");
          continue;
        }
        const dataUrl = await fitImage(file);
        attachments.push({kind: "image", name: file.name || "imagen", size: file.size, dataUrl});
      } else if (file.type === "application/pdf" || /\.pdf$/i.test(file.name)) {
        if (file.size > MAX_PDF_BYTES) {
          alert(file.name + " supera " + fmtSize(MAX_PDF_BYTES) + "; no se adjuntó.");
          continue;
        }
        if (attachments.filter(a => a.kind === "pdf").length >= 4) {
          alert("Máximo 4 PDF por mensaje.");
          continue;
        }
        const buf = new Uint8Array(await file.arrayBuffer());
        let bin = "";
        for (let i = 0; i < buf.length; i += 32768) {
          bin += String.fromCharCode.apply(null, buf.subarray(i, i + 32768));
        }
        attachments.push({kind: "pdf", name: file.name, size: file.size, data: btoa(bin)});
      } else if (TEXT_EXT.test(file.name) || file.type.startsWith("text/")) {
        if (file.size > MAX_TEXT_BYTES) {
          alert(file.name + " supera " + fmtSize(MAX_TEXT_BYTES) + " de texto; no se adjuntó.");
          continue;
        }
        attachments.push({kind: "file", name: file.name, size: file.size, text: await file.text()});
      } else {
        alert(file.name + ": tipo no soportado. Adjunta imágenes (PNG/JPEG/WebP/GIF), PDF o archivos de texto.");
      }
    } catch (err) {
      alert("No se pudo adjuntar " + (file.name || "el archivo") + ": " + err.message);
    }
  }
  renderChips();
}

$("attachBtn").onclick = () => $("fileInput").click();
$("fileInput").onchange = ev => { addFiles(ev.target.files); ev.target.value = ""; };
document.addEventListener("paste", ev => {
  const files = [...(ev.clipboardData ? ev.clipboardData.files : [])];
  if (files.length) { ev.preventDefault(); addFiles(files); }
});
let dragDepth = 0;
document.addEventListener("dragenter", ev => {
  if (ev.dataTransfer && [...ev.dataTransfer.types].includes("Files")) {
    dragDepth++;
    $("dropOverlay").classList.add("open");
  }
});
document.addEventListener("dragleave", () => {
  if (--dragDepth <= 0) { dragDepth = 0; $("dropOverlay").classList.remove("open"); }
});
document.addEventListener("dragover", ev => ev.preventDefault());
document.addEventListener("drop", ev => {
  ev.preventDefault();
  dragDepth = 0;
  $("dropOverlay").classList.remove("open");
  if (ev.dataTransfer) addFiles(ev.dataTransfer.files);
});

function basePayload() {
  return {
    conversationId: conversationId,
    model: $("model").value,
    systemPrompt: settingsSystem,
    temperature: settingsTemp === "" ? null : Number(settingsTemp)
  };
}

// streamReply crea la burbuja del asistente y consume el SSE de
// /playground/chat. Lo comparten enviar, editar y regenerar; al
// terminar recarga la conversación guardada para que índices,
// meta y acciones (editar/regenerar) queden exactos.
async function streamReply(payload) {
  sending = true;
  $("sendBtn").disabled = true;
  const out = bubble("assistant", "", "", "", false);
  out.body.innerHTML = '<span class="typing"><i></i><i></i><i></i></span>';
  let text = "", reasoning = "";
  // Razonamiento en vivo, expandido por defecto (colapsable a mano).
  let reasoningBox = null, reasoningText = null;
  const showReasoning = () => {
    if (!reasoningBox) {
      reasoningBox = document.createElement("details");
      reasoningBox.open = true;
      const s = document.createElement("summary");
      s.textContent = "Razonamiento";
      reasoningText = document.createElement("span");
      reasoningBox.append(s, reasoningText);
      out.div.insertBefore(reasoningBox, out.body);
    }
    reasoningText.textContent = reasoning;
  };
  let renderTimer = null, renderSeq = 0;
  const scheduleRender = () => {
    if (renderTimer) return;
    renderTimer = setTimeout(async () => {
      renderTimer = null;
      const seq = ++renderSeq, snapshot = text;
      await renderMarkdownInto(out.body, snapshot);
      if (seq !== renderSeq) scheduleRender();
      scrollChat();
    }, 300);
  };
  try {
    const res = await api("/playground/chat", {
      method: "POST",
      body: JSON.stringify(Object.assign(basePayload(), payload))
    });
    if (!res.ok || !res.body) throw new Error("HTTP " + res.status);
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buf = "";
    for (;;) {
      const {done, value} = await reader.read();
      if (done) break;
      buf += decoder.decode(value, {stream: true});
      let idx;
      while ((idx = buf.indexOf("\n\n")) >= 0) {
        const frame = buf.slice(0, idx);
        buf = buf.slice(idx + 2);
        for (const line of frame.split("\n")) {
          if (!line.startsWith("data:")) continue;
          const event = JSON.parse(line.slice(5).trim());
          if (event.type === "start") {
            conversationId = event.conversationId;
            localStorage.setItem("playground.conversationId", String(conversationId));
          } else if (event.type === "delta") {
            text += event.content || "";
            reasoning += event.reasoning || "";
            if (reasoning) showReasoning();
            if (text) scheduleRender();
            scrollChat();
          } else if (event.type === "done") {
            renderSeq++;
            if (renderTimer) { clearTimeout(renderTimer); renderTimer = null; }
            if (text) await renderMarkdownInto(out.body, text);
            if (metaText(event)) out.div.appendChild(metaEl(metaText(event), event.platform));
          } else if (event.type === "error") {
            out.div.classList.add("error");
            out.body.classList.remove("md");
            out.body.textContent = (text ? text + "\n\n" : "") + event.message;
          }
        }
      }
    }
    if (!text && !out.div.classList.contains("error")) out.body.textContent = "(respuesta vacía)";
  } catch (err) {
    out.div.classList.add("error");
    out.body.textContent = "Error de red: " + err.message;
  } finally {
    sending = false;
    $("sendBtn").disabled = false;
    if (conversationId) await openConversation(conversationId);
    $("input").focus();
  }
}

// Editar un mensaje propio: textarea en la burbuja; al guardar se
// trunca la conversación desde ahí (DOM y servidor) y se reenvía.
// Los adjuntos de imagen del mensaje se conservan en el servidor.
function startEdit(row, div, body, index) {
  if (sending || div.querySelector(".editbox")) return;
  const original = messages[index] ? messages[index].content : body.textContent;
  // El editor ocupa el lugar del mensaje: el contenido original se
  // oculta (sin duplicado arriba como disabled ni bordes extra) y
  // Cancelar lo restaura tal cual.
  const actions = row.querySelector(".msg-actions");
  const imgs = div.querySelector(".imgs");
  body.style.display = "none";
  if (actions) actions.style.display = "none";
  const box = document.createElement("div");
  box.className = "editbox";
  const ta = document.createElement("textarea");
  ta.value = original;
  ta.rows = 1;
  const autosize = () => {
    ta.style.height = "auto";
    ta.style.height = Math.min(ta.scrollHeight, window.innerHeight / 2) + "px";
  };
  ta.addEventListener("input", autosize);
  const btns = document.createElement("div");
  btns.className = "edit-btns";
  const cancel = document.createElement("button");
  cancel.type = "button";
  cancel.textContent = "Cancelar";
  cancel.onclick = () => {
    box.remove();
    body.style.display = "";
    if (actions) actions.style.display = "";
  };
  const save = document.createElement("button");
  save.type = "button";
  save.className = "btn filled";
  save.textContent = "Guardar y reenviar";
  save.onclick = async () => {
    const content = ta.value.trim();
    if (!content && !(messages[index] && messages[index].images && messages[index].images.length)) {
      alert("El mensaje no puede quedar vacío.");
      return;
    }
    if (index < messages.length - 1 &&
        !confirm("Editar truncará la conversación desde este mensaje. ¿Seguir?")) return;
    box.remove();
    if (actions) actions.remove();
    body.style.display = "";
    body.textContent = content;
    while (row.nextSibling) row.nextSibling.remove();
    messages = messages.slice(0, index + 1);
    if (messages[index]) messages[index].content = content;
    await streamReply({content: content, editIndex: index});
  };
  btns.append(cancel, save);
  box.append(ta, btns);
  div.insertBefore(box, body);
  autosize();
  ta.focus();
  ta.setSelectionRange(ta.value.length, ta.value.length);
}

// Regenerar: misma historia, nueva respuesta que reemplaza la
// última del asistente sin duplicar el historial.
async function regenerate(row) {
  if (sending) return;
  row.remove();
  messages = messages.slice(0, -1);
  await streamReply({regenerate: true});
}

$("composer").onsubmit = async ev => {
  ev.preventDefault();
  if (sending) return;
  const content = $("input").value.trim();
  if (!content && !attachments.length) return;
  const sentImages = attachments.filter(a => a.kind === "image").map(a => a.dataUrl);
  const sentFiles = attachments.filter(a => a.kind === "file").map(a => ({name: a.name, content: a.text}));
  const sentPdfs = attachments.filter(a => a.kind === "pdf").map(a => ({name: a.name, data: a.data}));
  $("input").value = "";
  growInput();
  bubble("user", content, "", "", false, sentImages);
  attachments = [];
  renderChips();
  await streamReply({content: content, images: sentImages, files: sentFiles, pdfs: sentPdfs});
};


(async () => {
  await loadModels();
  if (conversationId) openConversation(conversationId);
  $("input").focus();
})();
</script>
</body>
</html>
`
