package web

import "html/template"

// The pages are plain documents: no scripts, system fonts, one column. Status is said in
// words. Every value is escaped by html/template; the assistant's replies can quote text
// from anywhere.

const stylesheet = `:root{--bg:#fff;--ink:#111;--mute:#666;--rule:#ddd;--link:#0645ad;--bad:#b00020}
@media (prefers-color-scheme:dark){:root{--bg:#121315;--ink:#ededea;--mute:#a6a6a0;--rule:#333;--link:#8ab4f8;--bad:#ff6b6b}}
*{box-sizing:border-box}
body{background:var(--bg);color:var(--ink);font:16px/1.5 system-ui,-apple-system,sans-serif;max-width:760px;margin:0 auto;padding:1rem}
a{color:var(--link)}
nav{border-bottom:1px solid var(--rule);padding-bottom:.5rem;margin-bottom:1rem}
nav a{margin-right:1rem}
nav a[aria-current]{color:var(--ink);font-weight:600;text-decoration:none}
h1{font-size:1.25rem;margin:0 0 .5rem}
h2{font-size:1rem;margin:1.5rem 0 .5rem;border-bottom:1px solid var(--rule)}
.mute{color:var(--mute)}
.bad{color:var(--bad)}
pre,.msg{white-space:pre-wrap;overflow-wrap:anywhere;font:inherit;margin:0}
pre{font-family:ui-monospace,monospace;font-size:.875rem}
.line{padding:.5rem 0;border-bottom:1px solid var(--rule)}
.who{font-size:.8125rem;color:var(--mute)}
textarea,input[type=text],input[type=number]{width:100%;font:inherit;padding:.5rem;border:1px solid var(--rule);background:var(--bg);color:var(--ink)}
button{font:inherit;padding:.375rem .75rem;margin:.25rem .25rem .25rem 0}
table{border-collapse:collapse;width:100%}
td,th{text-align:left;padding:.25rem .5rem .25rem 0;border-bottom:1px solid var(--rule);vertical-align:top}
form.inline{display:inline}
`

