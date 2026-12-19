// Package cuenta is the account page: own password change on the
// original users/sessions tables (scrypt, like login). Changing
// the password revokes the user's other sessions and keeps the
// current one. Short passwords warn instead of blocking: the
// operator's demo login is short on purpose locally, and the VPS
// checklist (PROYECTO.md section 24) says to change it there.
package cuenta

import (
	"errors"
	"fmt"
	"html"
	"net/http"

	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/gollmauth"
	"app/internal/shell"
	"app/models"
)

func currentUser(r *web.Request) (user *models.User) {
	defer func() {
		if recover() != nil {
			user = nil
		}
	}()
	if !auth.Check(r) {
		return nil
	}
	return auth.User[models.User](r)
}

func csrf(r *web.Request) string {
	if r.HasSession() {
		return r.Session().Token()
	}
	return ""
}

// Show renders the account page.
func Show(r *web.Request) *web.Response {
	user := currentUser(r)
	if user == nil {
		return web.Redirect("/login")
	}
	return web.HTML(page(r, user, "", ""))
}

// ChangePassword handles POST /cuenta/password.
func ChangePassword(r *web.Request) *web.Response {
	user := currentUser(r)
	if user == nil {
		return web.Redirect("/login")
	}
	current := r.FormValue("current_password")
	next := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")
	fail := func(status int, msg string) *web.Response {
		res := web.HTML(page(r, user, msg, ""))
		res.WithStatus(status)
		return res
	}
	if len(next) < 4 {
		return fail(http.StatusBadRequest, "La contraseña nueva debe tener al menos 4 caracteres.")
	}
	if next != confirm {
		return fail(http.StatusBadRequest, "La confirmación no coincide con la contraseña nueva.")
	}
	revoked, err := gollmauth.ChangePassword(r, db.From(r), user.ID, current, next,
		r.CookieValue(gollmauth.CookieName))
	if errors.Is(err, gollmauth.ErrWrongCurrentPassword) {
		return fail(http.StatusUnauthorized, "La contraseña actual no es correcta.")
	}
	if err != nil {
		return web.Fail(err)
	}
	// Refresh the framework guard with the new hash fingerprint so
	// this session stays signed in.
	if fresh, err := gollmauth.FindByID(r, db.From(r), user.ID); err == nil && fresh != nil {
		_ = auth.Login(r, gollmauth.ToModel(fresh), false)
		user = gollmauth.ToModel(fresh)
	}
	msg := fmt.Sprintf("Contraseña cambiada. Sesiones revocadas: %d (la tuya sigue activa).", revoked)
	if len(next) < 8 {
		msg += " Aviso: es corta (menos de 8 caracteres); en un VPS usa una larga."
	}
	return web.HTML(page(r, user, "", msg))
}

