import http from "node:http";
const [host, port] = process.argv.slice(2);
const page = (who) => "<!doctype html><title>" + who + "</title><body style='margin:0;font:16px sans-serif'>" +
  "<button id=go style='position:absolute;left:20px;top:20px;width:140px;height:80px'>Pay now</button>" +
  "<button style='position:absolute;left:20px;top:120px;width:140px;height:40px'>Cancel</button>" +
  "<input id=in autofocus placeholder='" + who + " types here' style='position:absolute;left:20px;top:200px;width:300px;font-size:18px'>" +
  "<script>document.getElementById('in').focus()</script></body>";
http.createServer((req, res) => { res.setHeader("Content-Type", "text/html; charset=utf-8"); res.end(page(req.url.slice(1) || "page")); }).listen(+port, host);
