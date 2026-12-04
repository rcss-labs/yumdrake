#!/usr/bin/env python3
"""The feature-test helper of the demo (compose.features.yaml): everything the feature jobs need that is not AWS.

  :8080  a fake Slack Web API (POST /chat.postMessage), records every message
  :8443  an HTTPS receiver for notify.webhook (POST /hook), checks X-Yumdrake-Signature and records every call
  :8081  control and test endpoints: /healthz, /received, /reset, /flaky/<key>, /broken/<key>

It is a development tool of the demo, like the fake GitHub. It holds public demo values only.
"""
import hashlib, hmac, json, os, ssl, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SLACK_TOKEN = os.environ.get("SLACK_TOKEN", "xoxb-demo-fake-token")
HOOK_SECRET = os.environ.get("HOOK_SECRET", "").encode()
CERT = os.environ.get("TLS_CERT", "/certs/receiver.pem")
KEY = os.environ.get("TLS_KEY", "/certs/receiver.key")
FLAKY_SECONDS = float(os.environ.get("FLAKY_SECONDS", "10"))

lock = threading.Lock()
slack, hooks, first_seen = [], [], {}


def log(msg):
    print(msg, file=sys.stderr, flush=True)


class Base(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        log("%s %s" % (self.address_string(), fmt % args))

    def body(self):
        n = int(self.headers.get("Content-Length") or 0)
        return self.rfile.read(n)

    def reply(self, code, obj):
        raw = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


class SlackHandler(Base):
    def do_POST(self):
        raw = self.body()
        if self.path.endswith("/auth.test"):
            return self.reply(200, {"ok": True, "team": "demo"})
        if not self.path.endswith("/chat.postMessage"):
            return self.reply(404, {"ok": False, "error": "unknown_method"})
        if self.headers.get("Authorization") != "Bearer " + SLACK_TOKEN:
            return self.reply(200, {"ok": False, "error": "invalid_auth"})
        try:
            msg = json.loads(raw)
        except ValueError:
            return self.reply(200, {"ok": False, "error": "invalid_json"})
        with lock:
            slack.append({"at": time.time(), "channel": msg.get("channel"), "text": msg.get("text"), "blocks": msg.get("blocks")})
        self.reply(200, {"ok": True, "channel": msg.get("channel"), "ts": "%f" % time.time()})


class HookHandler(Base):
    def do_POST(self):
        raw = self.body()
        got = self.headers.get("X-Yumdrake-Signature", "")
        want = "sha256=" + hmac.new(HOOK_SECRET, raw, hashlib.sha256).hexdigest() if HOOK_SECRET else ""
        ok = bool(got) and hmac.compare_digest(got, want)
        try:
            parsed = json.loads(raw)
        except ValueError:
            parsed = None
        with lock:
            hooks.append({"at": time.time(), "path": self.path, "signature_present": bool(got), "signature_ok": ok,
                          "content_type": self.headers.get("Content-Type"), "body": parsed})
        self.reply(200, {"ok": True})


class ControlHandler(Base):
    def do_GET(self):
        path = self.path.split("?")[0]
        if path == "/healthz":
            return self.reply(200, {"ok": True})
        if path == "/received":
            with lock:
                return self.reply(200, {"slack": list(slack), "hooks": list(hooks)})
        parts = path.strip("/").split("/")
        if parts[0] == "flaky" and len(parts) == 2:
            with lock:
                started = first_seen.setdefault(parts[1], time.time())
            if time.time() - started < FLAKY_SECONDS:
                return self.reply(500, {"status": "warming up"})
            return self.reply(200, {"status": "ok"})
        if parts[0] == "broken":
            return self.reply(500, {"status": "broken"})
        self.reply(404, {"error": "not found"})

    def do_POST(self):
        self.body()
        if self.path == "/reset":
            with lock:
                slack.clear()
                hooks.clear()
                first_seen.clear()
            return self.reply(200, {"ok": True})
        self.reply(404, {"error": "not found"})


def serve(handler, port, tls=False):
    server = ThreadingHTTPServer(("0.0.0.0", port), handler)
    if tls:
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(CERT, KEY)
        server.socket = ctx.wrap_socket(server.socket, server_side=True)
    threading.Thread(target=server.serve_forever, daemon=True).start()


if __name__ == "__main__":
    serve(SlackHandler, 8080)
    serve(HookHandler, 8443, tls=True)
    serve(ControlHandler, 8081)
    log("feature helper ready")
    while True:
        time.sleep(3600)
