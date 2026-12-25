"""Publish one HTTPS-tested github.com mapping to WeKnora's private hosts file."""

from concurrent.futures import ThreadPoolExecutor, as_completed
import gzip
import zlib
import http.client
import ipaddress
import os
from pathlib import Path
import socket
import ssl
import sys
import time

HOST = "github.com"
ROUTE = Path(os.getenv("WK_ROUTE_FILE", "/route.hosts"))
STAMP = ROUTE.with_suffix(".last-ok")
LOCAL = """127.0.0.1 localhost
::1 localhost ip6-localhost ip6-loopback
fe00:: ip6-localnet
ff00:: ip6-mcastprefix
ff02::1 ip6-allnodes
ff02::2 ip6-allrouters
"""


def valid(ip):
    try:
        v = ipaddress.IPv4Address(ip)
        return v.is_global and not v.is_multicast
    except ValueError:
        return False


def current():
    for line in ROUTE.read_text().splitlines():
        a = line.split()
        if len(a) == 2 and a[1] == HOST and valid(a[0]):
            return a[0]


def publish(ip):
    # The app mounts the same inode read-only. Always replace the full record in one write.
    data = (LOCAL + (f"{ip} {HOST}\n" if ip else "")).encode().ljust(255, b" ") + b"\n"
    if ROUTE.read_bytes() == data:
        return
    with ROUTE.open("r+b", buffering=0) as f:
        if os.pwrite(f.fileno(), data, 0) != len(data):
            raise OSError("incomplete route update")
        f.truncate(len(data))
        os.fsync(f.fileno())
    print("github.com route:", ip or "use container DNS", flush=True)


def check(ip, light=False):
    if not valid(ip):
        return False
    conn = http.client.HTTPSConnection(HOST, timeout=6)
    try:
        with socket.create_connection((ip, 443), timeout=4) as tcp:
            conn.sock = ssl.create_default_context().wrap_socket(
                tcp, server_hostname=HOST
            )
            conn.sock.settimeout(6)
            conn.request(
                "GET",
                "/robots.txt" if light else "/Tencent/WeKnora",
                headers={
                    "User-Agent": "WeKnora-public-reachability/1",
                    "Accept-Encoding": "gzip",
                    "Connection": "close",
                },
            )
            res = conn.getresponse()
            if res.status != 200:
                return False
            body = res.read(1500000)
            if res.getheader("Content-Encoding") == "gzip":
                body = gzip.decompress(body)
            if light:
                return b"user-agent:" in body.lower()
            return b"<title>" in body and b"Tencent/WeKnora" in body
    except (
        OSError,
        http.client.HTTPException,
        EOFError,
        ValueError,
        zlib.error,
    ) as exc:
        print("probe failed", ip, type(exc).__name__, flush=True)
        return False
    finally:
        conn.close()


def select(preferred, light):
    if preferred and check(preferred, light):
        return preferred
    try:
        addrs = [
            r[4][0]
            for r in socket.getaddrinfo(HOST, 443, socket.AF_INET, socket.SOCK_STREAM)
        ]
    except OSError:
        addrs = []
    candidates = [ip for ip in dict.fromkeys(addrs[:4]) if ip != preferred]
    # Race only public addresses previously supplied for this hostname, with TLS SNI.
    with ThreadPoolExecutor(max_workers=5) as pool:
        jobs = {pool.submit(check, ip): ip for ip in candidates}
        for job in as_completed(jobs):
            if job.result():
                publish(jobs[job])
                return jobs[job]


if __name__ == "__main__":
    if "--check" in sys.argv:
        sys.exit(
            0
            if current()
            and STAMP.exists()
            and time.time() - STAMP.stat().st_mtime < 150
            else 1
        )
    fails = tick = 0
    old = current()
    if not old:
        publish(None)
    while True:
        route = select(old, tick % 5 != 0 and not fails)
        if route:
            publish(route)
            STAMP.touch()
            old, fails = route, 0
            tick += 1
            time.sleep(40)
        else:
            fails += 1
            if fails >= 2 or not STAMP.exists():
                publish(None)
                STAMP.unlink(missing_ok=True)
                old = None
            time.sleep(12)
