"""
Titan-Admin collector: reads the whole host every few seconds and keeps 30 minutes of history.

Runs in a container with the host's PID and network namespaces (pid: host, network_mode: host),
/sys and /proc from the host, the host's / mounted read-only at /host, and Docker through a
read-only socket proxy. Nothing here writes to the host.
"""

import glob
import json
import os
import socket
import subprocess
import threading
import time
import urllib.request
from collections import deque
from concurrent.futures import ThreadPoolExecutor

import psutil

HOST_ROOT = os.environ.get("TA_HOST_ROOT", "/host")
MOUNTS = [m for m in os.environ.get("TA_MOUNTS", "/,/data,/cache,/boot").split(",") if m]
DOCKER = os.environ.get("TA_DOCKER_URL", "http://127.0.0.1:23750")
FAN_MONITOR = os.environ.get("TA_FAN_MONITOR_URL", "http://127.0.0.1:5000")
INTERVAL = float(os.environ.get("TA_INTERVAL", "2"))
DOCKER_EVERY = float(os.environ.get("TA_DOCKER_EVERY", "6"))
HISTORY_LEN = int(30 * 60 / INTERVAL)
NET_SKIP = ("lo", "veth", "docker", "br-")

_lock = threading.Lock()
snapshot = {"ts": None}
history = deque(maxlen=HISTORY_LEN)   # [ts, cpu%, mem%, mi50_junction, mi50_w, t400_c, t400_w, cpu_w, net_rx, net_tx]


def _read(path, default=None):
    try:
        with open(path) as f:
            return f.read().strip()
    except OSError:
        return default


def _num(path, scale=1.0, default=None):
    v = _read(path)
    try:
        return float(v) / scale
    except (TypeError, ValueError):
        return default


# --------------------------------------------------------------------------- host / cpu / memory

def host_info():
    u = os.uname()
    model = ""
    for line in (_read("/proc/cpuinfo", "") or "").splitlines():
        if line.startswith("model name"):
            model = line.split(":", 1)[1].strip()
            break
    os_name = ""
    for line in (_read(os.path.join(HOST_ROOT, "etc/os-release"), "") or "").splitlines():
        if line.startswith("PRETTY_NAME="):
            os_name = line.split("=", 1)[1].strip('"')
    return {"hostname": _read(os.path.join(HOST_ROOT, "etc/hostname"), socket.gethostname()),
            "os": os_name, "kernel": u.release, "cpu_model": model,
            "cores": psutil.cpu_count(logical=False), "threads": psutil.cpu_count(),
            "boot_ts": psutil.boot_time()}


class Rapl:
    """CPU package power from intel-rapl energy counters (microjoules)."""
    def __init__(self):
        # Docker masks /sys/devices/virtual/powercap inside containers; compose binds it
        # read-only at /powercap for this container only.
        base = os.environ.get("TA_RAPL", "/powercap/intel-rapl/intel-rapl:0")
        self.path = os.path.join(base, "energy_uj")
        self.maxr = _num(os.path.join(base, "max_energy_range_uj")) or 2 ** 32
        self.last = None

    def watts(self, now):
        e = _num(self.path)
        if e is None:
            return None
        w = None
        if self.last:
            de = e - self.last[0]
            if de < 0:
                de += self.maxr
            dt = now - self.last[1]
            if dt > 0:
                w = de / 1e6 / dt
        self.last = (e, now)
        return round(w, 1) if w is not None else None


def cpu_temps():
    out = {"package": None, "cores": []}
    for name, entries in psutil.sensors_temperatures().items():
        if name != "coretemp":
            continue
        for e in entries:
            if e.label.startswith("Package"):
                out["package"] = e.current
            elif e.label.startswith("Core"):
                out["cores"].append(e.current)
    return out


def cpu_block(rapl, now):
    freqs = psutil.cpu_freq(percpu=True) or []
    per = psutil.cpu_percent(percpu=True)
    t = cpu_temps()
    la = os.getloadavg()
    return {"percent": round(sum(per) / len(per), 1) if per else None, "per_core": per,
            "freq_mhz": [round(f.current) for f in freqs], "temp": t,
            "power_w": rapl.watts(now), "load": [round(x, 2) for x in la]}


def mem_block():
    m, s = psutil.virtual_memory(), psutil.swap_memory()
    return {"total": m.total, "used": m.total - m.available, "available": m.available,
            "cached": getattr(m, "cached", 0), "percent": m.percent,
            "swap_total": s.total, "swap_used": s.used, "swap_percent": s.percent}


# --------------------------------------------------------------------------- GPUs