const styleBlock = `<style>
:root{color-scheme:dark}*{box-sizing:border-box}
body{font-family:ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,Inter,Arial,sans-serif;background:radial-gradient(900px 420px at 50% -10%,rgba(163,230,53,.08),transparent 60%),#0a0c0a;color:#e8ede4;margin:0}
main{max-width:980px;margin:0 auto;padding:28px 20px 48px}
a{color:#a3e635;text-decoration:none}a:hover{text-decoration:underline}
h1{font-size:1.5rem;margin:.2rem 0 .3rem;display:flex;gap:10px;align-items:center}
h1 .lucide{width:26px;height:26px;color:#a3e635}
.sub{color:#9aa695;margin:0 0 1.4rem}
.card{background:#10130f;border:1px solid #232a20;border-radius:16px;padding:18px 20px;margin:0 0 16px}
.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(150px,1fr));gap:12px;margin-bottom:16px}
.stat{background:#10130f;border:1px solid #232a20;border-radius:16px;padding:16px}
.stat b{font-size:1.6rem;display:block}.stat span{color:#9aa695;font-size:.85rem}
table{width:100%;border-collapse:collapse;font-size:.92rem}
th,td{text-align:left;padding:.5rem .6rem;border-bottom:1px solid #1c221a}
th{color:#9aa695;font-weight:600}td.n,th.n{text-align:right}
.bar{height:8px;background:#1c221a;border-radius:99px;overflow:hidden;min-width:90px}
.bar i{display:block;height:100%;background:#a3e635;border-radius:99px}
.tabs{display:flex;gap:8px;margin:0 0 16px}
.tabs a{border:1px solid #232a20;border-radius:99px;padding:.4rem 1rem;color:#c6cfc0}
.tabs a.on{background:#a3e635;color:#16210a;font-weight:700;border-color:transparent}
.err{color:#ffb4c0}.muted{color:#9aa695}
label{display:block;font-size:.85rem;margin:0 0 .35rem;color:#c6cfc0;font-weight:600}
input{width:100%;padding:.68rem .8rem;margin:0 0 1rem;border-radius:11px;border:1px solid #232a20;background:#151a14;color:inherit;font:inherit}
input:focus{outline:2px solid #65a30d;outline-offset:1px;border-color:transparent}
button{padding:.72rem 1.4rem;border:0;border-radius:11px;background:#a3e635;color:#16210a;font-weight:700;cursor:pointer;font:inherit;display:inline-flex;align-items:center;gap:8px}
button:hover{background:#b6f04d}button .lucide{width:18px;height:18px}
.alert{border-radius:11px;padding:.65rem .85rem;font-size:.92rem;margin:0 0 1rem}
.alert.bad{background:#2b1416;border:1px solid #6e2430;color:#ffb4c0}
.alert.ok{background:#16210a;border:1px solid #3f6212;color:#d9f99d}
.alert.warn{background:#2a2110;border:1px solid #713f12;color:#fde68a}
.btn-ghost{background:transparent;color:#e8ede4;border:1px solid #232a20}
.btn-ghost:hover{background:#151a14}
.btn-danger{background:transparent;color:#ffb4c0;border:1px solid #6e2430}
.btn-danger:hover{background:#2b1416}
.keyrow{display:flex;gap:10px;flex-wrap:wrap;align-items:center;margin-top:12px}
.keymask{font-family:ui-monospace,Consolas,monospace;background:#151a14;border:1px solid #232a20;border-radius:11px;padding:.68rem .8rem}
.modal-back{display:none;position:fixed;inset:0;z-index:50;background:rgba(0,0,0,.62);place-items:center;padding:18px}
.modal-back.open{display:grid}
.modal{background:#10130f;border:1px solid #232a20;border-radius:18px;max-width:34rem;width:100%;padding:22px;box-shadow:0 24px 70px rgba(0,0,0,.55)}
.modal h2{margin:0 0 8px;font-size:1.15rem;display:flex;gap:9px;align-items:center}
.modal h2 .lucide{color:#a3e635}
.modal .hint{color:#9aa695;margin:0 0 16px;line-height:1.55}
.modal .row{display:flex;gap:10px;flex-wrap:wrap;justify-content:flex-end;margin-top:6px}
#keyValue{font-family:ui-monospace,Consolas,monospace}
#copyBtn.copied{background:#36521c;color:#d9f99d}
</style>
<script src="https://unpkg.com/lucide@0.525.0/dist/umd/lucide.min.js" defer></script>
<script>window.addEventListener("DOMContentLoaded",function(){if(window.lucide)lucide.createIcons()});</script>
`

