# Titan-Admin

A one-page, **admin-only, read-only** overview of a single machine: like btop,
plus Docker, GPUs, fans and drives, in the browser. T.I.T.A.N is the status
board for friends and family; Titan-Admin is the machine room, for the owner.

First running on **codebox** (i5-12500, MI50 16 GB + T400 4 GB):
http://192.168.20.7:9800

## What it shows (every 2 s)

- **System:** host, OS, kernel, CPU model, uptime, load, users logged in.
- **CPU:** per-thread usage and clocks, package temperature and power (RAPL).
- **Memory** and swap.
- **GPUs:** AMD from sysfs (edge, junction and HBM temperature, power against
  cap, busy %, VRAM, clocks, PCIe link, vBIOS) and NVIDIA from one streaming
  `nvidia-smi` (temperature, power, busy %, VRAM, fan, clocks, driver).
- **Fans:** every spinning fan's RPM and duty, and whether the board or a fan
  controller (Fan Monitor) holds it. Fan Monitor's phase and guard are shown
  if it runs on `TA_FAN_MONITOR_URL`.
- **Storage:** space used on the listed mounts, per-disk model, size,
  read/write rate and busy %, NVMe temperature.
- **Network:** each port's address, link speed, traffic in and out.
- **Docker:** every container's state, health, CPU, memory, ports and compose
  project; click one for its last 200 log lines.
- **Processes:** top 20 by CPU or memory.
- **30-minute history:** CPU and memory, GPU temperatures, power (GPUs and
  CPU), network.

## Safety

- One admin password (`TA_PASSWORD` or the file `TA_PASSWORD_FILE`, default
  `/data/admin-password`). Five wrong tries lock that address for 5 minutes.
  The session key is made once and kept in `/data/session.key`.
- **Read-only:** Docker is reached through a socket proxy that allows only
  GETs (`CONTAINERS=1 INFO=1 POST=0`): list, stats, logs, info. The host's `/`
  is mounted read-only. Nothing in the code writes to the host.
- It runs with the host's PID and network namespaces (`pid: host`,
  `network_mode: host`) so CPU, processes and per-port traffic are the
  machine's own. Because of that, the **host firewall applies** to port 9800:
  on codebox ufw allows it only from 192.168.20.0/24 and 10.10.10.0/30.

## Run

```sh
mkdir -p /data/appdata/titan-admin
openssl rand -base64 18 | sudo tee /data/appdata/titan-admin/admin-password >/dev/null
sudo chmod 600 /data/appdata/titan-admin/admin-password
docker compose up -d --build            # http://<host>:9800
```

Settings (environment): `TA_MOUNTS` (mounts to show, default
`/,/data,/cache,/boot`), `TA_HOST_ROOT` (`/host`), `TA_DOCKER_URL`,
`TA_FAN_MONITOR_URL`, `TA_INTERVAL` (2 s), `TA_DOCKER_EVERY` (6 s),
`TA_RAPL` (`/powercap/intel-rapl/intel-rapl:0`).

## Notes from building it

- Docker masks `/sys/devices/virtual/powercap` inside containers (RAPL can leak
  secrets, CVE-2020-8694), so CPU power needs that dir bound read-only at
  `/powercap`, for this container only.
- Starting `nvidia-smi` every poll, with NVIDIA persistence mode off, makes the
  driver initialise each time: a kernel thread (`nv_open_q`) used ~25% CPU.
  One `nvidia-smi -lms 2000` that streams lines fixes it.
- It uses ~2% of one core on codebox.

API (after signing in): `GET /api/snapshot`, `GET /api/history?since=<ts>`,
`GET /api/logs/<container id>?tail=200`. `GET /health` needs no login.
