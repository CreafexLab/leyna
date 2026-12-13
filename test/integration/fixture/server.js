// Integration fixture: a tiny HTTP app that reports a digest of the secret it
// received (never the value itself), its pid and uid/gid.
const http = require("http");
const crypto = require("crypto");
const v = process.env.APP_SECRET || "";
const digest = crypto.createHash("sha256").update(v).digest("hex");
const unhealthy = v.startsWith("FAIL_HEALTH");
http.createServer((req, res) => {
  if (req.url === "/health") {
    res.writeHead(unhealthy ? 500 : 200, { "content-type": "application/json" });
    res.end(JSON.stringify({ ok: !unhealthy, digest, pid: process.pid, uid: process.getuid(), gid: process.getgid(), groups: process.getgroups() }));
    return;
  }
  res.writeHead(404); res.end();
}).listen(3000);
