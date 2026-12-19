package uso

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
</style>
<script src="https://unpkg.com/lucide@0.525.0/dist/umd/lucide.min.js" defer></script>
<script>window.addEventListener("DOMContentLoaded",function(){if(window.lucide)lucide.createIcons()});</script>
`
