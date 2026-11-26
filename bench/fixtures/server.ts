// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Fixture web server for the OpenBase bench. It runs in its own container on
// the session network (see bench/scripts/stack.sh) so no result depends on a
// public site. One process serves two cross-site origins (fixa.test and
// fixb.test, over HTTP and HTTPS), a WebSocket echo, an SSE stream, an
// authenticating forward proxy, and the pages the agent tasks use.
import { createHash, randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";
import http, { type IncomingMessage, type ServerResponse } from "node:http";
import https from "node:https";
import net from "node:net";
import type { Duplex } from "node:stream";
import { fileChunks } from "./content.ts";
import { taskRoutes } from "./tasks.ts";

const HTTP_PORT = Number(process.env.FIX_HTTP_PORT ?? 18110);
const HTTPS_PORT = Number(process.env.FIX_HTTPS_PORT ?? 18143);
const PROXY_PORT = Number(process.env.FIX_PROXY_PORT ?? 18112);
const CERT_DIR = process.env.FIX_CERT_DIR ?? "/certs";
const ASSET_DIR = new URL("./assets/", import.meta.url);
const PROXY_PASSWORD = "proxypass";

type Log = { at: number; [key: string]: unknown };
const uploads: Log[] = [];
const proxyLog: Log[] = [];
const hits: Log[] = [];
const keep = (list: Log[], entry: Log) => {
  list.push(entry);
  if (list.length > 5000) list.splice(0, list.length - 5000);
};

export type Handler = (req: IncomingMessage, res: ServerResponse, url: URL) => void | Promise<void>;

export function send(
  res: ServerResponse,
  status: number,
  body: string | Buffer,
  type = "text/html; charset=utf-8",
  headers: Record<string, string | string[]> = {},
) {
  res.writeHead(status, { "content-type": type, "cache-control": "no-store", ...headers });
  res.end(body);
}
export const page = (title: string, body: string, head = "") =>
  "<!doctype html><html><head><meta charset=utf-8><title>" +
  title +
  "</title>" +
  head +
  "</head><body>" +
  body +
  "</body></html>";
export const json = (res: ServerResponse, value: unknown, status = 200) =>
  send(res, status, JSON.stringify(value), "application/json");
const delay = (ms: number) => new Promise((r) => setTimeout(r, ms));

function otherOrigin(req: IncomingMessage, secure: boolean): string {
  const host = req.headers.host ?? "fixa.test";
  const swapped = host.startsWith("fixa.")
    ? host.replace("fixa.", "fixb.")
    : host.replace("fixb.", "fixa.");
  return (secure ? "https://" : "http://") + swapped;
}
const isSecure = (req: IncomingMessage) =>
  (req.socket as { encrypted?: boolean }).encrypted === true;

const routes = new Map<string, Handler>();
const route = (path: string, h: Handler) => routes.set(path, h);

route("/", (_q, res) => send(res, 200, page("fixtures", "<h1 id=ok>openbase bench fixtures</h1>")));
route("/healthz", (_q, res) => json(res, { ok: true }));
route("/color", (_q, res, url) => {
  const c = (url.searchParams.get("c") ?? "ff0000").replace(/[^0-9a-f]/gi, "").slice(0, 6);
  send(
    res,
    200,
    page("color", "", "<style>html,body{margin:0;height:100%;background:#" + c + "}</style>"),
  );
});

// Cross-site frames: fixa embeds fixb, which embeds fixa again.
route("/oopif", (req, res) => {
  const b = otherOrigin(req, isSecure(req));
  send(
    res,
    200,
    page(
      "oopif",
      "<h1 id=top>top</h1><div id=msgs></div><iframe id=child name=child width=700 height=360 src='" +
        b +
        "/oopif-child'></iframe>" +
        "<script>addEventListener('message',function(e){var d=document.getElementById('msgs');d.textContent+=e.origin+'|'+e.data+';';});</script>",
    ),
  );
});
route("/oopif-child", (req, res) => {
  const a = otherOrigin(req, isSecure(req));
  send(
    res,
    200,
    page(
      "child",
      "<button id=b onclick=\"this.textContent='clicked-b';parent.postMessage('child-clicked','*')\">click-b</button>" +
        "<iframe id=grand name=grand width=500 height=200 src='" +
        a +
        "/oopif-grandchild'></iframe>",
    ),
  );
});
route("/oopif-grandchild", (_q, res) =>
  send(
    res,
    200,
    page(
      "grandchild",
      "<input id=g value=grand><script>top.postMessage('grand-ready','*')</script>",
    ),
  ),
);

// Three levels of open shadow roots plus one closed root.
route("/shadow", (_q, res) =>
  send(
    res,
    200,
    page(
      "shadow",
      "<x-outer></x-outer><x-closed></x-closed><script>" +
        "function def(n,html,mode){customElements.define(n,class extends HTMLElement{constructor(){super();var r=this.attachShadow({mode:mode||'open'});r.innerHTML=html;}})}" +
        "def('x-inner','<p>inner</p><input id=deepinput><button id=deep>deep</button>');" +
        "def('x-mid','<p>mid</p><x-inner></x-inner>');" +
        "def('x-outer','<p>outer</p><x-mid></x-mid><slot></slot>');" +
        "def('x-closed','<span id=secret>closed-secret</span>','closed');" +
        "document.body.dataset.deep='0';" +
        "document.addEventListener('click',function(e){var t=e.composedPath()[0];if(t&&t.id==='deep'){document.body.dataset.deep=String(Number(document.body.dataset.deep)+1)}},true);" +
        "</script>",
    ),
  ),
);

// Single-page app with history routing, a lazily imported chunk, an
// infinitely loading list and a detail view backed by a JSON API.
const spaShell = page(
  "spa",
  "<nav><a id=home href='/spa/' data-link>home</a> <a id=items href='/spa/items' data-link>items</a></nav><main id=app>booting</main>" +
    "<script type=module>" +
    "window.__boot=window.__boot||Math.random();" +
    "const app=document.getElementById('app');" +
    "async function render(){const p=location.pathname;" +
    " if(p==='/spa/'||p==='/spa'){app.innerHTML='<h1 id=view>home</h1>';return}" +
    " if(p==='/spa/items'){app.innerHTML='<p id=loading>loading</p>';const m=await import('/spa/chunk/items.js');m.list(app,(id)=>go('/spa/items/'+id));return}" +
    " const m=p.match(/^\\/spa\\/items\\/(\\d+)$/);if(m){app.innerHTML='<p id=loading>loading</p>';const r=await fetch('/api/item/'+m[1]);const j=await r.json();app.innerHTML='<h1 id=view>'+j.name+'</h1><p id=sum>'+j.checksum+'</p>';return}" +
    " app.innerHTML='<h1 id=view>not found</h1>'}" +
    "function go(u){history.pushState({},'',u);render()}" +
    "document.addEventListener('click',e=>{const a=e.target.closest('a[data-link]');if(a){e.preventDefault();go(a.getAttribute('href'))}});" +
    "addEventListener('popstate',render);render();" +
    "</script>",
);
route("/spa", (_q, res) => send(res, 200, spaShell));
route("/spa/chunk/items.js", async (_q, res) => {
  await delay(400);
  send(
    res,
    200,
    "export function list(app,open){app.innerHTML='<h1 id=view>items</h1><ul id=list></ul><div id=sentinel>more</div>';" +
      "const ul=app.querySelector('#list');let n=0;function more(){for(let i=0;i<50&&n<1000;i++,n++){const li=document.createElement('li');li.id='item-'+n;li.textContent='Item '+n;li.onclick=()=>open(li.id.slice(5));ul.appendChild(li)}app.dataset.count=String(n)}" +
      "more();new IntersectionObserver(es=>{if(es.some(e=>e.isIntersecting))setTimeout(more,100)}).observe(app.querySelector('#sentinel'))}",
    "text/javascript",
  );
});
const itemChecksum = (id: number) =>
  createHash("sha256")
    .update("item-" + id)
    .digest("hex")
    .slice(0, 16);
route("/api/item", async (_q, res, url) => {
  const id = Number(url.pathname.split("/").pop());
  await delay(200);
  json(res, { id, name: "Item " + id, checksum: itemChecksum(id) });
});
route("/api/echo-headers", (req, res) => json(res, req.headers));

// WebSocket and SSE.
route("/ws-page", (_q, res) =>
  send(
    res,
    200,
    page(
      "ws",
      "<script>var u=(location.protocol==='https:'?'wss://':'ws://')+location.host+'/ws';var ws=new WebSocket(u);ws.binaryType='arraybuffer';var got=[],bin=0;" +
        "ws.onopen=function(){for(var i=0;i<50;i++)ws.send('m'+i);ws.send('bin')};" +
        "ws.onmessage=function(e){if(typeof e.data==='string'){got.push(e.data)}else{bin=e.data.byteLength}" +
        " if(got.length===50&&bin){var ok=got.every(function(v,i){return v==='echo:m'+i});document.body.dataset.result=JSON.stringify({ok:ok,count:got.length,bin:bin});ws.close(1000)}};" +
        "ws.onerror=function(){document.body.dataset.result=JSON.stringify({error:true})};</script>",
    ),
  ),
);
route("/sse-page", (_q, res) =>
  send(
    res,
    200,
    page(
      "sse",
      "<script>var es=new EventSource('/sse?tag='+Math.random());var got=[];es.onmessage=function(e){got.push(e.lastEventId+':'+e.data);" +
        "if(got.length===10){es.close();document.body.dataset.result=got.join(',')}};</script>",
    ),
  ),
);
route("/sse", async (req, res) => {
  // Sends events 1..5, drops the connection, and resumes from Last-Event-ID.
  const last = Number(req.headers["last-event-id"] ?? 0);
  res.writeHead(200, {
    "content-type": "text/event-stream",
    "cache-control": "no-store",
    connection: "keep-alive",
  });
  res.write("retry: 300\n\n");
  const end = last < 5 ? 5 : 10;
  for (let i = last + 1; i <= end; i++) {
    res.write("id: " + i + "\ndata: e" + i + "\n\n");
    await delay(40);
  }
  res.end();
});

// Service worker (needs a secure context, so the bench uses the HTTPS origin).
route("/sw/page.html", (_q, res) =>
  send(
    res,
    200,
    page(
      "sw",
      "<script>navigator.serviceWorker.register('/sw/sw.js',{scope:'/sw/'}).then(function(){return navigator.serviceWorker.ready}).then(function(){" +
        "document.body.dataset.registered='1';if(navigator.serviceWorker.controller){return fetch('/sw/virtual').then(function(r){return r.text()}).then(function(t){document.body.dataset.result=t})}" +
        "}).catch(function(e){document.body.dataset.error=String(e)})</script>",
    ),
  ),
);
route("/sw/sw.js", (_q, res) =>
  send(
    res,
    200,
    "self.addEventListener('install',e=>self.skipWaiting());self.addEventListener('activate',e=>e.waitUntil(self.clients.claim()));" +
      "self.addEventListener('fetch',e=>{if(new URL(e.request.url).pathname==='/sw/virtual')e.respondWith(new Response('from-sw:'+self.registration.scope,{headers:{'content-type':'text/plain'}}))});",
    "text/javascript",
  ),
);

// Uploads and downloads with integrity checks.
route("/upload-page", (_q, res) =>
  send(
    res,
    200,
    page(
      "upload",
      "<input type=file id=f><button id=go>upload</button><script>document.getElementById('go').onclick=function(){var f=document.getElementById('f').files[0];if(!f){document.body.dataset.result='nofile';return}" +
        "var t0=performance.now();fetch('/upload?name='+encodeURIComponent(f.name),{method:'POST',body:f}).then(function(r){return r.json()}).then(function(j){j.ms=Math.round(performance.now()-t0);j.clientSize=f.size;document.body.dataset.result=JSON.stringify(j)}).catch(function(e){document.body.dataset.result='error:'+e})}</script>",
    ),
  ),
);
route("/upload", async (req, res, url) => {
  const hash = createHash("sha256");
  let bytes = 0;
  try {
    for await (const chunk of req) {
      bytes += chunk.length;
      hash.update(chunk);
    }
  } catch {
    return json(res, { error: "aborted", bytes }, 400);
  }
  const entry = {
    at: Date.now(),
    name: url.searchParams.get("name"),
    bytes,
    sha256: hash.digest("hex"),
  };
  keep(uploads, entry);
  json(res, entry);
});
route("/upload-log", (_q, res) => json(res, uploads));
route("/download-page", (_q, res, url) => {
  const name = (url.searchParams.get("name") ?? "file.bin").replace(/[^\w.-]/g, "");
  const size = Number(url.searchParams.get("size") ?? 1024);
  send(
    res,
    200,
    page(
      "download",
      "<a id=dl href='/files/" + name + "?size=" + size + "' download>download " + name + "</a>",
    ),
  );
});
route("/many-downloads", (_q, res, url) => {
  const n = Math.min(Number(url.searchParams.get("n") ?? 20), 100);
  const size = Number(url.searchParams.get("size") ?? 65536);
  const prefix = (url.searchParams.get("prefix") ?? "many").replace(/[^\w-]/g, "");
  send(
    res,
    200,
    page(
      "many",
      "<button id=go>download all</button><script>document.getElementById('go').onclick=function(){for(var i=0;i<" +
        n +
        ";i++){(function(i){setTimeout(function(){var a=document.createElement('a');a.href='/files/" +
        prefix +
        "-'+i+'.bin?size=" +
        size +
        "';a.download='';document.body.appendChild(a);a.click();if(i===" +
        (n - 1) +
        ")document.body.dataset.clicked='" +
        n +
        "'},i*150)})(i)}}</script>",
    ),
  );
});
route("/files", (req, res, url) => {
  const name = decodeURIComponent(url.pathname.slice("/files/".length)).replace(/[^\w.-]/g, "");
  const size = Math.min(Number(url.searchParams.get("size") ?? 1024), 2 * 1024 * 1024 * 1024);
  keep(hits, { at: Date.now(), path: url.pathname, ua: req.headers["user-agent"] });
  res.writeHead(200, {
    "content-type": "application/octet-stream",
    "content-length": String(size),
    "content-disposition": 'attachment; filename="' + name + '"',
    "cache-control": "no-store",
  });
  const chunks = fileChunks(name, size);
  const pump = () => {
    for (;;) {
      const next = chunks.next();
      if (next.done) return void res.end();
      if (!res.write(next.value)) return void res.once("drain", pump);
    }
  };
  pump();
});

// Tabs, popups and dialogs.
route("/popup", (_q, res) =>
  send(
    res,
    200,
    page(
      "popup",
      "<button id=open onclick=\"window.open('/popup-child?i=1','_blank','width=400,height=300')\">open</button>" +
        "<a id=tab href='/popup-child?i=2' target=_blank rel=opener>tab</a>" +
        "<button id=late onclick=\"setTimeout(function(){var w=window.open('/popup-child?i=3');document.body.dataset.late=w?'opened':'blocked'},6500)\">late</button>" +
        "<div id=msgs></div><script>addEventListener('message',function(e){document.getElementById('msgs').textContent+=e.data+';'})</script>",
    ),
  ),
);
route("/popup-child", (_q, res, url) =>
  send(
    res,
    200,
    page(
      "child " + url.searchParams.get("i"),
      "<h1 id=child>child " +
        url.searchParams.get("i") +
        "</h1><script>if(window.opener)window.opener.postMessage('child-" +
        url.searchParams.get("i") +
        "','*')</script>",
    ),
  ),
);
route("/dialogs", (_q, res) =>
  send(
    res,
    200,
    page(
      "dialogs",
      "<button id=a onclick=\"alert('hello-alert');document.body.dataset.alert='done'\">a</button>" +
        "<button id=c onclick=\"document.body.dataset.confirm=String(confirm('sure?'))\">c</button>" +
        "<button id=p onclick=\"document.body.dataset.prompt=String(prompt('name?','default'))\">p</button>",
    ),
  ),
);
route("/beforeunload", (_q, res) =>
  send(
    res,
    200,
    page(
      "beforeunload",
      "<input id=t><script>addEventListener('beforeunload',function(e){e.preventDefault();e.returnValue='unsaved'})</script>",
    ),
  ),
);

// Permissions, clipboard, drag and drop, graphics, media.
route("/geo", (_q, res) =>
  send(
    res,
    200,
    page(
      "geo",
      "<button id=go>where</button><script>document.getElementById('go').onclick=function(){navigator.permissions.query({name:'geolocation'}).then(function(p){document.body.dataset.perm=p.state});" +
        "navigator.geolocation.getCurrentPosition(function(p){document.body.dataset.result=p.coords.latitude+','+p.coords.longitude},function(e){document.body.dataset.result='error:'+e.code},{timeout:8000})}</script>",
    ),
  ),
);
route("/clipboard", (_q, res) =>
  send(
    res,
    200,
    page(
      "clipboard",
      "<button id=go>copy</button><script>document.getElementById('go').onclick=function(){var v='evals-'+Math.random().toString(36).slice(2);" +
        "navigator.clipboard.writeText(v).then(function(){return navigator.clipboard.readText()}).then(function(t){document.body.dataset.result=(t===v?'ok:':'mismatch:')+t}).catch(function(e){document.body.dataset.result='error:'+e.name})}</script>",
    ),
  ),
);
route("/dnd", (_q, res) =>
  send(
    res,
    200,
    page(
      "dnd",
      "<style>#src,#dst{width:150px;height:100px;margin:30px;background:#ddd;display:inline-block}</style>" +
        "<div id=src draggable=true>drag me</div><div id=dst>drop here</div><script>" +
        "src.addEventListener('dragstart',function(e){e.dataTransfer.setData('text/plain','payload-42')});" +
        "dst.addEventListener('dragover',function(e){e.preventDefault()});" +
        "dst.addEventListener('drop',function(e){e.preventDefault();document.body.dataset.dropped=e.dataTransfer.getData('text/plain')})</script>",
    ),
  ),
);
route("/canvas", (_q, res) =>
  send(
    res,
    200,
    page(
      "canvas",
      "<canvas id=c width=200 height=200></canvas><canvas id=g width=64 height=64></canvas><script>" +
        "var x=document.getElementById('c').getContext('2d');x.fillStyle='#00ff00';x.fillRect(0,0,100,200);x.fillStyle='#0000ff';x.fillRect(100,0,100,200);" +
        "var d=x.getImageData(50,50,1,1).data,e=x.getImageData(150,50,1,1).data;var out={left:[d[0],d[1],d[2]],right:[e[0],e[1],e[2]]};" +
        "function webgl(kind){var c=document.createElement('canvas');c.width=c.height=8;var gl=c.getContext(kind,{preserveDrawingBuffer:true});if(!gl)return null;gl.clearColor(0.2,0.4,0.6,1);gl.clear(gl.COLOR_BUFFER_BIT);var p=new Uint8Array(4);gl.readPixels(4,4,1,1,gl.RGBA,gl.UNSIGNED_BYTE,p);" +
        "var dbg=gl.getExtension('WEBGL_debug_renderer_info');return{pixel:[p[0],p[1],p[2]],renderer:dbg?gl.getParameter(dbg.UNMASKED_RENDERER_WEBGL):gl.getParameter(gl.RENDERER)}}" +
        "try{out.webgl=webgl('webgl');out.webgl2=webgl('webgl2')}catch(err){out.error=String(err)}document.body.dataset.result=JSON.stringify(out)</script>",
    ),
  ),
);
route("/video", (_q, res) =>
  send(
    res,
    200,
    page(
      "video",
      "<video id=v autoplay muted playsinline loop src='/assets/clip.webm' width=320 height=240></video><video id=u autoplay playsinline loop src='/assets/clip.webm' width=80></video><script>" +
        "var v=document.getElementById('v'),u=document.getElementById('u');v.addEventListener('playing',function(){document.body.dataset.playing='1'});" +
        "v.addEventListener('error',function(){document.body.dataset.error=String(v.error&&v.error.code)});" +
        "setTimeout(function(){document.body.dataset.result=JSON.stringify({time:v.currentTime,paused:v.paused,ready:v.readyState,w:v.videoWidth,unmutedPaused:u.paused})},2500)</script>",
    ),
  ),
);
route("/assets", (_q, res, url) => {
  const name = url.pathname.slice("/assets/".length).replace(/[^\w.-]/g, "");
  try {
    const body = readFileSync(new URL(name, ASSET_DIR));
    send(res, 200, body, name.endsWith(".webm") ? "video/webm" : "application/octet-stream");
  } catch {
    send(res, 404, "missing");
  }
});

// Strict CSP with Trusted Types.
route("/csp", (_q, res) =>
  send(
    res,
    200,
    page(
      "csp",
      "<input id=name><button id=b>go</button><p id=out></p><script nonce=evals>window.__cspReady=true;document.getElementById('b').addEventListener('click',function(){var p=document.getElementById('out');p.textContent='hi '+document.getElementById('name').value});" +
        "document.addEventListener('securitypolicyviolation',function(e){document.body.dataset.violations=String(Number(document.body.dataset.violations||0)+1)})</script>",
    ),
    "text/html; charset=utf-8",
    {
      "content-security-policy":
        "default-src 'none'; script-src 'nonce-evals'; style-src 'none'; connect-src 'self'; img-src 'self'; require-trusted-types-for 'script'; trusted-types 'none'",
    },
  ),
);

// HTTP Basic auth.
route("/auth/secret", (req, res) => {
  const expected = "Basic " + Buffer.from("evals:s3cret").toString("base64");
  if (req.headers.authorization !== expected)
    return send(res, 401, page("denied", "<h1 id=r>denied</h1>"), undefined, {
      "www-authenticate": 'Basic realm="evals"',
    });
  send(res, 200, page("secret", "<h1 id=r>secret ok</h1>"));
});

// Cookies and storage.
route("/cookie-set", (_q, res, url) => {
  const v = (url.searchParams.get("v") ?? "x").replace(/[^\w-]/g, "");
  send(
    res,
    200,
    page(
      "set",
      "<p id=r>set " +
        v +
        "</p><script>localStorage.setItem('evals_ls','" +
        v +
        "');document.body.dataset.done='1'</script>",
    ),
    undefined,
    {
      "set-cookie": [
        "evals_persist=" + v + "; Max-Age=86400; Path=/; Secure; SameSite=Lax",
        "evals_session=" + v + "; Path=/; Secure; SameSite=Lax",
      ],
    },
  );
});
route("/cookie-get", (_q, res) =>
  send(
    res,
    200,
    page(
      "get",
      "<script>document.body.dataset.result=JSON.stringify({cookie:document.cookie,ls:localStorage.getItem('evals_ls')})</script>",
    ),
  ),
);

// Proxy evidence and page timing fixtures.
route("/whoami", (req, res) =>
  json(res, {
    host: req.headers.host,
    via: req.headers["x-evals-proxy"] ?? null,
    ua: req.headers["user-agent"],
    chua: req.headers["sec-ch-ua"] ?? null,
  }),
);
route("/proxy-log", (_q, res) => json(res, proxyLog));
route("/emulation", (_q, res) =>
  send(
    res,
    200,
    page(
      "emulation",
      "<meta name=viewport content='width=device-width,initial-scale=1'><script>function snap(){return JSON.stringify({w:innerWidth,h:innerHeight,dpr:devicePixelRatio,ua:navigator.userAgent,tz:Intl.DateTimeFormat().resolvedOptions().timeZone,lang:Intl.DateTimeFormat().resolvedOptions().locale,dark:matchMedia('(prefers-color-scheme: dark)').matches,touch:navigator.maxTouchPoints})}window.snap=snap;document.body.dataset.result=snap()</script>",
    ),
  ),
);
route("/input", (_q, res) =>
  send(
    res,
    200,
    page(
      "input",
      "<style>body{height:3000px}#btn{position:absolute;left:300px;top:200px;width:120px;height:40px}</style>" +
        "<form id=f><input id=t autocomplete=off></form><button id=btn>press</button><script>var log=[];" +
        "btn.addEventListener('click',function(e){log.push('click:'+e.isTrusted+':'+e.clientX+','+e.clientY)});" +
        "f.addEventListener('submit',function(e){e.preventDefault();log.push('submit:'+t.value)});" +
        "addEventListener('scroll',function(){document.body.dataset.scroll=String(scrollY)});" +
        "window.inputLog=log</script>",
    ),
  ),
);
route("/fingerprint", (_q, res) =>
  send(
    res,
    200,
    page(
      "fp",
      "<script>var gl=document.createElement('canvas').getContext('webgl'),dbg=gl&&gl.getExtension('WEBGL_debug_renderer_info');" +
        "var fp={webdriver:navigator.webdriver,ua:navigator.userAgent,plugins:navigator.plugins.length,mimeTypes:navigator.mimeTypes.length,languages:navigator.languages,chrome:typeof window.chrome,runtime:!!(window.chrome&&window.chrome.runtime)," +
        "hc:navigator.hardwareConcurrency,mem:navigator.deviceMemory,outer:[outerWidth,outerHeight],inner:[innerWidth,innerHeight],screen:[screen.width,screen.height,screen.colorDepth],notif:typeof Notification!=='undefined'?Notification.permission:null," +
        "renderer:dbg?gl.getParameter(dbg.UNMASKED_RENDERER_WEBGL):null,vendor:dbg?gl.getParameter(dbg.UNMASKED_VENDOR_WEBGL):null,tz:Intl.DateTimeFormat().resolvedOptions().timeZone,brands:navigator.userAgentData?navigator.userAgentData.brands.map(function(b){return b.brand}):null};" +
        "navigator.permissions.query({name:'notifications'}).then(function(p){fp.notifPerm=p.state;document.body.dataset.result=JSON.stringify(fp)})</script>",
    ),
  ),
);
route("/crash-page", (_q, res) => send(res, 200, page("crash", "<h1 id=r>alive</h1>")));
route("/load/simple", (_q, res) =>
  send(res, 200, page("simple", "<h1>simple</h1><p>" + "lorem ipsum ".repeat(200) + "</p>")),
);
route("/load/heavy", (_q, res) => {
  let body = "<h1>heavy</h1>";
  for (let i = 0; i < 40; i++) body += "<img src='/load/img/" + i + ".svg' width=32 height=32>";
  for (let i = 0; i < 8; i++) body += "<script src='/load/js/" + i + ".js'></script>";
  body +=
    "<div id=rows></div><script>var r=document.getElementById('rows');for(var i=0;i<3000;i++){var d=document.createElement('div');d.textContent='row '+i;r.appendChild(d)}</script>";
  send(res, 200, page("heavy", body));
});
route("/load/img", (_q, res, url) =>
  send(
    res,
    200,
    "<svg xmlns='http://www.w3.org/2000/svg' width='32' height='32'><rect width='32' height='32' fill='#" +
      (url.pathname.length * 99999).toString(16).slice(0, 6).padEnd(6, "0") +
      "'/></svg>",
    "image/svg+xml",
  ),
);
// A page shaped like a real article: stylesheets, a web font, many images and
// a video poster, so browserSettings.blockResources has something to skip.
route("/load/rich", (_q, res) => {
  let head = "";
  for (let i = 0; i < 4; i++) head += "<link rel=stylesheet href='/load/css/" + i + ".css'>";
  let body =
    "<h1>rich</h1><article>" + "<p>lorem ipsum dolor sit amet</p>".repeat(60) + "</article>";
  for (let i = 0; i < 30; i++) body += "<img src='/load/pic/" + i + ".svg' width=200 height=120>";
  body += "<video src='/load/media/clip.webm' preload=auto muted></video>";
  send(
    res,
    200,
    "<!doctype html><html><head><title>rich</title>" +
      head +
      "</head><body>" +
      body +
      "</body></html>",
  );
});
route("/load/css", (_q, res, url) =>
  send(
    res,
    200,
    "@font-face{font-family:f" +
      url.pathname.length +
      ";src:url('/load/font/" +
      url.pathname.slice(-5) +
      ".woff2')}" +
      "body{font-family:f" +
      url.pathname.length +
      "}/*" +
      "c".repeat(48 * 1024) +
      "*/",
    "text/css",
  ),
);
route("/load/font", (_q, res) => send(res, 200, "w".repeat(96 * 1024), "font/woff2"));
route("/load/pic", (_q, res) =>
  send(
    res,
    200,
    "<svg xmlns='http://www.w3.org/2000/svg' width='200' height='120'><!--" +
      "p".repeat(64 * 1024) +
      "--><rect width='200' height='120' fill='#468'/></svg>",
    "image/svg+xml",
  ),
);
route("/load/media", (_q, res) => send(res, 200, "m".repeat(512 * 1024), "video/webm"));
const filler = "var x=0;for(var i=0;i<1000;i++){x+=i}\n";
route("/load/js", (_q, res) =>
  send(res, 200, "/*" + "x".repeat(64 * 1024) + "*/" + filler, "text/javascript"),
);

for (const [path, handler] of taskRoutes()) route(path, handler);

function lookup(pathname: string): Handler | undefined {
  if (routes.has(pathname)) return routes.get(pathname);
  if (pathname.startsWith("/spa/chunk/")) return routes.get(pathname);
  if (pathname === "/spa/" || pathname.startsWith("/spa/")) return routes.get("/spa");
  for (const prefix of [
    "/api/item/",
    "/files/",
    "/assets/",
    "/load/img/",
    "/load/js/",
    "/load/css/",
    "/load/font/",
    "/load/pic/",
    "/load/media/",
  ]) {
    if (pathname.startsWith(prefix)) return routes.get(prefix.slice(0, -1));
  }
  const task = [...routes.keys()].find(
    (k) => k.endsWith("/*") && pathname.startsWith(k.slice(0, -1)),
  );
  return task ? routes.get(task) : undefined;
}

async function handle(req: IncomingMessage, res: ServerResponse) {
  const url = new URL(req.url ?? "/", "http://" + (req.headers.host ?? "fixa.test"));
  const handler = lookup(url.pathname);
  try {
    if (!handler) return send(res, 404, page("404", "<h1>not found</h1>"));
    await handler(req, res, url);
  } catch (error) {
    if (!res.headersSent) send(res, 500, String(error), "text/plain");
    else res.destroy();
  }
}

// Minimal RFC 6455 echo server: text frames are echoed with a prefix and a
// "bin" message gets a 4096-byte binary frame back.
function websocket(req: IncomingMessage, socket: Duplex) {
  const key = req.headers["sec-websocket-key"];
  if (!key || !req.url?.startsWith("/ws")) return socket.destroy();
  const accept = createHash("sha1")
    .update(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")
    .digest("base64");
  socket.write(
    "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
      accept +
      "\r\n\r\n",
  );
  const frame = (op: number, payload: Buffer) => {
    const len = payload.length;
    const head =
      len < 126
        ? Buffer.from([0x80 | op, len])
        : len < 65536
          ? Buffer.from([0x80 | op, 126, len >> 8, len & 255])
          : Buffer.alloc(10);
    if (len >= 65536) {
      head[0] = 0x80 | op;
      head[1] = 127;
      head.writeBigUInt64BE(BigInt(len), 2);
    }
    socket.write(Buffer.concat([head, payload]));
  };
  let buf = Buffer.alloc(0);
  socket.on("data", (chunk: Buffer) => {
    buf = Buffer.concat([buf, chunk]);
    for (;;) {
      if (buf.length < 2) return;
      const op = buf.readUInt8(0) & 15;
      let len = buf.readUInt8(1) & 127;
      let off = 2;
      if (len === 126) {
        if (buf.length < 4) return;
        len = buf.readUInt16BE(2);
        off = 4;
      } else if (len === 127) {
        if (buf.length < 10) return;
        len = Number(buf.readBigUInt64BE(2));
        off = 10;
      }
      const masked = (buf.readUInt8(1) & 128) !== 0;
      const need = off + (masked ? 4 : 0) + len;
      if (buf.length < need) return;
      const mask = masked ? buf.subarray(off, off + 4) : undefined;
      const data = Buffer.from(buf.subarray(off + (masked ? 4 : 0), need));
      if (mask)
        for (let i = 0; i < data.length; i++)
          data.writeUInt8(data.readUInt8(i) ^ mask.readUInt8(i & 3), i);
      buf = buf.subarray(need);
      if (op === 8) {
        frame(8, data.subarray(0, 2));
        socket.end();
        return;
      }
      if (op === 9) frame(10, data);
      if (op === 1) {
        const text = data.toString("utf8");
        if (text === "bin") frame(2, randomBytes(4096));
        else frame(1, Buffer.from("echo:" + text));
      }
    }
  });
  socket.on("error", () => socket.destroy());
}

// Forward proxy for the proxy-routing case. It requires Basic proxy auth with
// password "proxypass", logs the user name and target, tags plain-HTTP
// requests with X-Evals-Proxy and tunnels CONNECT to the fixture only.
function proxyUser(req: IncomingMessage): string | undefined {
  const header = req.headers["proxy-authorization"];
  if (!header?.startsWith("Basic ")) return undefined;
  const [user, pass] = Buffer.from(header.slice(6), "base64").toString().split(":");
  return pass === PROXY_PASSWORD ? user : undefined;
}
const allowedTarget = (host: string) =>
  /^(fixa|fixb)\.test$/.test(host) || host === "localhost" || host === "127.0.0.1";
const proxy = http.createServer((req, res) => {
  const user = proxyUser(req);
  if (!user)
    return send(res, 407, "proxy auth required", "text/plain", {
      "proxy-authenticate": 'Basic realm="evals-proxy"',
    });
  let target: URL;
  try {
    target = new URL(req.url ?? "");
  } catch {
    return send(res, 400, "absolute URL required", "text/plain");
  }
  keep(proxyLog, { at: Date.now(), user, method: req.method, target: target.href });
  if (!allowedTarget(target.hostname)) return send(res, 403, "target not allowed", "text/plain");
  const headers = { ...req.headers, "x-evals-proxy": user };
  delete headers["proxy-authorization"];
  const upstream = http.request(
    {
      host: "127.0.0.1",
      port: HTTP_PORT,
      method: req.method,
      path: target.pathname + target.search,
      headers,
    },
    (up) => {
      res.writeHead(up.statusCode ?? 502, up.headers);
      up.pipe(res);
    },
  );
  upstream.on("error", () => send(res, 502, "upstream failed", "text/plain"));
  req.pipe(upstream);
});
proxy.on("connect", (req: IncomingMessage, socket: Duplex) => {
  const user = proxyUser(req);
  const [host, port] = (req.url ?? "").split(":");
  if (!user) {
    socket.end(
      'HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm="evals-proxy"\r\nContent-Length: 0\r\n\r\n',
    );
    return;
  }
  keep(proxyLog, { at: Date.now(), user, method: "CONNECT", target: req.url });
  if (!host || !allowedTarget(host))
    return void socket.end("HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n");
  const local = Number(port) === HTTPS_PORT || Number(port) === 443 ? HTTPS_PORT : HTTP_PORT;
  const up = net.connect(local, "127.0.0.1", () => {
    socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
    up.pipe(socket);
    socket.pipe(up);
  });
  up.on("error", () => socket.destroy());
  socket.on("error", () => up.destroy());
});

const plain = http.createServer(handle);
plain.on("upgrade", websocket);
plain.listen(HTTP_PORT, "0.0.0.0");
let tls: https.Server | undefined;
try {
  tls = https.createServer(
    { key: readFileSync(CERT_DIR + "/leaf.key"), cert: readFileSync(CERT_DIR + "/leaf.pem") },
    handle,
  );
  tls.on("upgrade", websocket);
  tls.listen(HTTPS_PORT, "0.0.0.0");
} catch (error) {
  console.error("HTTPS disabled: " + String(error));
}
proxy.listen(PROXY_PORT, "0.0.0.0");
console.log(
  `fixtures listening on http ${HTTP_PORT}, https ${tls ? HTTPS_PORT : "off"}, proxy ${PROXY_PORT}`,
);