def amd_gpus():
    gpus = []
    for dev in sorted(glob.glob("/sys/class/drm/card*/device")):
        if _read(os.path.join(dev, "vendor")) != "0x1002" or not glob.glob(os.path.join(dev, "hwmon/hwmon*")):
            continue
        hw = glob.glob(os.path.join(dev, "hwmon/hwmon*"))[0]
        temps = {}
        for i in (1, 2, 3):
            lab = _read(os.path.join(hw, f"temp{i}_label"))
            v = _num(os.path.join(hw, f"temp{i}_input"), 1000)
            if lab and v is not None:
                temps[lab] = v
        sclk = mclk = None
        for fname, var in (("pp_dpm_sclk", "s"), ("pp_dpm_mclk", "m")):
            for line in (_read(os.path.join(dev, fname), "") or "").splitlines():
                if line.endswith("*"):
                    mhz = line.split(":")[1].strip().rstrip("*").strip().lower().replace("mhz", "")
                    if var == "s":
                        sclk = int(float(mhz))
                    else:
                        mclk = int(float(mhz))
        power = _num(os.path.join(hw, "power1_average"), 1e6)
        if power is None:
            power = _num(os.path.join(hw, "power1_input"), 1e6)
        gpus.append({
            "vendor": "AMD", "name": "MI50 (gfx906)" if _read(os.path.join(dev, "device")) in ("0x66a1", "0x66af") else "AMD GPU",
            "pci": os.path.basename(os.path.realpath(dev)), "temps": temps,
            "power_w": round(power, 1) if power is not None else None,
            "cap_w": _num(os.path.join(hw, "power1_cap"), 1e6),
            "busy": _num(os.path.join(dev, "gpu_busy_percent")),
            "vram_used": _num(os.path.join(dev, "mem_info_vram_used")),
            "vram_total": _num(os.path.join(dev, "mem_info_vram_total")),
            "sclk_mhz": sclk, "mclk_mhz": mclk,
            "link": f"{_read(os.path.join(dev, 'current_link_speed'), '?')} x{_read(os.path.join(dev, 'current_link_width'), '?')}",
            "vbios": _read(os.path.join(dev, "vbios_version")),
        })
    return gpus


NV_QUERY = "index,name,temperature.gpu,power.draw,power.limit,utilization.gpu,memory.used,memory.total,fan.speed,clocks.sm,clocks.mem,pcie.link.gen.current,pcie.link.width.current,driver_version"
_nv_lines = {}


