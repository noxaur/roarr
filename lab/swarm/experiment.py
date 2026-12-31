#!/usr/bin/env python3
"""Compare season pack download order in qBittorrent alone.

Three throttled seeders (lab compose profile "swarm") seed a 10-episode pack.
Times run from the start request to each file reaching 100% in qBittorrent.
This does not exercise roarr, import, verification or playback. Stdlib only.

  docker compose -f lab/docker-compose.yml --profile swarm up -d
  python3 lab/swarm/experiment.py [repetitions]
"""
import http.cookiejar
import json
import math
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from pathlib import Path
from statistics import median

LEECH = "http://localhost:8080"
SEEDS = ["http://localhost:8091", "http://localhost:8092", "http://localhost:8093"]
SEED_UP = 2_000_000  # bytes/s per seeder -> ~6 MB/s swarm
PACK = Path(__file__).with_name("pack.txt").read_text().strip()
TORRENT = Path(__file__).resolve().parents[1] / "state" / "torrents" / (PACK + ".torrent")
SAVE_PATH = "/data/downloads/exp"
RESULTS = Path("/tmp/swarm-results.json")


def load_pack():
    index = json.loads(TORRENT.with_name("index.json").read_text())
    entry = index.get(TORRENT.stem, {})
    info_hash = entry.get("hash")
    if entry.get("file") != TORRENT.name or not isinstance(info_hash, str) or not re.fullmatch("[0-9a-fA-F]{40}", info_hash):
        sys.exit(f"Missing or invalid index.json entry for {TORRENT.name}")
    return TORRENT.read_bytes(), info_hash.lower()