func page(r *web.Request, user *models.User, problem, notice string) string {
	alert := ""
	if problem != "" {
		alert = fmt.Sprintf(`<p class="alert bad" role="alert">%s</p>`, html.EscapeString(problem))
	}
	if notice != "" {
		alert = fmt.Sprintf(`<p class="alert ok" role="status">%s</p>`, html.EscapeString(notice))
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="es"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Cuenta · GoLLM-API</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">%s%s</head><body class="gshell">%s<div class="g-main"><main>
<h1>%s<i data-lucide="circle-user-round"></i> Cuenta</h1>
<p class="sub">Sesión de <b>%s</b>. Cambiar la contraseña revoca tus otras sesiones.</p>
<div class="card" id="clave">
<h2 style="margin-top:0;display:flex;gap:9px;align-items:center"><i data-lucide="key-round" style="color:#a3e635"></i> Key unificada</h2>
<p class="sub" style="margin-bottom:0">La key que usan tus clientes contra <code>/v1</code> (Bearer) y <code>/v1/messages</code> (x-api-key). Revelarla o regenerarla exige tu contraseña.</p>
<div class="keyrow"><span class="keymask" id="keyMask">%s</span>
<button type="button" id="revealBtn"><i data-lucide="eye"></i> Revelar</button>
<button type="button" id="regenBtn" class="btn-danger"><i data-lucide="refresh-ccw"></i> Regenerar</button></div>
<h3 style="margin:20px 0 6px">Endpoints para conectarte</h3>
<p class="sub" style="margin-bottom:0">Construidos desde el origen actual de esta página; en un VPS saldrá tu dominio.</p>
<label for="epOpenAI" style="margin-top:12px">Base URL OpenAI-compatible</label>
<div class="keyrow" style="margin-top:0"><input id="epOpenAI" readonly style="flex:1;min-width:14rem;margin:0">
<button type="button" class="btn-ghost copy-ep" data-target="epOpenAI"><i data-lucide="copy"></i> Copiar</button></div>
<label for="epAnthropic" style="margin-top:12px">Base URL Anthropic (sin /v1)</label>
<div class="keyrow" style="margin-top:0"><input id="epAnthropic" readonly style="flex:1;min-width:14rem;margin:0">
<button type="button" class="btn-ghost copy-ep" data-target="epAnthropic"><i data-lucide="copy"></i> Copiar</button></div>
<p class="sub" style="margin:14px 0 0">En tu cliente: <b>Base URL</b> la de arriba · <b>API Key</b> tu key unificada · <b>Modelo</b> <code>auto</code> (o <code>claude-sonnet-4-5</code> en clientes Anthropic).</p>
</div>
<div class="card" style="max-width:30rem">
%s
<form method="post" action="/cuenta/password">
<input type="hidden" name="_token" value="%s">
<label for="current_password">Contraseña actual</label>
<input id="current_password" name="current_password" type="password" autocomplete="current-password" required>
<label for="new_password">Contraseña nueva</label>
<input id="new_password" name="new_password" type="password" autocomplete="new-password" required>
<label for="confirm_password">Confirmar contraseña nueva</label>
<input id="confirm_password" name="confirm_password" type="password" autocomplete="new-password" required>
<button type="submit"><i data-lucide="key-round"></i> Cambiar contraseña</button>
</form>
</div>
</main></div>
<div class="modal-back" id="keyModal" role="dialog" aria-modal="true" aria-labelledby="keyModalTitle">
<div class="modal">
<h2 id="keyModalTitle"><i data-lucide="key-round"></i> <span id="keyModalHeading">Key unificada</span></h2>
<p class="hint" id="keyModalHint"></p>
<div id="keyStepPassword">
<label for="keyPassword">Contraseña</label>
<input id="keyPassword" type="password" autocomplete="current-password">
<p class="alert bad" id="keyError" role="alert" style="display:none"></p>
<div class="row">
<button type="button" class="btn-ghost" data-close>Cancelar</button>
<button type="button" id="keySubmit">Confirmar</button>
</div>
</div>
<div id="keyStepValue" style="display:none">
<label for="keyValue">Tu key unificada</label>
<input id="keyValue" type="text" readonly autocomplete="off" spellcheck="false">
<div class="row">
<button type="button" class="btn-ghost" data-close>Cerrar</button>
<button type="button" id="copyBtn"><i data-lucide="copy"></i> <span>Copiar</span></button>
</div>
</div>
</div>
</div>
%s
<script>
const CSRF = "%s";
const $ = id => document.getElementById(id);
$("epOpenAI").value = location.origin + "/v1";
$("epAnthropic").value = location.origin;
async function copyText(text, btn) {
  let ok = false;
  try { await navigator.clipboard.writeText(text); ok = true; }
  catch (e) {
    const ta = document.createElement("textarea");
    ta.value = text; document.body.appendChild(ta); ta.select();
    try { ok = document.execCommand("copy"); } catch (e2) {}
    ta.remove();
  }
  if (ok && btn) {
    const label = btn.querySelector("span") || btn;
    const old = label.textContent;
    label.textContent = "Copiada";
    btn.classList.add("copied");
    setTimeout(() => { label.textContent = old; btn.classList.remove("copied"); }, 1800);
  }
  return ok;
}
document.querySelectorAll(".copy-ep").forEach(btn => {
  btn.addEventListener("click", () => copyText($(btn.dataset.target).value, btn));
});
let keyMode = "reveal";
function openKeyModal(mode) {
  keyMode = mode;
  $("keyModalHeading").textContent = mode === "regen" ? "Regenerar key unificada" : "Revelar key unificada";
  $("keyModalHint").textContent = mode === "regen"
    ? "La key actual dejará de funcionar al instante. Confirma tu contraseña para generar una nueva."
    : "Confirma tu contraseña para ver la key completa.";
  $("keySubmit").textContent = mode === "regen" ? "Regenerar" : "Revelar";
  $("keyStepPassword").style.display = "";
  $("keyStepValue").style.display = "none";
  $("keyError").style.display = "none";
  $("keyPassword").value = "";
  $("keyModal").classList.add("open");
  setTimeout(() => $("keyPassword").focus(), 30);
}
function closeKeyModal() {
  $("keyModal").classList.remove("open");
  $("keyValue").value = "";
  $("keyPassword").value = "";
}
$("revealBtn").addEventListener("click", () => openKeyModal("reveal"));
$("regenBtn").addEventListener("click", () => openKeyModal("regen"));
document.querySelectorAll("[data-close]").forEach(b => b.addEventListener("click", closeKeyModal));
$("keyModal").addEventListener("click", e => { if (e.target === $("keyModal")) closeKeyModal(); });
document.addEventListener("keydown", e => { if (e.key === "Escape") closeKeyModal(); });
$("keyPassword").addEventListener("keydown", e => { if (e.key === "Enter") $("keySubmit").click(); });
$("keySubmit").addEventListener("click", async () => {
  const btn = $("keySubmit");
  btn.disabled = true;
  try {
    const res = await fetch(keyMode === "regen" ? "/cuenta/key/regenerate" : "/cuenta/key/reveal", {
      method: "POST",
      headers: {"Content-Type": "application/json", "X-CSRF-TOKEN": CSRF},
      body: JSON.stringify({password: $("keyPassword").value}),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok || !data.key) throw new Error(data.error || ("Error " + res.status));
    $("keyValue").value = data.key;
    $("keyStepPassword").style.display = "none";
    $("keyStepValue").style.display = "";
    if (keyMode === "regen") $("keyMask").textContent = data.key.slice(0, 4) + "..." + data.key.slice(-4);
    setTimeout(() => $("keyValue").select(), 30);
  } catch (e) {
    $("keyError").textContent = e.message;
    $("keyError").style.display = "";
  }
  btn.disabled = false;
});
$("copyBtn").addEventListener("click", () => copyText($("keyValue").value, $("copyBtn")));
if (location.hash === "#clave-revelar") openKeyModal("reveal");
if (location.hash === "#clave-regenerar") openKeyModal("regen");
</script>
</body></html>`, styleBlock, shell.Style, shell.Sidebar("cuenta", csrf(r)),
		shell.MenuButton, html.EscapeString(user.Email), html.EscapeString(maskedUnifiedKey(r)),
		alert, html.EscapeString(csrf(r)), shell.Script, html.EscapeString(csrf(r)))
}
