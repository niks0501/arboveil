const http = require("node:http");
const crypto = require("node:crypto");

const port = Number(process.env.PORT || 5173);
const worktree = process.env.ARBOVEIL_WORKTREE || "unknown";

const server = http.createServer((req, res) => {
  if (req.url === "/__vite_ping") {
    res.writeHead(200, { "Content-Type": "text/plain" });
    res.end("pong:" + worktree);
    return;
  }
  if (req.url === "/@vite/client") {
    res.writeHead(200, { "Content-Type": "application/javascript" });
    res.end(`console.log("vite hmr client ready for ${worktree}");\n`);
    return;
  }
  res.writeHead(200, { "Content-Type": "application/json" });
  res.end(JSON.stringify({ ok: true, service: "vite", worktree, port }));
});

// Minimal RFC 6455 WebSocket upgrade handler to verify real HMR WebSocket proxying through *.localhost.
server.on("upgrade", (req, socket) => {
  const key = req.headers["sec-websocket-key"];
  if (!key) {
    socket.destroy();
    return;
  }
  const accept = crypto
    .createHash("sha1")
    .update(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")
    .digest("base64");
  socket.write(
    "HTTP/1.1 101 Switching Protocols\r\n" +
      "Upgrade: websocket\r\n" +
      "Connection: Upgrade\r\n" +
      `Sec-WebSocket-Accept: ${accept}\r\n\r\n`
  );
  // Send a single unmasked text frame: {"type":"connected","worktree":"..."}
  const payload = Buffer.from(JSON.stringify({ type: "connected", worktree }));
  const header = Buffer.from([0x81, payload.length]);
  socket.write(Buffer.concat([header, payload]));
  socket.on("data", () => {
    socket.end();
  });
});

server.listen(port, "127.0.0.1", () => {
  console.log(`vite-hmr fixture [${worktree}] ready on 127.0.0.1:${port}`);
});
