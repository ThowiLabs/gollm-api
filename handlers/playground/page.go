package playground

import (
	"html"
	"strings"

	"app/internal/icons"
	"app/internal/shell"
)

// page is the whole playground UI: server-rendered shell, inline
// CSS/JS, no build step and no framework. It lives at the
// top-level route /playground (not under /admin): Halogen's
// renderer treats sidebar URLs under the panel path as Inertia
// visits and renders this plain HTML page broken inside a sheet,
// while a URL outside the panel path is a plain link and navigates
// full-page. Dark theme with the panel's lime accent, so it reads
// as part of the product. It talks to the JSON/SSE endpoints in
// handler.go with the session cookie + CSRF header.
func page(csrfToken string) string {
	var nav strings.Builder
	for _, it := range shell.Items {
		cls, current := "", ""
		if it.Key == "playground" {
			cls, current = ` class="active"`, ` aria-current="page"`
		}
		nav.WriteString(`<a href="` + it.URL + `" title="` + it.Label + `"` + cls + current + `>` + icons.SVG(it.Icon) + `<span class="pg-label">` + it.Label + `</span></a>`)
	}
	out := strings.ReplaceAll(pageHTML, "__NAV__", nav.String())
	return strings.ReplaceAll(out, "__CSRF__", html.EscapeString(csrfToken))
}

