"""Bounded independent UDP counters for the isolated router fixture."""
import argparse
import json
import socket
import struct
import time

PAYLOAD = 1200
HEADER = struct.Struct("!I")

def packet_count(rate, duration):
    return int(rate * duration / (PAYLOAD * 8))

def send(host, port, duration, rate):
    count = packet_count(rate, duration)
    sent = 0
    start = time.monotonic()
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.settimeout(.1)
        for seq in range(count):
            target = start + seq * duration / count
            now = time.monotonic()
            if now >= start + duration:
                break
            if target > now:
                time.sleep(target - now)
            try:
                sock.sendto(HEADER.pack(seq) + bytes(PAYLOAD - HEADER.size), (host, port))
                sent += 1
            except OSError:
                pass
    return dict(sent=sent, planned=count)

def receive(host, port, duration):
    seen = set()
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 1024 * 1024)
        sock.bind((host, port))
        sock.settimeout(.2)
        print("UDP_READY", flush=True)
        end = time.monotonic() + duration
        while time.monotonic() < end:
            try:
                data, _ = sock.recvfrom(PAYLOAD + 1)
            except socket.timeout:
                continue
            if len(data) == PAYLOAD:
                seq, = HEADER.unpack_from(data)
                if seq < 100000:
                    seen.add(seq)
    return dict(received=len(seen))

def summarize(tx, rx, rate, duration):
    planned = packet_count(rate, duration)
    sent = tx.get("sent", 0)
    received = rx.get("received", 0)
    valid = (planned > 0 and tx.get("planned") == planned and
             .98 * planned <= sent <= planned and 0 <= received <= sent and "received" in rx)
    return dict(udp_ok=valid, sent=sent, received=received, planned=planned,
                mbps=received * PAYLOAD * 8 / duration / 1e6,
                udp_loss=(100 * (sent-received)/sent if sent and received<=sent else 100.))

def main():
    p = argparse.ArgumentParser()
    p.add_argument("mode", choices=("send","receive"))
    p.add_argument("host")
    p.add_argument("port", type=int)
    p.add_argument("duration", type=float)
    p.add_argument("rate", type=int, nargs="?", default=1_000_000)
    a = p.parse_args()
    if a.host not in ("198.51.100.1","127.0.0.1") or not 1<=a.duration<=20 or not 1<=a.rate<=4_000_000:
        p.error("invalid isolated fixture arguments")
    result = send(a.host,a.port,a.duration,a.rate) if a.mode=="send" else receive(a.host,a.port,a.duration)
    print(json.dumps(result),flush=True)

if __name__=="__main__":
    main()
