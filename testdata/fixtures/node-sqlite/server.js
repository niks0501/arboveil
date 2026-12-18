const http = require("node:http");
const net = require("node:net");
const fs = require("node:fs");
const path = require("node:path");

const port = Number(process.env.PORT || 3000);
const worktree = process.env.ARBOVEIL_WORKTREE || "unknown";
const dbPath = process.env.DB_DATABASE || "";
const mailPort = Number(process.env.MAIL_PORT || 0);
const webhookUrl = process.env.ARBOVEIL_WEBHOOK_URL || "";

function sendJSON(res, code, obj) {
  const body = JSON.stringify(obj);
  res.writeHead(code, {
    "Content-Type": "application/json",
    "Content-Length": Buffer.byteLength(body),
  });
  res.end(body);
}

function sendSMTP(portNum, subject, text) {
  return new Promise((resolve, reject) => {
    const sock = net.createConnection({ host: "127.0.0.1", port: portNum });
    let step = 0;
    const cmds = [
      "EHLO fixture.localhost\r\n",
      "MAIL FROM:<noreply@fixture.localhost>\r\n",
      "RCPT TO:<dev@example.test>\r\n",
      "DATA\r\n",
      `From: noreply@fixture.localhost\r\nTo: dev@example.test\r\nSubject: ${subject}\r\n\r\n${text}\r\n.\r\n`,
      "QUIT\r\n",
    ];
    sock.setEncoding("utf8");
    sock.on("data", () => {
      if (step < cmds.length) {
        sock.write(cmds[step++]);
      } else {
        sock.end();
        resolve();
      }
    });
    sock.on("error", reject);
  });
}

const server = http.createServer(async (req, res) => {
  const u = new URL(req.url, `http://${req.headers.host || "localhost"}`);

  if (u.pathname === "/health") {
    return sendJSON(res, 200, {
      ok: true,
      worktree,
      port,
      db: dbPath,
      redis_db: process.env.REDIS_DB || "",
    });
  }

  if (u.pathname === "/cookie/set") {
    const val = u.searchParams.get("val") || worktree;
    res.writeHead(200, {
      "Content-Type": "text/html; charset=utf-8",
      "Set-Cookie": `av_session=${encodeURIComponent(val)}; Path=/; SameSite=Lax`,
    });
    res.end(`<!doctype html><html><body><h1 id="wt">${worktree}</h1><p id="set">set=${val}</p></body></html>`);
    return;
  }

  if (u.pathname === "/cookie/read") {
    const cookie = req.headers.cookie || "";
    res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
    res.end(`<!doctype html><html><body><h1 id="wt">${worktree}</h1><p id="cookie">${cookie}</p></body></html>`);
    return;
  }

  if (u.pathname === "/boom") {
    console.error(`ERROR [${worktree}] Unhandled exception in /boom handler: ReferenceError: checkoutToken is not defined`);
    console.error(`    at handleBoom (${path.join(__dirname, "server.js")}:68:11)`);
    return sendJSON(res, 500, {
      ok: false,
      error: "internal checkout failure",
      worktree,
    });
  }

  if (u.pathname === "/send-mail") {
    try {
      await sendSMTP(mailPort, `Welcome from ${worktree}`, `Isolated email body for ${worktree}`);
      return sendJSON(res, 200, { ok: true, sent_to_port: mailPort });
    } catch (err) {
      return sendJSON(res, 500, { ok: false, error: String(err) });
    }
  }

  if (u.pathname === "/send-webhook") {
    try {
      const resp = await fetch(webhookUrl, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ event: "order.paid", worktree }),
      });
      const text = await resp.text();
      return sendJSON(res, 200, { ok: true, status: resp.status, reply: text });
    } catch (err) {
      return sendJSON(res, 500, { ok: false, error: String(err) });
    }
  }

  sendJSON(res, 200, {
    ok: true,
    worktree,
    origin: process.env.ORIGIN || "",
    db_exists: dbPath ? fs.existsSync(dbPath) : false,
  });
});

server.listen(port, "127.0.0.1", () => {
  console.log(`node-sqlite fixture [${worktree}] listening on 127.0.0.1:${port}`);
});
