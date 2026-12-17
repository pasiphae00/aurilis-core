package web

import (
	"html/template"
	"strings"
)

// The pages are plain documents: system fonts, one column, every form a real form. They
// work with scripting off. One small script of our own (app.js) adds what a document
// can't do alone: it shows a change when it happens and doesn't make the owner watch a
// loading page for the length of a turn. Status is said in words. Every value is escaped
// by html/template; the assistant's replies can quote text from anywhere.

const stylesheet = `:root{--bg:#fff;--panel:#f6f6f4;--ink:#111;--mute:#666;--rule:#ddd;--link:#0645ad;--bad:#b00020;--go:#0b6b3a}
@media (prefers-color-scheme:dark){:root{--bg:#121315;--panel:#1b1d20;--ink:#ededea;--mute:#a6a6a0;--rule:#333;--link:#8ab4f8;--bad:#ff6b6b;--go:#6fcf97}}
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
.line.owner{background:var(--panel);padding:.5rem;border-radius:.375rem}
.who{font-size:.8125rem;color:var(--mute)}
.ask{border:1px solid var(--rule);border-left:.25rem solid var(--go);background:var(--panel);padding:.75rem;margin:1rem 0;border-radius:.375rem}
.ask h2{border:0;margin:0 0 .25rem}
.ask label{display:block;margin-top:.5rem}
.count{font-size:.8125rem;border:1px solid var(--rule);border-radius:1rem;padding:0 .5rem;margin-left:-.5rem;margin-right:1rem}
textarea,input[type=text],input[type=number]{width:100%;font:inherit;padding:.5rem;border:1px solid var(--rule);background:var(--bg);color:var(--ink);border-radius:.375rem}
button{font:inherit;padding:.375rem .75rem;margin:.25rem .25rem .25rem 0;border:1px solid var(--rule);border-radius:.375rem;background:var(--panel);color:var(--ink);cursor:pointer}
button.go{border-color:var(--go);color:var(--go);font-weight:600}
button:disabled{opacity:.5;cursor:default}
button:focus-visible,a:focus-visible,textarea:focus-visible,input:focus-visible{outline:2px solid var(--link);outline-offset:2px}
table{border-collapse:collapse;width:100%}
td,th{text-align:left;padding:.25rem .5rem .25rem 0;border-bottom:1px solid var(--rule);vertical-align:top}
form.inline{display:inline}
input.short{width:6rem}
input.name{width:14rem}
[hidden]{display:none}
`