var pages = template.Must(template.New("").Parse(`
{{define "head"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}} · {{.Name}}</title>
<link rel="stylesheet" href="/static/style.css">
</head><body>
<nav>
{{if .SignedIn}}<a href="/chat"{{if eq .Title "Chat"}} aria-current="page"{{end}}>Chat</a>
<a href="/ops"{{if eq .Title "Ops"}} aria-current="page"{{end}}>Ops</a>
<a href="/library"{{if eq .Title "Library"}} aria-current="page"{{end}}>Library</a>
<span class="mute">{{.Name}} · {{.Device}}</span>{{else}}<span class="mute">{{.Name}}</span>{{end}}
</nav>
{{if .Error}}<p class="bad">Error: {{.Error}}</p>{{end}}
{{end}}

{{define "chat"}}{{template "head" .}}
{{range .Lines}}<div class="line"><div class="who">{{.Who}} · {{.When}}</div><div class="msg">{{.Text}}</div></div>
{{else}}<p class="mute">Nothing said yet.</p>{{end}}
<form method="post" action="/chat" id="say">
<p><label for="text" class="mute">Message {{.Name}}. The page loads again when the reply is ready; that can take a minute.</label>
<textarea id="text" name="text" rows="3" required autofocus></textarea></p>
<button>Send</button> <a href="/chat#say">Refresh</a>
</form>
</body></html>{{end}}

{{define "ops"}}{{template "head" .}}
<h1>{{.Status.Name}} {{.Status.Version}}</h1>
<p>Mode: {{.Status.Mode}}<br>
Guards on: {{range $i, $g := .Status.Guards}}{{if $i}}, {{end}}{{$g}}{{else}}none{{end}}<br>
Tools: {{.Status.Tools}} · up since {{.Started}}</p>

<h2>Waiting for your OK</h2>
{{range .Batches}}
<p>Expires {{.Expires}}</p>
{{range .Items}}<p>{{.Item}}. <strong>{{.Tool}}</strong></p><pre>{{.Summary}}</pre>{{end}}
<form class="inline" method="post" action="/ops/approve"><input type="hidden" name="code" value="{{.Code}}"><button>Approve all ({{.Code}})</button></form>
<form class="inline" method="post" action="/ops/deny"><input type="hidden" name="code" value="{{.Code}}"><button>Decline</button></form>
{{else}}<p class="mute">Nothing is waiting.</p>{{end}}

<h2>Mode</h2>
<form method="post" action="/ops/mode">
{{range .Modes}}<button name="mode" value="{{.}}">{{.}}</button>{{end}}
<label class="mute">for hours (empty: the mode's usual time) <input type="number" name="hours" min="0" max="720" step="0.5" style="width:6rem"></label>
</form>

<h2>Reminders</h2>
{{range .Reminders}}<p>{{.Due}}: {{.Text}}</p>{{else}}<p class="mute">None pending.</p>{{end}}

<h2>Signed-in devices</h2>
<table>{{range .Devices}}<tr><td>{{.Name}}{{if .This}} (this one){{end}}</td><td class="mute">last used {{.LastSeen}}</td>
<td>{{if .This}}<form class="inline" method="post" action="/signout"><button>Sign out</button></form>{{else}}<form class="inline" method="post" action="/ops/devices/{{.ID}}/revoke"><button>Sign out</button></form>{{end}}</td></tr>{{end}}</table>
<form method="post" action="/ops/devices">
<label class="mute">Add a device: what to call it <input type="text" name="name" maxlength="60" style="width:14rem"></label>
<button>Make a sign-in link</button>
</form>

<h2>Jobs</h2>
<table>{{range .Status.Jobs}}<tr><td>{{.Name}}</td><td>every {{.Every}}</td><td>{{if .LastError}}<span class="bad">failing: {{.LastError}}</span>{{else}}ok{{end}}</td><td>{{.Runs}} runs</td></tr>{{end}}</table>

<h2>Today's model use</h2>
{{if .Status.Today}}<table><tr><th>Model</th><th>Calls</th><th>In</th><th>Out</th><th>Cached</th></tr>
{{range .Status.Today}}<tr><td>{{.Model}}</td><td>{{.Calls}}</td><td>{{.Input}}</td><td>{{.Output}}</td><td>{{.CacheRead}}</td></tr>{{end}}</table>
{{else}}<p class="mute">No model calls today.</p>{{end}}

<h2>Guard results</h2>
{{range .Checks}}<p>{{.At.Format "2006-01-02 15:04"}} · {{.Guard}} · {{.Subject}} · <strong>{{.Verdict}}</strong>{{if .Reason}}: {{.Reason}}{{end}}</p>
{{else}}<p class="mute">The guards have flagged nothing.</p>{{end}}
</body></html>{{end}}

{{define "signedout"}}{{template "head" .}}
<h1>This device isn't signed in</h1>
<p>To sign it in, make a link and open it here. A link works once, for ten minutes.</p>
<p>On the server: <code>aurilis web link</code><br>
Or on a device that is signed in: Ops, then "Add a device".</p>
</body></html>{{end}}

{{define "signin"}}{{template "head" .}}
<h1>Sign in this device?</h1>
<p>It will be listed as <strong>{{.Device}}</strong> and can do everything the owner can,
until it is signed out.</p>
<form method="post" action="/signin"><input type="hidden" name="t" value="{{.Token}}"><button>Sign in</button></form>
</body></html>{{end}}

{{define "link"}}{{template "head" .}}
<h1>Sign-in link</h1>
<p>Open this on the device to add. It works once, for ten minutes, and isn't shown again.</p>
<pre>{{.Link}}</pre>
<p><a href="/ops">Back to Ops</a></p>
</body></html>{{end}}

{{define "library"}}{{template "head" .}}
<h1>Notes</h1>
<p class="mute">What {{.Name}} remembers about you. These open every new conversation.</p>
{{range .Notes}}<div class="line"><div class="msg">{{.Text}}</div>
<form class="inline" method="post" action="/library/notes/{{.ID}}/delete"><button>Forget</button></form></div>
{{else}}<p class="mute">No notes yet.</p>{{end}}
<h2>Add a note</h2>
<form method="post" action="/library/notes">
<p><textarea name="text" rows="2" required maxlength="2000"></textarea></p>
<button>Save</button>
</form>
</body></html>{{end}}
`))
