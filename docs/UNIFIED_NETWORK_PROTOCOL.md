# TinadecDenv Unified Network & Zero-Trust Relay Protocol (v2)

> **Status**: Design Specification v1.0
> **Audience**: Open-source contributors, self-host operators, community relay node maintainers, and client implementers (`TinadecDenv`, `TinadecOffice` Desktop / Mobile / Web PWA).

---

## 1. Overview & Design Principles

The **TinadecDenv Unified Network** connects Denv workspaces, `TinadecOffice` desktop nodes, native mobile clients, and browser PWA remote controllers under a single identity, discovery, and zero-trust transport protocol.

Core invariants:

1. **Unified Identity & Discovery**: All devices and relay/tunnel nodes authenticate via unified Lincube OIDC (`auth.lincube.top`) and register under the canonical network directory (`denv.lincube.top`). Self-hosted servers, Cloudflare Tunnel origins, and relay nodes are first-class citizens in the same directory rather than isolated silos.
2. **Direct-First Connectivity Ladder (`L1 -> L2 -> L3`)**:
   - **L1 Direct**: LAN / mDNS direct mTLS, STUN/ICE P2P hole punching.
   - **L2 Private Mesh & Tunnels**: Tailscale (`tsnet`), user-operated Cloudflare Tunnels (`cloudflared`).
   - **L3 Zero-Trust Blind-Forwarding Relay & TURN**: Stateless `denv-relayd` WSS blind-forwarding nodes (plus standard TURN for real-time WebRTC audio/video).
3. **100% End-to-End Encryption (Zero-Trust Relay)**:
   - Relay nodes **never** see plaintext application traffic, session credentials, or pairing secrets.
   - Native clients run **TLS 1.3 mTLS** with strict X.509 DER `SHA-256` fingerprint pinning directly over the relay byte stream.
   - Browser/PWA clients run **`tinadec-peer-e2ee-web/1`** (ephemeral ECDH P-256 + HKDF-SHA256 + AES-256-GCM bound to the pinned peer certificate fingerprint).
4. **Stateless Rate-Limited Relays**: Relay nodes do not connect to the control-plane database. Enforcement parameters (`rate_kbps`, `max_concurrent_links`, `max_frame_bytes`, TTL) are cryptographically signed inside short-lived Ed25519 tickets.

---

## 2. Four-Tier Node Pool Model

Every relay or tunnel node registered in the Denv unified network declares a `scope` and a `transport_backend`:

| Scope | Who Can Register | Who Can Route Through It |
| :--- | :--- | :--- |
| `official` | Official network operators | All authenticated Lincube accounts (free tier rate-limited without monthly byte cap; higher limits on paid plans) |
| `space` | Space / channel owners & admins | Members of that specific Space |
| `personal` | Any authenticated Lincube user | Devices owned by the same account |
| `community` | Authenticated users opting in to share bandwidth | Users who enable community relays, subject to automated health & integrity probes |

Supported `transport_backend` values:

- `denv_relayd_direct`: Public HTTPS/WSS `denv-relayd` instance (direct TLS termination).
- `denv_relayd_cf_tunnel`: `denv-relayd --behind-tunnel` exposed via a user's Cloudflare Tunnel (`cloudflared`), with automatic 25s WebSocket keepalive pings to avoid proxy idle disconnects.
- `cf_tunnel_origin`: Self-hosted `denv-selfhost` exposed via Cloudflare Tunnel for L2 direct HTTPS access.
- `turn_coturn` / `turn_cf_realtime`: Standard TURN endpoints for WebRTC media streams.

### Routing Priority Order

Clients rank healthy candidates strictly as:

1. `L1`: `lan` → `p2p_ice`
2. `L2`: `tailscale` → `cf_tunnel_origin`
3. `L3`: `personal` relay → `space` relay → `official` relay → `community` relay (only if opted in and healthy)

---

## 3. Stateless Ed25519 Relay Ticket Specification (v2)

Format: `v2.<base64url(payload_json)>.<base64url(ed25519_signature)>`

Relay nodes verify the signature against the published control-plane Relay Ticket Verification Public Keys (`kid`-indexed for seamless key rotation).

```json
{
  "kid": "rly_key_2026_01",
  "tid": "tkt_01j...",
  "purpose": "link",
  "user_id": "usr_...",
  "tier": "free",
  "node_id": "rly_...",
  "src_device_id": "dev_mobile_01",
  "dst_device_id": "dev_office_01",
  "src_fp256": "64-hex-lowercase-sha256",
  "dst_fp256": "64-hex-lowercase-sha256",
  "proto": "tls_mtls",
  "limits": {
    "rate_kbps": 2048,
    "burst_kb": 512,
    "max_concurrent_links": 3,
    "max_frame_bytes": 4194304,
    "idle_timeout_sec": 90,
    "max_session_sec": 14400
  },
  "iat": 1798387200,
  "exp": 1798387260
}
```

- `purpose = "inbox"`: Authorizes a target device to maintain a signaling listener on `WS /v2/inbox` (short renewable TTL).
- `purpose = "link"`: Authorizes a single peer-to-peer blind-forwarding tunnel (60s redeem TTL, single-use).
- `proto`: `"tls_mtls"` (native Desktop/Mobile/Denv) or `"e2ee_web_v1"` (Browser/PWA).

---

## 4. `denv-relayd` Wire Protocol (Go Single Binary)

`denv-relayd` is designed as a lightweight, zero-dependency Go binary compatible with the blind-forwarding semantics established in `TinadecOffice`:

