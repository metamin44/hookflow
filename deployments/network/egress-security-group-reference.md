# Portable L3/L4 Egress Security Group & Edge WAF Reference (OD-P14-03 / OD-P14-08)

Application-level SSRF defenses (`internal/platform/destination`) and in-process API rate limits (`internal/app/management/ratelimit.go`) are **defense-in-depth** controls and **do not replace** network-layer egress containment or edge WAF/load-balancer rate limiting.

## 1. Worker Egress Firewall / Security Group Rules (Cloud-Agnostic)

Apply to every Delivery Worker host/pod/task (direct pinned-IP HTTPS delivery, `Proxy: nil`):

| Direction | Destination | Protocol / Port | Action | Purpose |
| :--- | :--- | :--- | :---: | :--- |
| Egress | Internal DNS resolver(s) | UDP/TCP `53` | Allow | Hostname resolution |
| Egress | PostgreSQL primary/pooler CIDR | TCP `5432` | Allow | Authoritative state (TLS) |
| Egress | RabbitMQ broker CIDR | TCP `5671` | Allow | AMQPS consumption only (block `15671`/`15672` Management API!) |
| Egress | `169.254.169.254/32`, `169.254.0.0/16`, `fe80::/10` | Any | **Deny** | Block cloud instance metadata & link-local |
| Egress | RFC 1918 (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`), CGNAT (`100.64.0.0/10`), ULA (`fc00::/7`), loopback | Any (except explicit DB/RMQ/DNS above) | **Deny** | Block lateral movement / internal SSRF |
| Egress | Public Internet (`0.0.0.0/0`, `::/0`) via dedicated Egress NAT | TCP `443` only | Allow | Webhook HTTPS delivery (stable egress IPs) |
| Egress | All other ports/destinations | Any | **Deny** | Default-deny egress |

## 2. Outbox Publisher & API Egress Rules

- **API (`cmd/api`):** Allow egress ONLY to PostgreSQL (`5432`) and configured KMS endpoint (once Batch 3B is deployed). Deny all general internet egress and RabbitMQ access.
- **Outbox Publisher (`cmd/outbox-publisher`):** Allow egress ONLY to PostgreSQL (`5432`) and RabbitMQ AMQPS (`5671`). Deny RabbitMQ Management ports (`15671`/`15672`) and general internet egress.
- **Broker Bootstrap (`cmd/broker-bootstrap`):** Deploy-time job only; allow egress to RabbitMQ AMQPS (`5671`) and Management HTTPS (`15671`).

## 3. Edge WAF / Load Balancer Rate-Limiting Guidance (OD-P14-08)

- HookFlow's in-process rate limiter is **per-replica** (not globally exact across multiple API instances) and uses no Redis in V1.
- Place an L7 reverse proxy / Edge WAF in front of `cmd/api` to enforce global per-IP flood protection before traffic reaches API replicas (protecting Argon2id verification slots).
- Configure `HOOKFLOW_TRUSTED_PROXY_CIDRS` **only** with the exact CIDR(s) of your trusted L7 proxy/LB. When unset, HookFlow uses `RemoteAddr` strictly and ignores `X-Forwarded-For` to prevent spoofing.
