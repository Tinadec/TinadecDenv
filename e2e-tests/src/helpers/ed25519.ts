import crypto from 'node:crypto';

export interface Ed25519KeyPair {
  publicKeyPem: string;
  privateKeyPem: string;
  publicKeyRawHex: string;
  kid: string;
  jwk: Record<string, unknown>;
}

export type LicensePlanTier = 'free' | 'pro_expanded' | 'enterprise_custom';

export interface LicensePayload {
  channel_id: string;
  instance_pubkey_hex: string;
  plan_tier: LicensePlanTier;
  max_members: number;
  max_worker_devices: number;
  relay_enabled: boolean;
  allow_local_auth: boolean;
  grace_days: number;
  issued_at: number;
  expires_at: number;
}

export interface LicensePolicy {
  payload: LicensePayload;
  signature_b64: string;
  key_id?: string;
}

export type SignedLicenseFile = LicensePolicy;

export function base64UrlEncode(data: Uint8Array | string): string {
  const buf = typeof data === 'string' ? Buffer.from(data, 'utf8') : Buffer.from(data);
  return buf.toString('base64').replace(/=/g, '').replace(/\+/g, '-').replace(/\//g, '_');
}

export function base64UrlDecode(b64u: string): Buffer {
  const padded = b64u.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((b64u.length + 3) % 4);
  return Buffer.from(padded, 'base64');
}

export function sha256Hex(input: string | Uint8Array): string {
  return crypto.createHash('sha256').update(input).digest('hex');
}

function canonicalJson(value: unknown): string {
  if (value === null || typeof value !== 'object') {
    return JSON.stringify(value);
  }
  if (Array.isArray(value)) {
    return `[${value.map((v) => canonicalJson(v)).join(',')}]`;
  }
  const entries = Object.entries(value as Record<string, unknown>)
    .filter(([, v]) => v !== undefined)
    .sort(([a], [b]) => a.localeCompare(b));
  return `{${entries.map(([k, v]) => `${JSON.stringify(k)}:${canonicalJson(v)}`).join(',')}}`;
}

export function generateEd25519KeyPair(kid = `kid_${crypto.randomBytes(6).toString('hex')}`): Ed25519KeyPair {
  const { publicKey, privateKey } = crypto.generateKeyPairSync('ed25519');
  const publicKeyPem = publicKey.export({ type: 'spki', format: 'pem' }).toString();
  const privateKeyPem = privateKey.export({ type: 'pkcs8', format: 'pem' }).toString();
  const rawJwk = publicKey.export({ format: 'jwk' }) as Record<string, unknown>;
  const xBytes = base64UrlDecode(String(rawJwk.x));
  const publicKeyRawHex = xBytes.toString('hex');

  const jwk: Record<string, unknown> = {
    kty: 'OKP',
    crv: 'Ed25519',
    alg: 'EdDSA',
    use: 'sig',
    kid,
    x: rawJwk.x,
  };

  return {
    publicKeyPem,
    privateKeyPem,
    publicKeyRawHex,
    kid,
    jwk,
  };
}

export function publicKeyPemFromJwk(jwk: Record<string, unknown>): string {
  const keyObj = crypto.createPublicKey({ key: jwk as crypto.JsonWebKey, format: 'jwk' });
  return keyObj.export({ type: 'spki', format: 'pem' }).toString();
}

export function signJwtEdDsa(
  claims: Record<string, unknown>,
  privateKeyPem: string,
  kid: string,
): string {
  const header = { alg: 'EdDSA', typ: 'JWT', kid };
  const signingInput = `${base64UrlEncode(JSON.stringify(header))}.${base64UrlEncode(JSON.stringify(claims))}`;
  const sig = crypto.sign(null, Buffer.from(signingInput, 'utf8'), privateKeyPem);
  return `${signingInput}.${base64UrlEncode(sig)}`;
}

export function verifyJwtEdDsa(
  jwt: string,
  publicKeyPem: string,
  opts: { expectedAud?: string; expectedIss?: string; nowSec?: number } = {},
): {
  valid: boolean;
  header: Record<string, unknown>;
  payload: Record<string, unknown>;
  reason?: string;
} {
  const parts = jwt.split('.');
  if (parts.length !== 3) {
    return { valid: false, header: {}, payload: {}, reason: 'malformed_jwt_segments' };
  }
  const [hPart, pPart, sPart] = parts as [string, string, string];
  let header: Record<string, unknown> = {};
  let payload: Record<string, unknown> = {};
  try {
    header = JSON.parse(base64UrlDecode(hPart).toString('utf8')) as Record<string, unknown>;
    payload = JSON.parse(base64UrlDecode(pPart).toString('utf8')) as Record<string, unknown>;
  } catch {
    return { valid: false, header, payload, reason: 'invalid_jwt_json' };
  }

  if (header.alg !== 'EdDSA') {
    return { valid: false, header, payload, reason: `unexpected_alg_${String(header.alg)}` };
  }

  const signingInput = `${hPart}.${pPart}`;
  let sigValid = false;
  try {
    const sig = base64UrlDecode(sPart);
    sigValid = crypto.verify(null, Buffer.from(signingInput, 'utf8'), publicKeyPem, sig);
  } catch {
    sigValid = false;
  }
  if (!sigValid) {
    return { valid: false, header, payload, reason: 'invalid_signature' };
  }

  const nowSec = opts.nowSec ?? Math.floor(Date.now() / 1000);
  if (typeof payload.exp === 'number' && nowSec > payload.exp) {
    return { valid: false, header, payload, reason: 'token_expired' };
  }
  if (typeof payload.nbf === 'number' && nowSec < payload.nbf) {
    return { valid: false, header, payload, reason: 'token_not_yet_valid' };
  }
  if (opts.expectedAud !== undefined && payload.aud !== opts.expectedAud) {
    return { valid: false, header, payload, reason: 'audience_mismatch' };
  }
  if (opts.expectedIss !== undefined && payload.iss !== opts.expectedIss) {
    return { valid: false, header, payload, reason: 'issuer_mismatch' };
  }

  return { valid: true, header, payload };
}

export function signLicenseFile(
  payload: LicensePayload,
  privateKeyPem: string,
  keyId?: string,
): LicensePolicy {
  const canonical = canonicalJson(payload);
  const sig = crypto.sign(null, Buffer.from(canonical, 'utf8'), privateKeyPem);
  return {
    payload: { ...payload },
    signature_b64: sig.toString('base64'),
    ...(keyId ? { key_id: keyId } : {}),
  };
}

export function verifyLicenseFile(
  license: LicensePolicy,
  publicKeyPem: string,
  opts: { expectedChannelId?: string; expectedInstancePubkeyHex?: string; nowMs?: number } = {},
): { valid: boolean; reason?: string } {
  if (
    !license ||
    typeof license !== 'object' ||
    !license.payload ||
    typeof license.payload !== 'object' ||
    typeof license.signature_b64 !== 'string' ||
    typeof license.payload.channel_id !== 'string' ||
    typeof license.payload.instance_pubkey_hex !== 'string' ||
    typeof license.payload.expires_at !== 'number' ||
    !Number.isFinite(license.payload.expires_at)
  ) {
    return { valid: false, reason: 'malformed_license_envelope' };
  }

  const canonical = canonicalJson(license.payload);
  let sigOk = false;
  try {
    const sigBytes = Buffer.from(license.signature_b64, 'base64');
    sigOk = sigBytes.length === 64 && crypto.verify(null, Buffer.from(canonical, 'utf8'), publicKeyPem, sigBytes);
  } catch {
    sigOk = false;
  }
  if (!sigOk) {
    return { valid: false, reason: 'invalid_license_signature' };
  }

  if (opts.expectedChannelId && license.payload.channel_id !== opts.expectedChannelId) {
    return { valid: false, reason: 'license_binding_mismatch' };
  }
  if (
    opts.expectedInstancePubkeyHex &&
    license.payload.instance_pubkey_hex.toLowerCase() !== opts.expectedInstancePubkeyHex.toLowerCase()
  ) {
    return { valid: false, reason: 'license_binding_mismatch' };
  }
  const nowMs = opts.nowMs ?? Date.now();
  if (license.payload.expires_at > 0 && nowMs > license.payload.expires_at) {
    return { valid: false, reason: 'license_expired' };
  }

  return { valid: true };
}

export function corruptLicenseSignature(license: LicensePolicy): LicensePolicy {
  const chars = license.signature_b64.split('');
  if (chars.length === 0) {
    return { ...license, signature_b64: 'AAAA' };
  }
  const idx = Math.floor(chars.length / 2);
  chars[idx] = chars[idx] === 'A' ? 'B' : 'A';
  return {
    ...license,
    payload: { ...license.payload },
    signature_b64: chars.join(''),
  };
}
