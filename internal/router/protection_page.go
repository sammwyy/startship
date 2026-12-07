package router

import (
	"encoding/base64"
	"html/template"
	"net/http"

	"github.com/sammwyy/startship/web"
)

type protectionPageData struct {
	Password      bool
	Action, Error string
	Logo          template.URL
}

func writeProtectionPage(w http.ResponseWriter, r *http.Request, page protectionPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusUnauthorized)
	if r.Method != http.MethodHead {
		page.Logo = template.URL("data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(web.BrandLogo))
		_ = protectionPage.Execute(w, page)
	}
}

var protectionPage = template.Must(template.New("protection").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark">
<title>Protected deployment · Startship</title>
<style>
:root{color-scheme:light dark;--canvas:#f3f4ef;--panel:#fff;--ink:#161a12;--muted:#54594f;--line:#daddd4;--brand:#bef264;--error:#a12624}
@media(prefers-color-scheme:dark){:root{--canvas:#10120f;--panel:#191c17;--ink:#f0f2eb;--muted:#adb4a5;--line:#363c32;--error:#ffaaa1}}
*{box-sizing:border-box}body{margin:0;min-height:100svh;display:grid;place-items:center;padding:24px;background:var(--canvas);color:var(--ink);font:15px/1.55 system-ui,sans-serif}
main{max-width:436px;width:100%;background:var(--panel);border:1px solid var(--line);border-radius:18px;overflow:hidden;box-shadow:0 18px 42px #00000012}
header{background:#161b12;padding:18px 28px;border-bottom:2px solid var(--brand)}header img{width:126px;height:auto;display:block}
section{padding:26px 28px 30px}.eyebrow{text-transform:uppercase;letter-spacing:.13em;font-size:11px;font-weight:750;color:var(--muted);margin:0 0 8px}
h1{margin:0;font-size:clamp(25px,6vw,31px);letter-spacing:-.035em;line-height:1.18}p{margin:10px 0 24px;color:var(--muted)}
label{display:block;font-weight:650;margin-bottom:6px}input,button,.button{width:100%;font:inherit;border-radius:8px;padding:10px 12px}
input{color:var(--ink);background:var(--canvas);border:1px solid var(--line)}button,.button{display:block;text-align:center;text-decoration:none;margin-top:14px;color:#18250b;background:var(--brand);border:1px solid transparent;font-weight:700;cursor:pointer}button:hover,.button:hover{background:#d1fa8c}
:focus-visible{outline:2px solid #76a734;outline-offset:3px}.error{color:var(--error);margin:12px 0}.foot{padding-top:18px;margin:22px 0 0;border-top:1px solid var(--line);font-size:13px}
</style>
</head>
<body><main>
<header><img src="{{.Logo}}" alt="Startship"></header>
<section>
<p class="eyebrow">Deployment protection</p><h1>This deployment is private.</h1>
{{if .Password}}<p>Enter the password provided by the project team to continue.</p>
<form method="post" action="{{.Action}}">
<label for="password">Deployment password</label><input id="password" name="password" type="password" required maxlength="72" autocomplete="current-password">
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
<button type="submit">Unlock deployment</button></form>
{{else}}<p>Sign in to Startship with an account that can access this project.</p>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
{{if .Action}}<a class="button" href="{{.Action}}">Continue with Startship</a>{{end}}
{{end}}
<p class="foot">Need access? Contact the project team.</p>
</section></main></body></html>`))
