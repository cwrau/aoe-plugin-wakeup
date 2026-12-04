import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = process.env.E2E_ROOT || path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

const shell = `<!doctype html><meta charset="utf-8"><body><iframe id="f" style="width:1000px;height:900px;border:0"></iframe><script>
const params = new URLSearchParams(location.search);
window.__state = [];
window.__actions = [];
window.__opened = [];
window.__sessions = { sessions: [] };
const frame = document.getElementById("f");
frame.src = "/pages/" + params.get("page") + ".html#nonce";
window.addEventListener("message", (e) => {
  if (e.source !== frame.contentWindow || !e.data || !e.data.aoeBridge || e.data.method !== "ready") return;
  const port = e.ports[0];
  port.onmessage = ({ data: m }) => {
    let result = null;
    if (m.method === "plugins.uiState") result = window.__shape === "entries" ? { entries: window.__state } : window.__state;
    if (m.method === "sessions.list") result = window.__sessions;
    if (m.method === "openSession") window.__opened.push(m.params);
    if (m.method === "action") window.__actions.push(m.params);
    port.postMessage({ id: m.id, result });
  };
  port.postMessage({ id: e.data.id, result: {} });
  window.__port = port;
});
window.__setState = (entries) => { window.__state = entries; };
window.__context = (ctx) => window.__port.postMessage({ event: "context", data: ctx });
window.__link = (link) => window.__port.postMessage({ event: "link", data: { link } });
</script></body>`;

export function start() {
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, "http://x");
    if (url.pathname === "/shell") {
      res.setHeader("content-type", "text/html");
      res.end(shell);
      return;
    }
    const m = url.pathname.match(/^\/pages\/([a-z]+)\.html$/);
    if (!m) {
      res.statusCode = 404;
      res.end();
      return;
    }
    res.setHeader("content-type", "text/html");
    res.end(fs.readFileSync(path.join(root, "pages", m[1] + ".html")));
  });
  return new Promise((resolve) => server.listen(0, "127.0.0.1", () => resolve({ server, base: "http://127.0.0.1:" + server.address().port })));
}
