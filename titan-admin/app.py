"""
Titan-Admin: an admin-only overview of one machine (codebox): host, CPU, memory, GPUs, fans,
drives, network, Docker and processes. Read-only: it shows, it never changes anything.

Login: one admin password (TA_PASSWORD, or the file TA_PASSWORD_FILE). Sessions are signed
with TA_SECRET (made and kept in TA_DATA if not given).
"""

import hmac
import os
import secrets
import time

from flask import Flask, jsonify, redirect, render_template_string, request, send_from_directory, session

import collector

DATA = os.environ.get("TA_DATA", "/data")
os.makedirs(DATA, exist_ok=True)


def _secret():
    if os.environ.get("TA_SECRET"):
        return os.environ["TA_SECRET"]
    p = os.path.join(DATA, "session.key")
    if not os.path.exists(p):
        with open(os.open(p, os.O_WRONLY | os.O_CREAT, 0o600), "w") as f:
            f.write(secrets.token_hex(32))
    return open(p).read().strip()


def _password():
    if os.environ.get("TA_PASSWORD"):
        return os.environ["TA_PASSWORD"]
    p = os.environ.get("TA_PASSWORD_FILE", os.path.join(DATA, "admin-password"))
    return open(p).read().strip()


app = Flask(__name__, static_folder="static")
app.secret_key = _secret()
app.config.update(SESSION_COOKIE_HTTPONLY=True, SESSION_COOKIE_SAMESITE="Strict", PERMANENT_SESSION_LIFETIME=7 * 86400)
_fails = {}   # ip -> [count, first_ts]: 5 wrong passwords lock that address for 5 minutes

LOGIN = """<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Titan-Admin · sign in</title><style>
:root{color-scheme:light dark;--bg:#0f1115;--fg:#e6e6e6;--mut:#8b93a1;--card:#171a21;--acc:#5aa9ff}
@media (prefers-color-scheme:light){:root{--bg:#f4f5f7;--fg:#16181d;--mut:#5b6270;--card:#fff;--acc:#1f6fd6}}
body{margin:0;background:var(--bg);color:var(--fg);font:15px system-ui,sans-serif;display:grid;place-items:center;min-height:100vh}
form{background:var(--card);padding:28px;border-radius:12px;width:min(320px,90vw);box-shadow:0 4px 24px #0003}
h1{margin:0 0 4px;font-size:20px}p{margin:0 0 18px;color:var(--mut);font-size:13px}
input,button{width:100%;box-sizing:border-box;padding:10px;border-radius:8px;font:inherit}
input{border:1px solid #8884;background:transparent;color:inherit;margin-bottom:12px}
button{border:0;background:var(--acc);color:#fff;cursor:pointer}.e{color:#e55;font-size:13px;margin-bottom:10px}
</style></head><body><form method="post"><h1>Titan-Admin</h1><p>{{host}} · admin only</p>
{% if err %}<div class="e">{{err}}</div>{% endif %}
<input type="password" name="password" placeholder="Admin password" autofocus autocomplete="current-password">
<button>Sign in</button></form></body></html>"""


@app.before_request
def _auth():
    if request.endpoint in ("login", "health", "static"):
        return None
    if not session.get("admin"):
        if request.path.startswith("/api/"):
            return jsonify({"error": "sign in"}), 401
        return redirect("/login")
    return None


@app.route("/login", methods=["GET", "POST"])
def login():
    host = collector.get_snapshot().get("host", {}).get("hostname", "")
    err = None
    if request.method == "POST":
        ip = request.remote_addr or "?"
        n, first = _fails.get(ip, [0, time.time()])
        if n >= 5 and time.time() - first < 300:
            err = "Too many tries. Wait 5 minutes."
        elif hmac.compare_digest(request.form.get("password", ""), _password()):
            _fails.pop(ip, None)
            session.clear()
            session["admin"] = True
            session.permanent = True
            return redirect("/")
        else:
            _fails[ip] = [n + 1 if time.time() - first < 300 else 1, first if time.time() - first < 300 else time.time()]
            err = "Wrong password."
    return render_template_string(LOGIN, host=host, err=err)


@app.route("/logout")
def logout():
    session.clear()
    return redirect("/login")


@app.route("/health")
def health():
    s = collector.get_snapshot()
    ok = s.get("ts") and time.time() - s["ts"] < 30
    return (jsonify({"ok": True}), 200) if ok else (jsonify({"ok": False}), 503)


@app.route("/")
def index():
    return send_from_directory(app.static_folder, "index.html")


@app.route("/api/snapshot")
def api_snapshot():
    return jsonify(collector.get_snapshot())


@app.route("/api/history")
def api_history():
    return jsonify(collector.get_history(float(request.args.get("since", 0))))


@app.route("/api/logs/<cid>")
def api_logs(cid):
    try:
        return jsonify({"logs": collector.container_logs(cid, int(request.args.get("tail", 200)))})
    except Exception as e:
        return jsonify({"error": str(e)[:200]}), 400


collector.start()