// script is the pages' one script. It is served from this origin and nothing else is
// allowed to run (the Content-Security-Policy names 'self' alone: no inline script, no
// other host). It reads and writes only through the same paths the forms use, and puts
// text on the page as text, never as markup it built itself.
const script = `(function () {
  'use strict';
  var live = document.getElementById('live');
  var problem = document.getElementById('problem');
  var waiting = false;

  function say(text) {
    if (!problem) return;
    problem.textContent = text ? 'Error: ' + text : '';
    problem.hidden = !text;
  }

  // The live part of the page is fetched again and swapped in. The server made and
  // escaped it; nothing here builds markup.
  function refresh() {
    if (!live) return;
    var el = document.activeElement;
    if (el && live.contains(el) && /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName) && el.type !== 'checkbox') {
      waiting = true; // don't pull a field out from under someone typing in it
      return;
    }
    waiting = false;
    var atEnd = window.innerHeight + window.scrollY >= document.body.offsetHeight - 120;
    fetch(location.pathname, { headers: { Accept: 'text/html' }, credentials: 'same-origin', cache: 'no-store' })
      .then(function (r) { return r.status === 401 ? (location.reload(), null) : r.text(); })
      .then(function (html) {
        if (html === null) return;
        var next = new DOMParser().parseFromString(html, 'text/html').getElementById('live');
        if (!next) return;
        var kept = [];
        next.childNodes.forEach(function (n) { kept.push(document.importNode(n, true)); });
        live.replaceChildren.apply(live, kept);
        if (atEnd) window.scrollTo(0, document.body.scrollHeight);
      })
      .catch(function () {});
  }

  var timer;
  function soon() { clearTimeout(timer); timer = setTimeout(refresh, 150); }

  if (live && window.EventSource) {
    var feed = new EventSource('/events');
    feed.onmessage = soon;
    feed.onopen = soon; // after a gap, whatever was missed
    document.addEventListener('focusout', function () { if (waiting) soon(); });
  }

  // A form is sent in the background, so a turn that takes a minute doesn't leave the
  // owner looking at a blank loading page. Forms marked data-plain go the ordinary way.
  document.addEventListener('submit', function (e) {
    var form = e.target;
    if (!form || form.method !== 'post' || form.hasAttribute('data-plain')) return;
    e.preventDefault();
    var by = e.submitter;
    var to = (by && by.hasAttribute('formaction')) ? by.formAction : form.action;
    var data = new URLSearchParams(new FormData(form));
    if (by && by.name) data.set(by.name, by.value);
    var text = form.elements.text;
    var typed = text ? text.value : '';
    if (form.id === 'say') {
      if (!typed.trim()) return;
      text.value = '';
    }
    var buttons = form.querySelectorAll('button');
    buttons.forEach(function (b) { b.disabled = true; });
    var busy = document.getElementById('working');
    if (busy && form.id === 'say') busy.hidden = false;
    say('');
    fetch(to, { method: 'POST', body: data, headers: { Accept: 'application/json' }, credentials: 'same-origin' })
      .then(function (r) {
        return r.json().catch(function () { return {}; }).then(function (j) {
          if (!r.ok) throw new Error(j.error || 'that did not work');
        });
      })
      .catch(function (err) {
        say(err.message || 'the server could not be reached');
        if (form.id === 'say') text.value = typed;
      })
      .then(function () {
        buttons.forEach(function (b) { b.disabled = false; });
        if (busy) busy.hidden = true;
        if (text && form.id !== 'say' && !problem.textContent) text.value = '';
        refresh();
      });
  });

  // Enter sends a chat message; Shift+Enter is a new line.
  var box = document.querySelector('#say textarea');
  if (box) {
    box.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
        e.preventDefault();
        box.form.requestSubmit();
      }
    });
    window.scrollTo(0, document.body.scrollHeight);
  }
})();
`

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	// label is an action's word as a button shows it.
	"label": func(s string) string { return strings.ReplaceAll(s, "_", " ") },
	"title": func(s string) string {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	},
}).Parse(`
{{define "head"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}} · {{.Name}}</title>
<link rel="stylesheet" href="/static/style.css">
<script src="/static/app.js" defer></script>
</head><body>
<nav>
{{if .SignedIn}}<a href="/chat"{{if eq .Title "Chat"}} aria-current="page"{{end}}>Chat</a>
<a href="/ops"{{if eq .Title "Ops"}} aria-current="page"{{end}}>Ops</a>
<a href="/library"{{if eq .Title "Library"}} aria-current="page"{{end}}>Library</a>
<span class="mute">{{.Name}} · {{.Device}}</span>{{else}}<span class="mute">{{.Name}}</span>{{end}}
</nav>
<p class="bad" id="problem" role="alert"{{if not .Error}} hidden{{end}}>{{if .Error}}Error: {{.Error}}{{end}}</p>
{{end}}

{{define "asks"}}{{range .}}
<section class="ask" aria-label="Waiting for your OK">
<h2>Waiting for your OK</h2>
<p class="mute">Nothing below has happened yet. It expires {{.Expires}}.</p>
{{if .Code}}<form method="post" action="/ops/approve">
<input type="hidden" name="code" value="{{.Code}}"><input type="hidden" name="of" value="{{len .Items}}">
{{$many := gt (len .Items) 1}}
{{range .Items}}{{if $many}}<label><input type="checkbox" name="item" value="{{.Item}}" checked> {{.Item}}. <strong>{{.Tool}}</strong></label>{{else}}<p><strong>{{.Tool}}</strong></p>{{end}}
<pre>{{.Summary}}</pre>{{end}}
<p><button class="go">{{if $many}}Approve the ticked ones{{else}}Approve{{end}}</button>
<button formaction="/ops/deny">Decline{{if $many}} all{{end}}</button></p>
</form>{{else}}{{range .Items}}<p>{{.Item}}. <strong>{{.Tool}}</strong></p><pre>{{.Summary}}</pre>{{end}}
<p class="mute">This surface isn't shown approval codes, so it can't answer. Use the one that is.</p>{{end}}
</section>{{end}}{{end}}

{{define "chat"}}{{template "head" .}}
<main id="live">
{{range .Lines}}<div class="line{{if eq .Who "owner"}} owner{{end}}"><div class="who">{{.Who}} · {{.When}}</div><div class="msg">{{.Text}}</div></div>
{{else}}<p class="mute">Nothing said yet.</p>{{end}}
{{template "asks" .Batches}}
</main>
<form method="post" action="/chat" id="say">
<p><label for="text" class="mute">Message {{.Name}}</label>
<textarea id="text" name="text" rows="3" required autofocus></textarea></p>
<button class="go">Send</button> <span id="working" class="mute" role="status" hidden>Working on it. This can take a minute.</span>
<noscript><p class="mute">The page loads again when the reply is ready; that can take a minute. <a href="/chat#say">Refresh</a></p></noscript>
</form>
</body></html>{{end}}

{{define "ops"}}{{template "head" .}}
<main id="live">
<h1>{{.Status.Name}} {{.Status.Version}}</h1>
<p>Mode: {{.Status.Mode}}<br>
Guards on: {{range $i, $g := .Status.Guards}}{{if $i}}, {{end}}{{$g}}{{else}}none{{end}}<br>
Tools: {{.Status.Tools}} · up since {{.Started}}</p>

{{if .Batches}}{{template "asks" .Batches}}{{else}}<h2>Waiting for your OK</h2><p class="mute">Nothing is waiting.</p>{{end}}

<h2>Mode</h2>
<form method="post" action="/ops/mode">
{{range .Modes}}<button name="mode" value="{{.}}">{{.}}</button>{{end}}
<label class="mute">for hours (empty: the mode's usual time) <input type="number" name="hours" min="0" max="720" step="0.5" class="short"></label>
</form>

<h2>Extensions</h2>
{{if .Status.Extensions}}<table>{{range .Status.Extensions}}<tr><td>{{.Name}}</td><td>{{if .Running}}running{{else}}<span class="bad">not running</span>{{end}}</td><td>{{.Tools}} tools</td><td>{{if .Error}}<span class="bad">{{.Error}}</span>{{end}}{{range .Notes}}<div class="mute">{{.}}</div>{{end}}</td></tr>{{end}}</table>
{{else}}<p class="mute">None configured.</p>{{end}}

<h2>Jobs</h2>
<table>{{range .Status.Jobs}}<tr><td>{{.Name}}</td><td>every {{.Every}}</td><td>{{if .LastError}}<span class="bad">failing: {{.LastError}}</span>{{else}}ok{{end}}</td><td>{{.Runs}} runs</td></tr>{{end}}</table>

<h2>Today's model use</h2>
{{if .Status.Today}}<table><tr><th>Model</th><th>Calls</th><th>In</th><th>Out</th><th>Cached</th></tr>
{{range .Status.Today}}<tr><td>{{.Model}}</td><td>{{.Calls}}</td><td>{{.Input}}</td><td>{{.Output}}</td><td>{{.CacheRead}}</td></tr>{{end}}</table>
{{else}}<p class="mute">No model calls today.</p>{{end}}

<h2>Guard results</h2>
{{range .Checks}}<p>{{.When}} · {{.Guard}} · {{.Subject}} · <strong>{{.Verdict}}</strong>{{if .Reason}}: {{.Reason}}{{end}}</p>
{{else}}<p class="mute">The guards have flagged nothing.</p>{{end}}
</main>

<h2>Signed-in devices</h2>
<table>{{range .Devices}}<tr><td>{{.Name}}{{if .This}} (this one){{end}}</td><td class="mute">last used {{.LastSeen}}</td>
<td>{{if .This}}<form class="inline" method="post" action="/signout" data-plain><button>Sign out</button></form>{{else}}<form class="inline" method="post" action="/ops/devices/{{.ID}}/revoke" data-plain><button>Sign out</button></form>{{end}}</td></tr>{{end}}</table>
<form method="post" action="/ops/devices" data-plain>
<label class="mute">Add a device: what to call it <input type="text" name="name" maxlength="60" class="name"></label>
<button>Make a sign-in link</button>
</form>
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
<form method="post" action="/signin" data-plain><input type="hidden" name="t" value="{{.Token}}"><button class="go">Sign in</button></form>
</body></html>{{end}}

{{define "link"}}{{template "head" .}}
<h1>Sign-in link</h1>
<p>Open this on the device to add. It works once, for ten minutes, and isn't shown again.</p>
<pre>{{.Link}}</pre>
<p><a href="/ops">Back to Ops</a></p>
</body></html>{{end}}

{{define "library"}}{{template "head" .}}
<main id="live">
<h1>What {{.Name}} keeps</h1>
{{range .Kinds}}{{$kind := .Name}}
<h2 id="{{.Name}}">{{title .Name}}</h2>
{{if .About}}<p class="mute">{{.About}}</p>{{end}}
{{if .Problem}}<p class="bad">{{.Problem}}</p>{{end}}
{{$del := .Delete}}
{{range .Records}}<div class="line"><div class="msg">{{.Text}}</div>{{if .Detail}}<div class="who">{{.Detail}}</div>{{end}}
{{$id := .ID}}{{range .Actions}}<form class="inline" method="post" action="/library/{{$kind}}/{{$id}}/act"><button name="action" value="{{.}}">{{title (label .)}}</button></form>{{end}}
{{if $del}}<form class="inline" method="post" action="/library/{{$kind}}/{{.ID}}/delete"><button>Delete</button></form>{{end}}</div>
{{else}}<p class="mute">None.</p>{{end}}
{{if .Add}}<form method="post" action="/library/{{.Name}}">
<p><label class="mute" for="add-{{.Name}}">Add to {{.Name}}</label><textarea id="add-{{.Name}}" name="text" rows="2" required maxlength="2000"></textarea></p>
<button>Save</button>
</form>{{end}}
{{else}}<p class="mute">Nothing is kept.</p>{{end}}
</main>
</body></html>{{end}}
`))
