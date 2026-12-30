# RB750Gr3 throughput control

With the checker running, a separate nice 10 Go softfloat client fetched
5 MiB of random bytes per request over a direct LAN Tailscale path.
The client ran outside the checker cgroup. HTTPS trusted only the temporary
test certificate.

| Transfer | Body Mbit/s | Including connection Mbit/s |
|---|---:|---:|
| HTTP | 22.43 | 22.13 |
| HTTPS | 5.91 | 5.82 |
| HTTPS reused connection | 6.30 | 6.29 |

All three returned HTTP 200 and 5242880 bytes. The checker consumed
14.59 CPU seconds during approximately 16 seconds. This test isolates
the public WAN from the measurement. It does not establish a ceiling
for Mihomo protocols. A sub-20 HTTPS result can reflect the router itself.