const pageHTML = `<!DOCTYPE html>
<html lang="es">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Playground · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<style>
:root{
  color-scheme:dark;
  --bg:#0a0c0a; --panel:#10130f; --panel2:#151a14; --line:#232a20;
  --text:#e8ede4; --muted:#9aa695; --faint:#6b7567;
  --lime:#a3e635; --lime-dim:#65a30d; --lime-ink:#16210a;
  --user:#1d2b12; --user-line:#36521c;
  --err-bg:#2b1416; --err-line:#6e2430; --err-text:#ffb4c0;
  --radius:14px;
}
*{box-sizing:border-box}
[hidden]{display:none!important}
html,body{height:100%}
body{
  margin:0; display:flex; background:var(--bg); color:var(--text);
  font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,Inter,Arial,sans-serif;
  font-size:15px; line-height:1.55; -webkit-font-smoothing:antialiased;
}
button{font:inherit; cursor:pointer}
button:disabled{opacity:.45; cursor:wait}
:focus-visible{outline:2px solid var(--lime-dim); outline-offset:2px}

/* ---------- sidebar ---------- */
aside{
  width:248px; transition:width .2s ease; flex:none; display:flex; flex-direction:column;
  height:100dvh; min-height:0;
  background:var(--panel); border-right:1px solid var(--line);
}
.brand{padding:18px 18px 12px; display:flex; align-items:center; gap:10px}
.brand .mark{width:32px; height:32px; flex:none; display:block}
.logo-toggle{position:relative; width:32px; height:32px; flex:none; padding:0; border:0; border-radius:9px; background:transparent; cursor:pointer}
.logo-toggle .mark{transition:opacity .15s ease}
.logo-icon{position:absolute; inset:0; display:grid; place-items:center; border-radius:9px; background:var(--panel2); color:var(--lime); opacity:0; transition:opacity .15s ease; pointer-events:none}
.logo-icon .lucide{width:19px; height:19px}
.logo-toggle:hover .logo-icon,.logo-toggle:focus-visible .logo-icon{opacity:1}
.logo-toggle:hover .mark,.logo-toggle:focus-visible .mark{opacity:.12}
.brand .name{font-weight:700; letter-spacing:.01em}
.brand .sub{color:var(--muted); font-size:12.5px}
.nav{padding:6px 12px 12px; display:flex; flex-direction:column; gap:2px;
  flex:1; min-height:0; overflow-y:auto; scrollbar-width:none}
.nav::-webkit-scrollbar{display:none}
.side-actions{padding:4px 12px 10px}
.side-actions #newBtn{width:100%; margin:0}
.nav a{
  color:var(--muted); text-decoration:none; padding:8px 10px; border-radius:9px;
  font-size:14px; display:flex; gap:9px; align-items:center;
}
.nav a:hover{background:var(--panel2); color:var(--text)}
.nav a.active{background:var(--panel2); color:var(--lime); font-weight:600}
.side-head{padding:10px 18px 8px; display:flex; align-items:center; justify-content:space-between}
.side-head span{font-size:12px; text-transform:uppercase; letter-spacing:.08em; color:var(--faint); font-weight:700}
#newBtn{
  padding:10px 12px; border:0; border-radius:11px;
  background:var(--lime); color:var(--lime-ink); font-weight:700; font-size:14px;
}
#newBtn:hover{background:#b6f04d}
#convs{overflow-y:auto; padding:2px 10px 14px; flex:1; scrollbar-width:thin}
.conv{
  display:flex; gap:6px; align-items:flex-start; width:100%; text-align:left;
  background:transparent; color:var(--text); border:1px solid transparent;
  border-radius:11px; padding:9px 10px; font-size:14px;
}
.conv:hover{background:var(--panel2)}
.conv.active{background:var(--panel2); border-color:var(--line)}
.conv .t{flex:1; min-width:0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap}
.conv .meta{display:block; color:var(--faint); font-size:12px; margin-top:2px;
  overflow:hidden; text-overflow:ellipsis; white-space:nowrap}
.conv .del,.conv .ren{background:transparent; border:0; color:var(--faint); padding:2px 5px; border-radius:6px}
.conv .del:hover{color:var(--err-text); background:var(--err-bg)}
.conv .ren:hover{color:var(--lime); background:var(--panel)}
.conv .ren .lucide,.conv .del .lucide{width:15px;height:15px}
.empty{color:var(--muted); font-size:13.5px; padding:12px 10px; line-height:1.6}
.side-foot{padding:12px; border-top:1px solid var(--line)}
.side-foot form{margin:0}
.logout-btn{width:100%;justify-content:center}
#backdrop{display:none}

/* ---------- main ---------- */
main{flex:1; display:flex; flex-direction:column; min-width:0; background:
  radial-gradient(900px 420px at 70% -10%, rgba(163,230,53,.07), transparent 60%), var(--bg)}
.toolbar{
  display:flex; gap:10px; align-items:center; flex-wrap:wrap;
  padding:12px 20px; border-bottom:1px solid var(--line);
  background:rgba(16,19,15,.85); backdrop-filter:blur(6px);
}
.toolbar .title{font-weight:700; font-size:16px; margin-right:2px}
.ghost{
  background:transparent; border:1px solid var(--line); color:var(--muted);
  border-radius:10px; padding:8px 12px; font-size:13.5px; font-weight:600;
}
.ghost:hover{color:var(--text); border-color:#33402c; background:var(--panel2)}
.ghost.on{color:var(--lime); border-color:var(--user-line)}
#sideBtn{display:none;flex:none}
@media(min-width:861px){
  body.collapsed aside{width:68px}
  body.collapsed .pg-label,body.collapsed .brand-text{display:none}
  body.collapsed .brand{justify-content:center;padding:18px 0 12px}
  body.collapsed .nav a{justify-content:center;padding:9px 0}
  body.collapsed #newBtn,body.collapsed .logout-btn{justify-content:center;padding-left:0;padding-right:0}
}
select,input[type=number]{
  background:var(--panel2); color:var(--text); border:1px solid var(--line);
  border-radius:10px; padding:8px 10px; font:inherit; font-size:14px;
}
select:hover,input[type=number]:hover{border-color:#33402c}
.model-picker{position:relative; flex:1; min-width:12rem; max-width:30rem}
#modelBtn{width:100%; display:flex; align-items:center; gap:8px; text-align:left;
  background:var(--panel2); color:var(--text); border:1px solid var(--line);
  border-radius:10px; padding:8px 10px; font:inherit; font-size:14px}
#modelBtn:hover{border-color:#33402c}
#modelBtnLabel{flex:1; min-width:0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap}
#modelBtn .lucide{width:16px; height:16px; flex:none; color:var(--muted)}
#modelPanel{position:absolute; top:calc(100% + 6px); left:0; z-index:60;
  width:min(26rem,90vw); background:var(--panel); border:1px solid var(--line);
  border-radius:14px; box-shadow:0 24px 70px rgba(0,0,0,.55); padding:10px}
#modelSearch{width:100%; box-sizing:border-box; background:var(--panel2); color:var(--text);
  border:1px solid var(--line); border-radius:10px; padding:9px 11px; font:inherit; font-size:14px}
#modelList{margin-top:8px; max-height:22rem; overflow-y:auto; scrollbar-width:thin}
.model-group{padding:8px 8px 4px; font-size:11.5px; font-weight:700; letter-spacing:.06em;
  text-transform:uppercase; color:var(--faint)}
.model-item{width:100%; display:flex; align-items:center; gap:8px; text-align:left;
  background:transparent; border:0; border-radius:9px; padding:8px; color:var(--text); font-size:13.5px}
.model-item:hover:not(:disabled){background:var(--panel2)}
.model-item.selected{background:var(--user); color:var(--lime)}
.model-item:disabled{opacity:.45; cursor:not-allowed}
.model-item .lbl{flex:1; min-width:0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap}
.model-meta{display:flex; align-items:center; gap:6px; flex:none; color:var(--muted); font-size:12px}
.model-meta .lucide{width:15px; height:15px; color:var(--lime)}
.model-meta .ctx{border:1px solid var(--line); border-radius:999px; padding:1px 7px; white-space:nowrap}
.model-item.selected .model-meta{color:inherit}
.model-empty{padding:12px 8px; color:var(--muted); font-size:13.5px}
/* Favicon del provider (embebido, /assets/platforms/): chip claro
   para que las marcas negras se vean sobre el fondo oscuro. */
.picon{width:18px; height:18px; border-radius:4px; background:#f4f4f0;
  padding:1px; object-fit:contain; flex:none}
#modelIcon{width:22px; height:22px; border-radius:6px}
.bubble .meta .picon{width:15px; height:15px}
label{font-size:13px; color:var(--muted); display:flex; gap:7px; align-items:center}
#settingsBtn{flex:none}
#settingsBtn .dot{display:none; width:7px; height:7px; border-radius:50%; background:var(--lime)}
#settingsBtn.on .dot{display:inline-block}
#settingsOverlay{display:none; position:fixed; inset:0; z-index:50;
  background:rgba(5,7,5,.66); backdrop-filter:blur(3px);
  align-items:center; justify-content:center; padding:18px}
#settingsOverlay.open{display:flex}
.settings-card{width:min(30rem,100%); background:var(--panel);
  border:1px solid var(--line); border-radius:16px; padding:20px;
  box-shadow:0 24px 70px rgba(0,0,0,.55)}
.settings-card h2{margin:0 0 4px; font-size:17px}
.settings-card .sub{color:var(--muted); font-size:13.5px; margin:0 0 16px}
.settings-card label{display:block; font-size:13px; color:var(--muted);
  font-weight:600; margin:0 0 6px}
.settings-card .field{margin-bottom:16px}
.settings-card input[type=number]{width:8rem}
.settings-card textarea{
  width:100%; display:block; background:var(--panel2); color:var(--text);
  border:1px solid var(--line); border-radius:12px; padding:11px 13px;
  min-height:6rem; resize:vertical; font:inherit;
}
.settings-card .hint{color:var(--faint); font-size:12.5px; margin-top:6px}
.settings-actions{display:flex; gap:10px; justify-content:flex-end; margin-top:4px}
.settings-actions .save{background:var(--lime); color:var(--lime-ink);
  border:0; border-radius:10px; padding:9px 18px; font-weight:700}
.settings-actions .save:hover{background:#b6f04d}

/* ---------- messages ---------- */
#chat{flex:1; overflow-y:auto; scroll-behavior:smooth; scrollbar-width:thin; padding:28px 20px 18px}
.thread{max-width:56rem; margin:0 auto; display:flex; flex-direction:column; gap:20px}
.row{display:flex; gap:12px; align-items:flex-start}
.row.user{flex-direction:row-reverse}
.avatar{
  width:30px; height:30px; border-radius:50%; flex:none; display:grid; place-items:center;
  font-size:12px; font-weight:800; margin-top:2px;
}
.row.assistant .avatar{background:transparent}
.avatar img{width:100%; height:100%; display:block}
.row.user .avatar{background:#2a3324; color:var(--lime); border:1px solid var(--user-line)}
.bubble{
  max-width:min(44rem,88%); padding:12px 16px; border-radius:var(--radius);
  white-space:pre-wrap; word-break:break-word; overflow-wrap:anywhere;
}
.row.user .bubble{background:var(--user); border:1px solid var(--user-line); border-bottom-right-radius:5px}
.row.assistant .bubble{background:var(--panel2); border:1px solid var(--line); border-bottom-left-radius:5px}
.bubble.error{background:var(--err-bg); border-color:var(--err-line); color:var(--err-text)}
.bubble .meta{
  margin-top:10px; padding-top:8px; border-top:1px solid var(--line);
  color:var(--faint); font-size:12px; white-space:normal;
  display:flex; gap:6px; flex-wrap:wrap; align-items:center;
}
.bubble .meta .dot{color:var(--lime-dim)}
.bubble details{color:var(--muted); font-size:13.5px; margin-bottom:8px; white-space:pre-wrap}
.bubble summary{cursor:pointer; color:var(--faint); font-size:12.5px; font-weight:600}
.msg-col{display:flex; flex-direction:column; max-width:min(44rem,88%); min-width:0}
.msg-col .bubble{max-width:100%}
.msg-actions{display:flex; gap:6px; margin-top:7px; padding:0 2px; opacity:1}
.row.user .msg-actions{justify-content:flex-end}
.msg-actions button{display:inline-flex; align-items:center; justify-content:center;
  width:34px; height:34px; background:var(--panel2); border:1px solid var(--user-line); color:var(--text);
  border-radius:9px; padding:0; cursor:pointer; box-shadow:0 2px 8px rgba(0,0,0,.35)}
.msg-actions button:hover{color:var(--lime-ink); background:var(--lime); border-color:var(--lime)}
.msg-actions button:focus-visible{outline:2px solid var(--lime); outline-offset:2px}
.msg-actions svg{width:17px; height:17px}
.editbox{width:min(34rem,80vw)}
.editbox textarea{width:100%; box-sizing:border-box; background:transparent; color:var(--text);
  border:0; outline:none; padding:0; font:inherit; line-height:1.55;
  min-height:24px; max-height:50vh; overflow-y:auto; resize:none}
.editbox .edit-btns{display:flex; gap:8px; margin-top:8px; justify-content:flex-end}
.editbox button{border-radius:9px; padding:6px 13px; font-size:13px; cursor:pointer;
  border:1px solid var(--line); background:transparent; color:var(--muted)}
.editbox button.save{background:var(--lime); border-color:var(--lime); color:var(--lime-ink); font-weight:700}
.typing{display:inline-flex; gap:5px; padding:4px 2px}
.typing i{width:7px; height:7px; border-radius:50%; background:var(--lime-dim);
  animation:blink 1.2s infinite}
.typing i:nth-child(2){animation-delay:.18s}
.typing i:nth-child(3){animation-delay:.36s}
@keyframes blink{0%,80%,100%{opacity:.25; transform:translateY(0)}40%{opacity:1; transform:translateY(-3px)}}
.hero{margin:auto; text-align:center; max-width:34rem; padding:8vh 10px 4vh}
.hero .mark{width:64px; height:64px; margin:0 auto 16px; display:block}
.hero h2{margin:0 0 8px; font-size:24px; letter-spacing:-.01em}
.hero p{color:var(--muted); margin:0; line-height:1.65}
.hero b{color:var(--lime)}

/* ---------- composer ---------- */
.composer-wrap{padding:14px 20px 16px}
.composer{
  max-width:56rem; margin:0 auto; display:flex; gap:10px; align-items:flex-end;
  background:var(--panel2); border:1px solid var(--line); border-radius:18px;
  padding:10px 10px 10px 16px; box-shadow:0 10px 34px rgba(0,0,0,.38);
}
.composer:focus-within{border-color:var(--lime-dim)}
#input{
  flex:1; background:transparent; border:0; color:var(--text); font:inherit;
  resize:none; min-height:26px; max-height:180px; padding:5px 0; line-height:1.5;
}
#input:focus{outline:none}
#input::placeholder{color:var(--faint)}
#sendBtn{
  flex:none; width:40px; height:40px; border-radius:50%; border:0;
  background:var(--lime); color:var(--lime-ink); font-size:18px; font-weight:800;
  display:grid; place-items:center;
}
#sendBtn:hover:not(:disabled){background:#b6f04d}
.lucide{width:18px;height:18px;flex:none}
.nav a .lucide{width:17px;height:17px}
#newBtn{display:flex;align-items:center;justify-content:center;gap:8px}
.ghost{display:inline-flex;align-items:center;gap:7px}
.ghost .lucide{width:16px;height:16px}
#sendBtn .lucide{width:19px;height:19px}
#attachBtn{flex:none;width:40px;height:40px;border-radius:50%;border:1px solid var(--line);
  background:transparent;color:var(--muted);display:grid;place-items:center}
#attachBtn:hover{color:var(--lime);border-color:var(--user-line);background:var(--panel)}
#chips{display:none;max-width:56rem;margin:0 auto 10px;gap:8px;flex-wrap:wrap}
#chips.open{display:flex}
.chip{display:flex;align-items:center;gap:8px;background:var(--panel2);border:1px solid var(--line);
  border-radius:12px;padding:6px 8px 6px 6px;font-size:13px;max-width:16rem}
.chip img{width:38px;height:38px;object-fit:cover;border-radius:8px}
.chip .fic{width:38px;height:38px;border-radius:8px;background:var(--panel);display:grid;place-items:center;color:var(--lime)}
.chip .nm{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.chip .sz{color:var(--faint);font-size:11.5px;display:block}
.chip button{background:transparent;border:0;color:var(--faint);padding:3px;border-radius:6px;display:grid;place-items:center}
.chip button:hover{color:var(--err-text);background:var(--err-bg)}
.chip button .lucide{width:15px;height:15px}
.codewrap .copy .lucide{width:13px;height:13px;vertical-align:-2px;margin-right:4px}
.msg-actions .lucide{width:17px;height:17px}
#attachWarn{display:none;max-width:56rem;margin:0 auto 10px;padding:9px 13px;border-radius:11px;
  background:#2a2410;border:1px solid #5c4d16;color:#f5d67b;font-size:13.5px}
#attachWarn.open{display:block}
#dropOverlay{display:none;position:fixed;inset:14px;z-index:40;border:2px dashed var(--lime-dim);
  border-radius:22px;background:rgba(10,14,8,.88);place-items:center;color:var(--lime);
  font-size:19px;font-weight:700;pointer-events:none}
#dropOverlay.open{display:grid}
.bubble .imgs{display:flex;gap:8px;flex-wrap:wrap;margin-bottom:8px}
/* markdown en burbujas assistant (render del servidor, sanitizado) */
.bubble .md{display:block;white-space:normal;line-height:1.6}
.bubble .md strong{color:#fff;font-weight:750}
.bubble .md>*:first-child{margin-top:0}
.bubble .md>*:last-child{margin-bottom:0}
.bubble .md p{margin:.55em 0}
.bubble .md h1,.bubble .md h2,.bubble .md h3,.bubble .md h4{margin:.9em 0 .4em;line-height:1.3}
.bubble .md h1{font-size:1.35em}.bubble .md h2{font-size:1.22em}.bubble .md h3{font-size:1.1em}
.bubble .md ul,.bubble .md ol{margin:.5em 0;padding-left:1.5em}
.bubble .md li{margin:.22em 0}
.bubble .md a{color:var(--lime);text-decoration:underline;text-underline-offset:2px}
.bubble .md code{background:rgba(163,230,53,.1);border:1px solid var(--line);border-radius:6px;
  padding:.08em .35em;font-family:ui-monospace,Consolas,monospace;font-size:.88em}
.bubble .md blockquote{margin:.6em 0;padding:.2em 0 .2em 14px;border-left:3px solid var(--lime-dim);color:var(--muted)}
.bubble .md hr{border:0;border-top:1px solid var(--line);margin:1em 0}
.bubble .md table{border-collapse:collapse;margin:.7em 0;display:block;overflow-x:auto;max-width:100%}
.bubble .md th,.bubble .md td{border:1px solid var(--line);padding:6px 10px;text-align:left}
.bubble .md th{background:var(--panel);font-weight:700}
.codewrap{position:relative;margin:.7em 0}
.codewrap pre{background:#0b0e0a;border:1px solid var(--line);border-radius:11px;
  padding:13px 14px;overflow-x:auto;margin:0}
/* especificidad mayor que .bubble .md code: si no, el borde/fondo de
   código inline se filtra al bloque y pinta píldoras en líneas vacías */
.bubble .md .codewrap pre code{background:transparent;border:0;border-radius:0;padding:0;font-size:13px;line-height:1.55}
.codewrap .copy{position:absolute;top:7px;right:7px;background:var(--panel2);border:1px solid var(--line);
  color:var(--muted);border-radius:8px;padding:4px 10px;font-size:12px;font-weight:600}
.codewrap .copy:hover{color:var(--lime);border-color:var(--user-line)}
.codewrap .codelang{position:absolute;top:9px;left:13px;color:var(--faint);
  font-size:11px;font-weight:700;letter-spacing:.06em;text-transform:uppercase;pointer-events:none}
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
.bubble .imgs img{max-width:260px;max-height:260px;border-radius:11px;border:1px solid var(--line);display:block}
.composer-hint{max-width:56rem; margin:9px auto 0; text-align:center; color:var(--faint); font-size:12px}

@media(max-width:820px){
  aside{position:fixed; inset:0 auto 0 0; z-index:30; transform:translateX(-102%);
    transition:transform .22s ease; box-shadow:24px 0 60px rgba(0,0,0,.5)}
  aside.open{transform:none}
  #backdrop.open{display:block; position:fixed; inset:0; z-index:25; background:rgba(0,0,0,.55)}
  #sideBtn{display:inline-block}
  .toolbar{padding:10px 14px}
  #chat{padding:20px 14px 14px}
  .composer-wrap{padding:10px 12px 12px}
  .bubble{max-width:92%}
}
</style>
</head>
<body>
<script>try{if(localStorage.getItem("gollm-sidebar")==="collapsed")document.body.classList.add("collapsed");}catch(e){}</script>
<aside id="side">
  <div class="brand">
    <button type="button" class="logo-toggle" id="logoBtn" title="Ocultar menú" aria-label="Ocultar o mostrar el menú" aria-expanded="true" aria-controls="side"><img class="mark" src="/favicon.svg" alt=""><span class="logo-icon" aria-hidden="true"><svg class="lucide lucide-panel-left" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="18" height="18" x="3" y="3" rx="2"/><path d="M9 3v18"/></svg></span></button>
    <div class="brand-text">
      <div class="name">GoLLM-API</div>
      <div class="sub">gateway de providers free</div>
    </div>
  </div>
  <div class="side-actions"><button id="newBtn"><svg class="lucide lucide-square-pen" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.375 2.625a1 1 0 0 1 3 3l-9.013 9.014a2 2 0 0 1-.853.505l-2.873.84a.5.5 0 0 1-.62-.62l.84-2.873a2 2 0 0 1 .506-.852z"/></svg> <span class="pg-label">Nueva conversación</span></button></div>
  <nav class="nav" aria-label="Principal">__NAV__</nav>
  <div class="side-foot"><form method="post" action="/logout"><input type="hidden" name="_token" value="__CSRF__"><button type="submit" class="ghost logout-btn" title="Cerrar sesión"><svg class="lucide lucide-log-out" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/></svg> <span class="pg-label">Cerrar sesión</span></button></form></div>
</aside>
<div id="backdrop"></div>
<main>
  <div class="toolbar">
    <button class="ghost" id="sideBtn" type="button" title="Ocultar menú" aria-label="Ocultar o mostrar el menú" aria-expanded="true" aria-controls="side"><svg class="lucide lucide-panel-left" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="18" height="18" x="3" y="3" rx="2"/><path d="M9 3v18"/></svg></button>
    <span class="title">Playground</span>
    <div class="model-picker" id="modelPicker">
      <button type="button" id="modelBtn" aria-haspopup="listbox" aria-expanded="false" aria-controls="modelPanel" title="Modelo">
        <img id="modelIcon" class="picon" alt="" width="22" height="22" hidden>
        <span id="modelBtnLabel">Auto</span>
        <svg class="lucide lucide-chevron-down" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>
      </button>
      <div id="modelPanel" hidden>
        <input type="search" id="modelSearch" placeholder="Buscar modelo o provider…" aria-label="Buscar modelo o provider" autocomplete="off" data-bwignore="true" data-lpignore="true">
        <div id="modelList" role="listbox" aria-label="Modelos"></div>
      </div>
      <select id="model" title="Modelo" hidden aria-hidden="true" tabindex="-1"></select>
    </div>
    <button class="ghost" id="settingsBtn" type="button" title="Ajustes de la conversación"><svg class="lucide lucide-sliders-horizontal" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 5H3"/><path d="M12 19H3"/><path d="M14 3v4"/><path d="M16 17v4"/><path d="M21 12h-9"/><path d="M21 19h-5"/><path d="M21 5h-7"/><path d="M8 10v4"/><path d="M8 12H3"/></svg> Ajustes<span class="dot" aria-hidden="true"></span></button>
  </div>
  <div id="settingsOverlay" role="dialog" aria-modal="true" aria-labelledby="settingsTitle">
    <div class="settings-card">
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
        <button class="ghost" id="settingsCancel" type="button">Cancelar</button>
        <button class="save" id="settingsSave" type="button">Guardar</button>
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
    <div id="attachWarn"></div>
    <div id="chips"></div>
    <form class="composer" id="composer">
      <button id="attachBtn" type="button" title="Adjuntar imágenes, PDF o archivos de texto"><svg class="lucide lucide-paperclip" xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m16 6-8.414 8.586a2 2 0 0 0 2.829 2.829l8.414-8.586a4 4 0 1 0-5.657-5.657l-8.379 8.551a6 6 0 1 0 8.485 8.485l8.379-8.551"/></svg></button>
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
  "eye": "<svg class=\"lucide lucide-eye\" xmlns=\"http://www.w3.org/2000/svg\" width=\"24\" height=\"24\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"2\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0\"/><circle cx=\"12\" cy=\"12\" r=\"3\"/></svg>",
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
const modelIcon = new Map(); // id del modelo -> URL del favicon (descargado en custom, embebido en el resto)
const modelLabels = new Map(); // id del modelo -> etiqueta del botón
let allModels = [];
function platformIcon(platform, cls) {
  const img = document.createElement("img");
  img.className = "picon" + (cls ? " " + cls : "");
  img.src = "/assets/platforms/" + encodeURIComponent(platform);
  img.alt = "";
  img.width = 18; img.height = 18;
  return img;
}
function iconImg(src, cls) {
  const img = document.createElement("img");
  img.className = "picon" + (cls ? " " + cls : "");
  img.src = src;
  img.alt = "";
  img.width = 18; img.height = 18;
  return img;
}
function updateModelIcon() {
  const iconUrl = modelIcon.get($("model").value);
  const icon = $("modelIcon");
  if (iconUrl) { icon.src = iconUrl; icon.hidden = false; }
  else icon.hidden = true; // auto: aún no hay provider
  $("modelBtnLabel").textContent = modelLabels.get($("model").value) || $("model").value || "Auto";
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
  allModels = data.models || [];
  const sel = $("model");
  sel.innerHTML = "";
  modelLabels.clear();
  modelIcon.clear();
  for (const m of allModels) {
    const o = document.createElement("option");
    o.value = m.id;
    let label = (m.favorite ? "★ " : "") + m.displayName;
    if (m.id !== "auto") label += " · " + (m.provider || m.platform);
    if (m.stars) label += " · " + m.stars.toFixed(1) + "★";
    if (!m.hasKey && !m.id.startsWith("auto")) { label += " (sin key)"; o.disabled = true; }
    o.textContent = label;
    modelLabels.set(m.id, label);
    modelVision.set(m.id, !!m.vision);
    if (m.iconUrl) modelIcon.set(m.id, m.iconUrl);
    sel.appendChild(o);
  }
  const saved = localStorage.getItem("playground.model");
  if (saved && [...sel.options].some(o => o.value === saved && !o.disabled)) sel.value = saved;
  else sel.value = "auto";
  renderModelList();
  updateModelIcon();
  filtrarModelos();
}
// dropdown-modelo:inicio
// Selector propio: el buscador vive DENTRO del panel que se abre
// (antes era un input al lado del select en la barra, mal diseño
// según el dueño). El <select> oculto queda solo como estado:
// todo el código sigue leyendo $("model").value.
function formatContext(n) {
  if (!n || n <= 0) return "";
  if (n >= 1000000) { const v = n / 1000000; return (v >= 10 ? Math.round(v) : Math.round(v * 10) / 10) + "M"; }
  if (n >= 1000) return Math.round(n / 1000) + "k";
  return String(n);
}
function renderModelList() {
  const list = $("modelList");
  list.innerHTML = "";
  const autos = allModels.filter(m => m.id.startsWith("auto"));
  const resto = allModels.filter(m => !m.id.startsWith("auto"));
  const groups = new Map();
  if (autos.length) groups.set("Auto", autos);
  for (const m of resto) {
    const key = m.favorite ? "★ Favoritos" : (m.provider || m.platform);
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(m);
  }
  for (const [key, items] of groups) {
    const head = document.createElement("div");
    head.className = "model-group";
    head.textContent = key;
    list.appendChild(head);
    for (const m of items) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "model-item" + (m.id === $("model").value ? " selected" : "");
      btn.dataset.value = m.id;
      btn.dataset.search = ((modelLabels.get(m.id) || m.id) + " " + m.id + " " + (m.provider || "") + " " + (m.platform || "") + (m.vision ? " vision ojo" : "") + " " + formatContext(m.contextWindow)).toLowerCase();
      btn.setAttribute("role", "option");
      btn.setAttribute("aria-selected", m.id === $("model").value ? "true" : "false");
      if (!m.hasKey && !m.id.startsWith("auto")) btn.disabled = true;
      if (m.iconUrl) btn.appendChild(iconImg(m.iconUrl));
      const lbl = document.createElement("span");
      lbl.className = "lbl";
      lbl.textContent = modelLabels.get(m.id) || m.id;
      btn.appendChild(lbl);
      const ctx = formatContext(m.contextWindow);
      if (m.vision || ctx) {
        const meta = document.createElement("span");
        meta.className = "model-meta";
        meta.title = [m.vision ? "Visión" : "", ctx ? "Contexto máximo " + ctx + " tokens" : ""].filter(Boolean).join(" · ");
        if (m.vision) meta.innerHTML = ICON_SVG["eye"] || "";
        if (ctx) { const c = document.createElement("span"); c.className = "ctx"; c.textContent = ctx; meta.appendChild(c); }
        btn.appendChild(meta);
      }
      btn.addEventListener("click", () => chooseModel(m.id));
      list.appendChild(btn);
    }
  }
  const empty = document.createElement("div");
  empty.className = "model-empty";
  empty.id = "modelEmpty";
  empty.textContent = "Sin modelos que coincidan.";
  empty.hidden = true;
  list.appendChild(empty);
}
function filtrarModelos() {
  const q = ($("modelSearch").value || "").trim().toLowerCase();
  let visibles = 0;
  for (const item of $("modelList").querySelectorAll(".model-item")) {
    item.hidden = q !== "" && !item.dataset.search.includes(q);
    if (!item.hidden) visibles++;
  }
  for (const head of $("modelList").querySelectorAll(".model-group")) {
    let n = head.nextElementSibling, alguno = false;
    while (n && !n.classList.contains("model-group")) {
      if (n.classList.contains("model-item") && !n.hidden) alguno = true;
      n = n.nextElementSibling;
    }
    head.hidden = !alguno;
  }
  const empty = $("modelEmpty");
  if (empty) empty.hidden = visibles > 0;
}
function openModelPanel() {
  $("modelPanel").hidden = false;
  $("modelBtn").setAttribute("aria-expanded", "true");
  $("modelSearch").value = "";
  filtrarModelos();
  $("modelSearch").focus();
}
function closeModelPanel() {
  $("modelPanel").hidden = true;
  $("modelBtn").setAttribute("aria-expanded", "false");
}
function chooseModel(id) {
  $("model").value = id;
  $("model").dispatchEvent(new Event("change"));
  renderModelList();
  updateModelIcon();
  closeModelPanel();
  $("input").focus();
}
$("modelBtn").addEventListener("click", () => {
  if ($("modelPanel").hidden) openModelPanel(); else closeModelPanel();
});
$("modelSearch").addEventListener("input", filtrarModelos);
$("modelSearch").addEventListener("keydown", ev => {
  if (ev.key === "Enter") {
    ev.preventDefault();
    const first = [...$("modelList").querySelectorAll(".model-item")].find(i => !i.hidden && !i.disabled);
    if (first) chooseModel(first.dataset.value);
  }
});
document.addEventListener("click", ev => {
  if (!$("modelPanel").hidden && !$("modelPicker").contains(ev.target)) closeModelPanel();
});
document.addEventListener("keydown", ev => {
  if (ev.key === "Escape" && !$("modelPanel").hidden) { closeModelPanel(); $("modelBtn").focus(); }
});
// dropdown-modelo:fin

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

function bubble(role, content, meta, reasoning, isError, images, index, metaPlatform, metaIconUrl) {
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
  if (meta) div.appendChild(metaEl(meta, metaPlatform, metaIconUrl));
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
      // SVG directo, sin placeholder: refreshIcons() busca en el
      // documento y la fila aún no está insertada cuando se crea
      // el botón, así que el <i data-lucide> quedaba vacío e
      // invisible (causa raíz 2026-12-19).
      btn.innerHTML = ICON_SVG[icon] || "";
      btn.onclick = onclick;
      return btn;
    };
    actions.appendChild(iconBtn("copy", "Copiar mensaje", async ev => {
      const btn = ev.currentTarget;
      try { await navigator.clipboard.writeText(content); } catch (e) { return; }
      btn.innerHTML = ICON_SVG["check"];
      btn.title = "Copiado";
      setTimeout(() => {
        btn.innerHTML = ICON_SVG["copy"];
        btn.title = "Copiar mensaje";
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
  $("thread").appendChild(row);
  refreshIcons();
  scrollChat();
  return {div, body};
}

function metaEl(text, platform, iconUrl) {
  const m = document.createElement("div");
  m.className = "meta";
  text.split(" · ").forEach((part, i) => {
    if (platform && part === platform) m.appendChild(iconUrl ? iconImg(iconUrl) : platformIcon(platform));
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
    bubble(m.role, m.content, m.meta ? metaText({model: m.meta.model, platform: m.meta.platform, keyLabel: m.meta.keyLabel, latencyMs: m.meta.latency, inputTokens: m.meta.inputTokens, outputTokens: m.meta.outputTokens}) : "", m.reasoning || "", !!m.isError, m.images || [], i, m.meta ? m.meta.platform : "", m.meta ? (m.meta.iconUrl || "") : "");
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
function syncSideBtn(){var c=document.body.classList.contains("collapsed");["sideBtn","logoBtn"].forEach(function(id){var b=$(id);if(b){b.setAttribute("aria-expanded",c?"false":"true");b.title=c?"Mostrar menú":"Ocultar menú";}});}
syncSideBtn();
function toggleSide() {
  if (window.innerWidth <= 860) { $("side").classList.toggle("open"); $("backdrop").classList.toggle("open"); return; }
  var c = document.body.classList.toggle("collapsed");
  try { localStorage.setItem("gollm-sidebar", c ? "collapsed" : "open"); } catch (e) {}
  syncSideBtn();
}
$("sideBtn").onclick = toggleSide;
$("logoBtn").onclick = toggleSide;
$("backdrop").onclick = closeSide;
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
// foco-composer:inicio
// Escribir sin foco en otro campo va al chat, como ChatGPT. No
// roba foco del buscador de modelo, Ajustes ni edición de
// mensaje: esos son input/textarea y quedan excluidos, igual que
// cualquier campo editable o diálogo abierto.
document.addEventListener("keydown", ev => {
  if (ev.key.length !== 1 || ev.ctrlKey || ev.metaKey || ev.altKey) return;
  const t = ev.target;
  if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || t.isContentEditable)) return;
  if (ev.key === " " && t && t.closest && t.closest("button,a")) return;
  if ($("settingsOverlay").classList.contains("open")) return;
  if (!$("modelPanel").hidden) return;
  ev.preventDefault();
  const input = $("input");
  input.focus();
  const ini = input.selectionStart == null ? input.value.length : input.selectionStart;
  const fin = input.selectionEnd == null ? ini : input.selectionEnd;
  input.value = input.value.slice(0, ini) + ev.key + input.value.slice(fin);
  input.selectionStart = input.selectionEnd = ini + 1;
  input.dispatchEvent(new Event("input"));
});
// foco-composer:fin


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
  // Tras adjuntar (seleccionar/arrastrar/pegar) el foco vuelve al
  // composer: escribir no debe exigir un clic directo en el chat.
  $("input").focus();
}

$("attachBtn").onclick = () => $("fileInput").click();
$("fileInput").onchange = ev => { addFiles(ev.target.files); ev.target.value = ""; };
$("fileInput").addEventListener("cancel", () => $("input").focus());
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
  const sentModel = (payload && payload.model) || $("model").value;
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
            if (metaText(event)) out.div.appendChild(metaEl(metaText(event), event.platform, event.iconUrl || ""));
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
    // La recarga restaura índices/meta, pero no debe revertir
    // el picker si el dueño ya eligió otro modelo mientras
    // llegaba la respuesta: ese cambio manda en el siguiente
    // envío/regenerar.
    const pickedNow = $("model").value;
    if (conversationId) await openConversation(conversationId);
    if (pickedNow !== sentModel) { $("model").value = pickedNow; updateModelIcon(); }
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
  save.className = "save";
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
// última del asistente sin duplicar el historial. El modelo
// viaja explícito desde el picker en el momento del clic: si
// el dueño acaba de cambiarlo, regenera con el nuevo, no con
// el que sirvió la respuesta anterior.
async function regenerate(row) {
  if (sending) return;
  const model = $("model").value;
  row.remove();
  messages = messages.slice(0, -1);
  await streamReply({regenerate: true, model: model});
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