def _nv_stream():
    """One long-running nvidia-smi that prints a line per GPU every 2 s. Starting nvidia-smi
    every poll makes the driver initialise each time (with persistence mode off that costs a
    kernel thread ~25% CPU)."""
    while True:
        try:
            p = subprocess.Popen(["nvidia-smi", f"--query-gpu={NV_QUERY}", "--format=csv,noheader,nounits", "-lms", "2000"],
                                 stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        except OSError:
            return  # no nvidia-smi: no NVIDIA GPUs
        for line in p.stdout:
            f = [x.strip() for x in line.split(",")]
            if len(f) >= 14:
                _nv_lines[f[0]] = (time.time(), f[1:])
        p.wait()
        time.sleep(5)


def nvidia_gpus():
    gpus = []
    for _, (ts, f) in sorted(_nv_lines.items()):
        if time.time() - ts > 15:
            continue
        n = lambda i: float(f[i]) if f[i] not in ("[N/A]", "N/A", "") else None
        gpus.append({"vendor": "NVIDIA", "name": f[0], "temps": {"gpu": n(1)}, "power_w": n(2), "cap_w": n(3),
                     "busy": n(4), "vram_used": (n(5) or 0) * 2 ** 20, "vram_total": (n(6) or 0) * 2 ** 20,
                     "fan_pct": n(7), "sclk_mhz": n(8), "mclk_mhz": n(9),
                     "link": f"Gen{f[10]} x{f[11]}", "driver": f[12]})
    return gpus


# --------------------------------------------------------------------------- fans, storage, network

def fans():
    out = []
    for hw in glob.glob("/sys/class/hwmon/hwmon*"):
        chip = _read(os.path.join(hw, "name"))
        for inp in sorted(glob.glob(os.path.join(hw, "fan*_input")), key=lambda p: int(os.path.basename(p)[3:].split("_")[0])):
            ch = os.path.basename(inp)[3:].split("_")[0]
            rpm = _num(inp)
            if not rpm:
                continue
            pwm = _num(os.path.join(hw, f"pwm{ch}"))
            en = _read(os.path.join(hw, f"pwm{ch}_enable"))
            out.append({"chip": chip, "name": _read(os.path.join(hw, f"fan{ch}_label")) or f"fan{ch}", "rpm": int(rpm),
                        "duty": round(pwm * 100 / 255) if pwm is not None else None,
                        "mode": {"1": "manual", "2": "board"}.get(en, en)})
    return out


class IoRates:
    def __init__(self):
        self.last = None

    def disks(self, now):
        """Read/write rates for whole disks only (the entries of /sys/block, no partitions)."""
        whole = {os.path.basename(b) for b in glob.glob("/sys/block/*")
                 if not os.path.basename(b).startswith(("loop", "ram", "dm-", "sr", "zram"))}
        cur = psutil.disk_io_counters(perdisk=True)
        rates = {}
        if self.last:
            dt = now - self.last[1]
            for k in sorted(whole & cur.keys()):
                v, p = cur[k], self.last[0].get(k)
                if p and dt > 0:
                    rates[k] = {"read_bps": (v.read_bytes - p.read_bytes) / dt, "write_bps": (v.write_bytes - p.write_bytes) / dt,
                                "busy_pct": round(min(100, (v.busy_time - p.busy_time) / 10 / dt), 1) if hasattr(v, "busy_time") else None}
        self.last = (cur, now)
        return rates


def storage(io, now):
    mounts = []
    for m in MOUNTS:
        p = os.path.join(HOST_ROOT, m.lstrip("/"))
        try:
            u = psutil.disk_usage(p)
            mounts.append({"mount": m, "total": u.total, "used": u.used, "percent": u.percent})
        except OSError:
            pass
    temps = {}
    for name, entries in psutil.sensors_temperatures().items():
        if name in ("nvme", "drivetemp"):
            for i, e in enumerate(entries):
                if e.label in ("Composite", "") or name == "drivetemp":
                    temps[f"{name}{i}"] = e.current
    models = {}
    for b in glob.glob("/sys/block/*"):
        n = os.path.basename(b)
        if n.startswith(("loop", "ram", "dm-", "sr", "zram")):
            continue
        models[n] = {"model": (_read(os.path.join(b, "device/model")) or "").strip(),
                     "size": (_num(os.path.join(b, "size")) or 0) * 512}
    return {"mounts": mounts, "temps": temps, "devices": models, "io": io.disks(now)}


class NetRates:
    def __init__(self):
        self.last = None

    def block(self, now):
        cur = psutil.net_io_counters(pernic=True)
        stats = psutil.net_if_stats()
        addrs = psutil.net_if_addrs()
        out = []
        for nic, c in cur.items():
            if nic.startswith(NET_SKIP):
                continue
            p = self.last[0].get(nic) if self.last else None
            dt = now - self.last[1] if self.last else 0
            ip4 = [a.address for a in addrs.get(nic, []) if a.family == socket.AF_INET]
            st = stats.get(nic)
            out.append({"name": nic, "up": bool(st and st.isup), "speed_mbps": st.speed if st else None,
                        "ip": ip4[0] if ip4 else "", "rx_bps": (c.bytes_recv - p.bytes_recv) / dt if p and dt else 0,
                        "tx_bps": (c.bytes_sent - p.bytes_sent) / dt if p and dt else 0,
                        "errors": c.errin + c.errout, "drops": c.dropin + c.dropout})
        self.last = (cur, now)
        return out


# --------------------------------------------------------------------------- docker, processes, fan monitor

def _dget(path, timeout=5):
    with urllib.request.urlopen(DOCKER + path, timeout=timeout) as r:
        return json.load(r)


def _cstats(c):
    try:
        s = _dget(f"/containers/{c['Id']}/stats?stream=false&one-shot=false", timeout=8)
        cd = s["cpu_stats"]["cpu_usage"]["total_usage"] - s["precpu_stats"]["cpu_usage"]["total_usage"]
        sd = s["cpu_stats"].get("system_cpu_usage", 0) - s["precpu_stats"].get("system_cpu_usage", 0)
        ncpu = s["cpu_stats"].get("online_cpus") or 1
        cpu = cd / sd * ncpu * 100 if sd > 0 else 0
        mem = s.get("memory_stats", {})
        used = mem.get("usage", 0) - mem.get("stats", {}).get("inactive_file", 0)
        return c["Id"], {"cpu": round(cpu, 1), "mem": used, "mem_limit": mem.get("limit")}
    except Exception:
        return c["Id"], {}


def docker_block(pool):
    try:
        cs = _dget("/containers/json?all=1")
        info = _dget("/info")
    except Exception as e:
        return {"error": str(e)[:150], "containers": []}
    running = [c for c in cs if c.get("State") == "running"]
    stats = dict(pool.map(_cstats, running))
    out = []
    for c in cs:
        st = stats.get(c["Id"], {})
        out.append({"id": c["Id"][:12], "name": c["Names"][0].lstrip("/") if c.get("Names") else c["Id"][:12],
                    "image": c.get("Image", ""), "state": c.get("State"), "status": c.get("Status", ""),
                    "project": c.get("Labels", {}).get("com.docker.compose.project", ""),
                    "ports": sorted({f"{p['PublicPort']}" for p in c.get("Ports", []) if p.get("PublicPort")}),
                    "cpu": st.get("cpu"), "mem": st.get("mem")})
    out.sort(key=lambda x: (x["state"] != "running", x["name"]))
    return {"containers": out, "running": info.get("ContainersRunning"), "total": info.get("Containers"),
            "images": info.get("Images"), "version": info.get("ServerVersion")}


_proc_cache = {}


def processes(limit=20):
    rows = []
    for p in psutil.process_iter(["pid", "name", "username", "memory_info", "cmdline", "create_time"]):
        try:
            if p.pid not in _proc_cache:
                _proc_cache[p.pid] = p
                p.cpu_percent(None)
                continue
            cpu = _proc_cache[p.pid].cpu_percent(None)
            i = p.info
            rows.append({"pid": i["pid"], "name": i["name"], "user": i["username"], "cpu": round(cpu, 1),
                         "rss": i["memory_info"].rss if i["memory_info"] else 0,
                         "cmd": " ".join(i["cmdline"] or [])[:160]})
        except (psutil.NoSuchProcess, psutil.AccessDenied, KeyError):
            continue
    alive = {r["pid"] for r in rows} | {p for p in _proc_cache if psutil.pid_exists(p)}
    for pid in list(_proc_cache):
        if pid not in alive:
            _proc_cache.pop(pid, None)
    by_cpu = sorted(rows, key=lambda r: -r["cpu"])[:limit]
    by_mem = sorted(rows, key=lambda r: -r["rss"])[:limit]
    return {"by_cpu": by_cpu, "by_mem": by_mem, "count": len(rows)}


def fan_monitor():
    try:
        with urllib.request.urlopen(FAN_MONITOR + "/api/state", timeout=2) as r:
            s = json.load(r)["state"]
        return {"phase": s.get("phase"), "floor_pct": s.get("floor_pct"), "reason": s.get("reason"),
                "guard": s.get("guard_armed"), "guard_trips": s.get("guard_trips")}
    except Exception:
        return None


# --------------------------------------------------------------------------- loop

def run_forever():
    rapl, io, net = Rapl(), IoRates(), NetRates()
    pool = ThreadPoolExecutor(max_workers=8)
    threading.Thread(target=_nv_stream, daemon=True, name="nvidia-smi").start()
    info = host_info()
    psutil.cpu_percent(percpu=True)
    dock, last_dock = {"containers": []}, 0.0
    while True:
        t0 = time.time()
        try:
            gpus = amd_gpus() + nvidia_gpus()
            cpu = cpu_block(rapl, t0)
            mem = mem_block()
            nets = net.block(t0)
            if t0 - last_dock >= DOCKER_EVERY:
                dock, last_dock = docker_block(pool), t0
            snap = {"ts": t0, "host": {**info, "uptime_s": t0 - info["boot_ts"], "users": len(psutil.users())},
                    "cpu": cpu, "mem": mem, "gpus": gpus, "fans": fans(), "storage": storage(io, t0),
                    "net": nets, "docker": dock, "procs": processes(), "fan_monitor": fan_monitor(), "error": None}
            amd = next((g for g in gpus if g["vendor"] == "AMD"), {})
            nv = next((g for g in gpus if g["vendor"] == "NVIDIA"), {})
            row = [round(t0, 1), cpu["percent"], mem["percent"], (amd.get("temps") or {}).get("junction"), amd.get("power_w"),
                   (nv.get("temps") or {}).get("gpu"), nv.get("power_w"), cpu["power_w"],
                   sum(n["rx_bps"] for n in nets), sum(n["tx_bps"] for n in nets)]
            with _lock:
                snapshot.clear()
                snapshot.update(snap)
                history.append(row)
        except Exception as e:
            with _lock:
                snapshot["error"] = f"{type(e).__name__}: {e}"[:300]
        time.sleep(max(0.2, INTERVAL - (time.time() - t0)))


def get_snapshot():
    with _lock:
        return dict(snapshot)


def get_history(since=0.0):
    with _lock:
        return [r for r in history if r[0] > since]


def container_logs(cid, tail=200):
    if not cid.replace("-", "").replace("_", "").isalnum():
        raise ValueError("bad container id")
    with urllib.request.urlopen(f"{DOCKER}/containers/{cid}/logs?stdout=1&stderr=1&tail={int(tail)}&timestamps=1", timeout=8) as r:
        raw = r.read()
    # docker multiplexed stream: 8-byte header per frame (when no TTY)
    out, i = [], 0
    while i + 8 <= len(raw) and raw[i] in (0, 1, 2):
        n = int.from_bytes(raw[i + 4:i + 8], "big")
        out.append(raw[i + 8:i + 8 + n])
        i += 8 + n
    text = b"".join(out) if out else raw
    return text.decode("utf-8", "replace")


def start():
    t = threading.Thread(target=run_forever, daemon=True, name="collector")
    t.start()
    return t