| Endpoint | Role | Behavior |
| :--- | :--- | :--- |
| `GET /healthz` | Health probe | Returns node version, protocol version (`v2`), and anonymous capacity status |
| `WS /v2/inbox?ticket=<inbox_ticket>` | Acceptor (Target Device) | Verifies Ed25519 ticket; receives `link.offer` JSON frames when an authorized peer initiates a tunnel |
| `POST /v2/links/open` | Initiator | Verifies `link` ticket & per-user concurrent link ceiling; creates an ephemeral 30s rendezvous slot `link_id` and pushes `link.offer` to the acceptor's inbox |
| `WS /v2/links/{link_id}?role=initiator\|acceptor&ticket=<link_ticket>` | Both Peers | Upgrades to binary WebSocket, binds the two halves, and blindly forwards opaque ciphertext frames under per-link token-bucket rate limiting (`limits.rate_kbps`) |

Operational guarantees:

- Closing either WebSocket immediately tears down the counterpart and purges `link_id` from memory.
- Frame sizes exceeding `limits.max_frame_bytes` terminate the link with WebSocket close code `1009`.
- Self-hosted operators can enforce local hard ceilings via CLI flags (`--max-total-mbps`, `--max-links`, `--max-per-link-kbps`) that take the stricter bound against ticket limits.
- `--behind-tunnel` enables 25-second WebSocket Ping frames and trusted proxy header handling for clean deployment behind Cloudflare Tunnel (`cloudflared`).

---

## 5. End-to-End Encryption Profiles

### 5.1 Native Profile (`tls_mtls`)

Used by `TinadecOffice` Desktop, `TinadecOffice` Go Mobile (`apps/mobile`), and `denv-selfhost`:

- Raw binary WebSocket frames from `/v2/links/{link_id}` are adapted into a full-duplex byte stream (`net.Conn` in Go / `Duplex` in Node/Bun).
- Endpoints perform a full **TLS 1.3 mutual authentication handshake** with ALPN `tinadec-peer-http/1` or `tinadec-peer-devserver/1`.
- Both sides strictly pin the remote X.509 certificate DER `SHA-256` digest against the paired `cert_fingerprint256`. Any mismatch aborts immediately with `fingerprint_mismatch`.

### 5.2 Browser / PWA Profile (`tinadec-peer-e2ee-web/1`)

Used when a browser cannot open raw TLS sockets inside WebSockets, preserving the exact same zero-trust guarantee across `official` and `community` relays:

1. **Identity Binding**: Browser holds a non-extractable ECDSA P-256 identity keypair in IndexedDB and completes explicit pairing with the target desktop host (recording the host's pinned `cert_fingerprint256`).
2. **Ephemeral Authenticated Handshake**:
   - Browser sends `ClientHello`: ephemeral ECDH P-256 public key `eph_c`, `client_device_id`, 32-byte `client_nonce`, timestamp, signed by the browser's identity key.
   - Desktop host verifies the browser's grant and signature, responds with `ServerHello`: ephemeral ECDH P-256 public key `eph_s`, `server_device_id`, 32-byte `server_nonce`, `server_cert_der`, signed by the desktop's X.509 private key over `SHA-256(ClientHello || ServerHello_body)`.
   - Browser computes `SHA-256(server_cert_der)` and verifies exact equality with its pinned `cert_fingerprint256`, then verifies the `ServerHello` signature using the certificate's public key.
3. **Symmetric Framing**:
   - Derive directional keys via `HKDF-SHA256(ECDH(eph_c, eph_s), salt=client_nonce||server_nonce, info="tinadec-peer-e2ee-web/1")` producing `k_c2s`, `k_s2c`, and directional 4-byte `iv_prefix`.
   - Encrypt every multiplexed application frame with **AES-256-GCM** using 12-byte nonce `iv_prefix || uint64_be(seq)` (strictly monotonic sequence check against replay) and AAD `link_id || direction || seq`.

---

## 6. Self-Hosting a Relay or Cloudflare Tunnel Node

Self-hosted users and teams can bring their own infrastructure into the unified network in two modes:

1. **Direct VPS Mode**:
   - Run `denv-relayd` behind Caddy/TLS on a public domain.
   - Authenticate once with your Lincube account (`denv-relayd register --scope personal|space|community`) to receive your `node_id` and bind the control-plane verification public keys.
2. **Zero-Public-IP Cloudflare Tunnel Mode**:
   - Run `denv-relayd --behind-tunnel` alongside `cloudflared` pointing a hostname on your own Cloudflare Free account to `http://127.0.0.1:48741`.
   - Register the tunnel URL under your Lincube account (`transport_backend = denv_relayd_cf_tunnel`).
   - All your Desktop, Mobile, and Space devices automatically discover and prefer your node with zero manual URL copying.

---

## 7. Community Pool Integrity & Trust

To make the `community` pool safe by default:

- **Automated Probe Gate**: Newly registered community nodes start in `pending_probe` and must pass automated end-to-end ciphertext loopback probes (verifying zero byte modification, acceptable RTT, and clean teardown) before receiving traffic.
- **Zero-Tolerance Tamper Quarantine**: Because both `tls_mtls` and `tinadec-peer-e2ee-web/1` pin device certificate fingerprints end-to-end, any MITM or frame tampering attempt is cryptographically detected by clients and automatically quarantines the offending node.
- **User Choice**: Clients allow users to choose between Official/Own nodes only or enabling Community nodes as an opt-in acceleration/fallback pool.