class QB:
    def __init__(self, base):
        self.base = base
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        for _ in range(60):
            try:
                reply = self.req("POST", "/api/v2/auth/login", {"username": "admin", "password": "adminadmin"}, timeout=3)
                if reply.strip() == b"Fails.":
                    sys.exit(f"{base} refused the login")
                return
            except urllib.error.HTTPError as e:
                if e.code < 500:
                    raise
                e.close()
            except (urllib.error.URLError, ConnectionError, TimeoutError):
                pass
            time.sleep(1)
        sys.exit(f"{base} never came up")

    def req(self, method, path, data=None, raw=None, ctype=None, timeout=30):
        body = raw if raw is not None else (urllib.parse.urlencode(data).encode() if data is not None else None)
        r = urllib.request.Request(self.base + path, data=body, method=method, headers={"Referer": self.base})
        if ctype:
            r.add_header("Content-Type", ctype)
        with self.op.open(r, timeout=timeout) as res:
            b = res.read()
            try:
                return json.loads(b)
            except json.JSONDecodeError:
                return b

    def post(self, path, data):
        return self.req("POST", path, data)

    def get(self, path, **q):
        return self.req("GET", path + ("?" + urllib.parse.urlencode(q) if q else ""))

    def add(self, torrent, **fields):
        bnd = uuid.uuid4().hex
        parts = []
        for k, v in fields.items():
            parts.append(f'--{bnd}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode())
        parts.append(f'--{bnd}\r\nContent-Disposition: form-data; name="torrents"; filename="t.torrent"\r\nContent-Type: application/x-bittorrent\r\n\r\n'.encode() + torrent + b"\r\n")
        parts.append(f"--{bnd}--\r\n".encode())
        return self.req("POST", "/api/v2/torrents/add", raw=b"".join(parts), ctype=f"multipart/form-data; boundary={bnd}")

    def prefs(self, **p):
        self.post("/api/v2/app/setPreferences", {"json": json.dumps(p)})


def setup_seeds(torrent, info_hash):
    for i, url in enumerate(SEEDS):
        q = QB(url)
        prefs = dict(up_limit=SEED_UP, limit_lan_peers=True, dht=False, pex=False, lsd=False, max_ratio_enabled=False, queueing_enabled=False)
        if i == 0:
            prefs.update(enable_embedded_tracker=True, embedded_tracker_port=9000)
        q.prefs(**prefs)
        if not q.get("/api/v2/torrents/info", hashes=info_hash):
            q.add(torrent, savepath="/seed", skip_checking="true")
        for _ in range(60):
            rows = q.get("/api/v2/torrents/info", hashes=info_hash)
            if rows:
                seed = rows[0]
                if seed["hash"] != info_hash or seed["name"] != TORRENT.stem:
                    sys.exit(f"{url} has the wrong pack for {info_hash}")
                if seed["progress"] == 1 and seed["state"] in ("uploading", "stalledUP", "forcedUP"):
                    print("seed", url, seed["state"], seed["progress"])
                    break
            time.sleep(1)
        else:
            sys.exit(f"{url} never started seeding {TORRENT.name}")


def episode_order(files):
    return sorted(range(len(files)), key=lambda i: files[i]["name"])


def remove_pack(q, info_hash):
    existing = q.get("/api/v2/torrents/info", hashes=info_hash)
    if not existing:
        return
    item = existing[0]
    if item["hash"] != info_hash or item["name"] != TORRENT.stem or item["save_path"].rstrip("/") != SAVE_PATH:
        sys.exit(f"Refusing to delete a torrent outside the experiment: {info_hash}")
    q.post("/api/v2/torrents/delete", {"hashes": info_hash, "deleteFiles": "true"})


def run(q, torrent, info_hash, strategy):
    remove_pack(q, info_hash)
    time.sleep(2)
    q.add(torrent, savepath=SAVE_PATH, stopped="true", paused="true", category="exp")
    files = []
    for _ in range(80):  # qBittorrent 5 adds asynchronously
        try:
            files = q.get("/api/v2/torrents/files", hash=info_hash)
        except urllib.error.HTTPError as e:
            if e.code != 404:
                raise
            e.close()
            files = []
        if files:
            break
        time.sleep(0.25)
    else:
        sys.exit(f"{LEECH} never listed files for {TORRENT.name}")
    order = episode_order(files)
    seq = strategy in ("sequential", "seq+firstlast", "window+seq", "focus+seq")
    if seq:
        q.post("/api/v2/torrents/toggleSequentialDownload", {"hashes": info_hash})
    if strategy == "seq+firstlast":
        q.post("/api/v2/torrents/toggleFirstLastPiecePrio", {"hashes": info_hash})

    def apply(done):
        todo = [i for i in order if i not in done]
        if strategy.startswith("window"):
            for slot, i in enumerate(todo):
                p = 7 if slot == 0 else 6 if slot == 1 else 1
                q.post("/api/v2/torrents/filePrio", {"hash": info_hash, "id": str(i), "priority": str(p)})
        elif strategy.startswith("focus"):
            for slot, i in enumerate(todo):
                q.post("/api/v2/torrents/filePrio", {"hash": info_hash, "id": str(i), "priority": "7" if slot == 0 else "0"})

    done = {}
    apply(done)
    start = time.time()
    q.post("/api/v2/torrents/start", {"hashes": info_hash})
    while True:
        files = q.get("/api/v2/torrents/files", hash=info_hash)
        changed = False
        for i, f in enumerate(files):
            if f["progress"] >= 1 and i not in done:
                done[i] = time.time() - start
                changed = True
        if changed:
            apply(done)
        if len(done) == len(files):
            per = [done[i] for i in order]
            break
        if time.time() - start > 400:
            print(f"{strategy:14s} stalled: {len(done)}/{len(files)} files after 400s", flush=True)
            per = [math.inf] * len(files)
            break
        time.sleep(0.25)
    remove_pack(q, info_hash)
    return per


def main():
    reps = int(sys.argv[1]) if len(sys.argv) > 1 else 2
    torrent, info_hash = load_pack()
    setup_seeds(torrent, info_hash)
    q = QB(LEECH)
    q.prefs(dht=False, pex=False, lsd=False, limit_lan_peers=True, dl_limit=0, queueing_enabled=False)
    strategies = sys.argv[2].split(",") if len(sys.argv) > 2 else ["default", "sequential", "seq+firstlast", "window", "window+seq", "focus+seq"]
    results = {s: [] for s in strategies}
    for r in range(reps):
        for s in strategies:
            per = run(q, torrent, info_hash, s)
            results[s].append(per)
            print(f"{s:14s} rep{r} E01={per[0]:6.1f}s  E02={per[1]:6.1f}s  all={max(per):6.1f}s  mean-wait={sum(per)/len(per):6.1f}s", flush=True)
    print("\nMedian seconds from qBittorrent start to file completion")
    print(f"{'strategy':14s} {'E01 100%':>10s} {'E02 100%':>10s} {'mean wait':>10s} {'all 100%':>10s}")
    summary = {}
    for s in strategies:
        e1 = median(p[0] for p in results[s])
        e2 = median(p[1] for p in results[s])
        mw = median(sum(p) / len(p) for p in results[s])
        al = median(max(p) for p in results[s])
        summary[s] = dict(e01=e1, e02=e2, mean_wait=mw, all=al)
        print(f"{s:14s} {e1:9.1f}s {e2:9.1f}s {mw:9.1f}s {al:9.1f}s")

    def seconds(value):
        return value if math.isfinite(value) else None

    export = {
        "results": {s: [[seconds(t) for t in run] for run in runs] for s, runs in results.items()},
        "summary": {s: {k: seconds(t) for k, t in row.items()} for s, row in summary.items()},
    }
    RESULTS.write_text(json.dumps(export, indent=1, allow_nan=False))


if __name__ == "__main__":
    main()
