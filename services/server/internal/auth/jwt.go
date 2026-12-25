package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// JWK represents a JSON Web Key supporting EdDSA (OKP/Ed25519), ES256 (EC/P-256),
// ES384 (EC/P-384), and RS256 (RSA) for both internal issuance and external OIDC IdP verification.
type JWK struct {
	Kty string  `json:"kty"`
	Crv string  `json:"crv,omitempty"`
	Kid string  `json:"kid"`
	Use string  `json:"use,omitempty"`
	Alg string  `json:"alg,omitempty"`
	X   string  `json:"x,omitempty"`
	Y   *string `json:"y,omitempty"`
	N   string  `json:"n,omitempty"`
	E   string  `json:"e,omitempty"`
}

func (j JWK) ToProtocolDto() protocol.JwkDto {
	return protocol.JwkDto{
		Kty: j.Kty,
		Crv: j.Crv,
		Kid: j.Kid,
		Use: j.Use,
		Alg: j.Alg,
		X:   j.X,
		Y:   j.Y,
	}
}

func JWKsFromDtos(dtos []protocol.JwkDto) []JWK {
	out := make([]JWK, 0, len(dtos))
	for _, d := range dtos {
		out = append(out, JWK{
			Kty: d.Kty,
			Crv: d.Crv,
			Kid: d.Kid,
			Use: d.Use,
			Alg: d.Alg,
			X:   d.X,
			Y:   d.Y,
		})
	}
	return out
}

// SigningKey holds an Ed25519 signing keypair and key ID.
type SigningKey struct {
	Kid        string
	PrivateKey ed25519.PrivateKey
	PublicKey  ed25519.PublicKey
}

type persistedSigningKey struct {
	Kid      string `json:"kid"`
	PKCS8PEM string `json:"pkcs8_pem"`
}

// GenerateSigningKey generates a fresh Ed25519 SigningKey.
func GenerateSigningKey(kid string) (*SigningKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("auth: generate ed25519 key: %w", err)
	}
	if kid == "" {
		var rnd [6]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, fmt.Errorf("auth: generate kid: %w", err)
		}
		kid = "kid_" + hex.EncodeToString(rnd[:])
	}
	return &SigningKey{
		Kid:        kid,
		PrivateKey: priv,
		PublicKey:  pub,
	}, nil
}

func (k *SigningKey) JWK() protocol.JwkDto {
	return protocol.JwkDto{
		Kty: "OKP",
		Crv: "Ed25519",
		Kid: k.Kid,
		Use: "sig",
		Alg: "EdDSA",
		X:   base64.RawURLEncoding.EncodeToString(k.PublicKey),
	}
}

func (k *SigningKey) ExtendedJWK() JWK {
	return JWK{
		Kty: "OKP",
		Crv: "Ed25519",
		Kid: k.Kid,
		Use: "sig",
		Alg: "EdDSA",
		X:   base64.RawURLEncoding.EncodeToString(k.PublicKey),
	}
}

func (k *SigningKey) PrivateKeyPEM() (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k.PrivateKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

func (k *SigningKey) PublicKeyPEM() (string, error) {
	der, err := x509.MarshalPKIXPublicKey(k.PublicKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

func ParseSigningKeyFromPEM(pemStr, kid string) (*SigningKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("auth: invalid PEM block")
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("auth: parse pkcs8 private key: %w", err)
	}
	priv, ok := keyAny.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("auth: private key is not Ed25519")
	}
	pub := priv.Public().(ed25519.PublicKey)
	if kid == "" {
		sum := sha256.Sum256(pub)
		kid = "kid_" + hex.EncodeToString(sum[:6])
	}
	return &SigningKey{
		Kid:        kid,
		PrivateKey: priv,
		PublicKey:  pub,
	}, nil
}

// LoadOrCreateSigningKey loads an Ed25519 signing key from pemPath or InstanceStateStore,
// or generates and persists a new key if none exists yet.
func LoadOrCreateSigningKey(ctx context.Context, kv store.InstanceStateStore, kvKey, pemPath string, nowMs int64) (*SigningKey, error) {
	if pemPath != "" {
		raw, err := os.ReadFile(pemPath)
		if err == nil {
			return ParseSigningKeyFromPEM(string(raw), "")
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("auth: read signing key %s: %w", pemPath, err)
		}
		k, err := GenerateSigningKey("")
		if err != nil {
			return nil, err
		}
		pemStr, err := k.PrivateKeyPEM()
		if err != nil {
			return nil, err
		}
		if dir := filepath.Dir(pemPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(pemPath, []byte(pemStr), 0o600); err != nil {
			return nil, err
		}
		return k, nil
	}

	if kv != nil && kvKey != "" {
		raw, err := kv.GetInstanceKV(ctx, kvKey)
		if err == nil && strings.TrimSpace(raw) != "" {
			var p persistedSigningKey
			if jsonErr := json.Unmarshal([]byte(raw), &p); jsonErr == nil && p.PKCS8PEM != "" {
				return ParseSigningKeyFromPEM(p.PKCS8PEM, p.Kid)
			}
			return ParseSigningKeyFromPEM(raw, "")
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		k, err := GenerateSigningKey("")
		if err != nil {
			return nil, err
		}
		pemStr, err := k.PrivateKeyPEM()
		if err != nil {
			return nil, err
		}
		payload, err := json.Marshal(persistedSigningKey{Kid: k.Kid, PKCS8PEM: pemStr})
		if err != nil {
			return nil, err
		}
		if err := kv.SetInstanceKV(ctx, kvKey, string(payload), nowMs); err != nil {
			return nil, err
		}
		return k, nil
	}

	return GenerateSigningKey("")
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ,omitempty"`
	Kid string `json:"kid,omitempty"`
}

func marshalCompactNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

// SignJWT signs claims with Ed25519 (EdDSA) and returns a compact JWS string.
func SignJWT(key *SigningKey, claims any) (string, error) {
	if key == nil || len(key.PrivateKey) != ed25519.PrivateKeySize {
		return "", errors.New("auth: invalid Ed25519 signing key")
	}
	hdrBytes, err := marshalCompactNoEscape(jwtHeader{
		Alg: "EdDSA",
		Typ: "JWT",
		Kid: key.Kid,
	})
	if err != nil {
		return "", err
	}
	claimBytes, err := marshalCompactNoEscape(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." +
		base64.RawURLEncoding.EncodeToString(claimBytes)
	sig := ed25519.Sign(key.PrivateKey, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyJWTOpts configures JWT validation.
type VerifyJWTOpts struct {
	ExpectedIss string
	ExpectedAud string
	NowSec      int64
	RequireExp  bool
}

// VerifyJWTWithDtos verifies a compact JWT against protocol.JwkDto keys.
func VerifyJWTWithDtos(token string, keys []protocol.JwkDto, opts VerifyJWTOpts) (TokenClaims, error) {
	return VerifyJWT(token, JWKsFromDtos(keys), opts)
}

// VerifyJWT verifies a compact JWS/JWT (EdDSA, ES256, ES384, or RS256) against candidate JWKs.
// Signature and temporal claims (exp, nbf, iss) are validated before audience (aud)
// so callers can distinguish ErrUnauthorized from ErrInvalidTicketAudience.
func VerifyJWT(token string, keys []JWK, opts VerifyJWTOpts) (TokenClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "malformed JWT segments", nil)
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "invalid JWT header encoding", err)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "invalid JWT payload encoding", err)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "invalid JWT signature encoding", err)
	}

	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "invalid JWT header JSON", err)
	}
	if hdr.Alg == "" || strings.EqualFold(hdr.Alg, "none") {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "unsupported or none JWT algorithm", nil)
	}
	if hdr.Alg != "EdDSA" && hdr.Alg != "ES256" && hdr.Alg != "ES384" && hdr.Alg != "RS256" {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "unsupported JWT algorithm: "+hdr.Alg, nil)
	}

	signingInput := []byte(parts[0] + "." + parts[1])
	verified := false
	matchedKid := false
	for _, k := range keys {
		if hdr.Kid != "" && k.Kid != "" && hdr.Kid != k.Kid {
			continue
		}
		if hdr.Kid != "" && k.Kid == "" {
			continue
		}
		matchedKid = true
		if verifyWithJWK(hdr.Alg, k, signingInput, sigBytes) {
			verified = true
			break
		}
	}
	if !verified {
		msg := "invalid JWT signature"
		if hdr.Kid != "" && !matchedKid {
			msg = "unknown JWT key id"
		}
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, msg, nil)
	}

	claims, audList, hasExp, hasNbf, err := parseTokenClaims(payloadBytes)
	if err != nil {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "invalid JWT claims", err)
	}

	nowSec := opts.NowSec
	if nowSec == 0 {
		nowSec = time.Now().Unix()
	}
	if opts.RequireExp && !hasExp {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "JWT missing exp claim", nil)
	}
	if hasExp && nowSec > claims.Exp {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "JWT expired", nil)
	}
	if hasNbf && nowSec < claims.NBF {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "JWT not yet valid", nil)
	}
	if opts.ExpectedIss != "" && claims.Iss != opts.ExpectedIss {
		return TokenClaims{}, newAuthError(ErrUnauthorized.HTTPStatus, ErrUnauthorized.Code, "JWT issuer mismatch", nil)
	}
	if opts.ExpectedAud != "" {
		if !slices.Contains(audList, opts.ExpectedAud) {
			return claims, newAuthError(ErrInvalidTicketAudience.HTTPStatus, ErrInvalidTicketAudience.Code, "JWT audience mismatch", nil)
		}
		claims.Aud = opts.ExpectedAud
	}

	return claims, nil
}

func verifyWithJWK(alg string, k JWK, signingInput, sigBytes []byte) bool {
	if k.Alg != "" && k.Alg != alg {
		return false
	}
	switch alg {
	case "EdDSA":
		if k.Kty != "OKP" || k.Crv != "Ed25519" {
			return false
		}
		pubBytes, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil || len(pubBytes) != ed25519.PublicKeySize || len(sigBytes) != ed25519.SignatureSize {
			return false
		}
		return ed25519.Verify(ed25519.PublicKey(pubBytes), signingInput, sigBytes)

	case "ES256":
		if k.Kty != "EC" || k.Crv != "P-256" || k.Y == nil {
			return false
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil || len(xBytes) == 0 || len(xBytes) > 32 {
			return false
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(*k.Y)
		if err != nil || len(yBytes) == 0 || len(yBytes) > 32 {
			return false
		}
		if len(sigBytes) != 64 {
			return false
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xBytes),
			Y:     new(big.Int).SetBytes(yBytes),
		}
		if !isValidECPublicKey(pub) {
			return false
		}
		r := new(big.Int).SetBytes(sigBytes[:32])
		s := new(big.Int).SetBytes(sigBytes[32:])
		digest := sha256.Sum256(signingInput)
		return ecdsa.Verify(pub, digest[:], r, s)

	case "ES384":
		if k.Kty != "EC" || k.Crv != "P-384" || k.Y == nil {
			return false
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil || len(xBytes) == 0 || len(xBytes) > 48 {
			return false
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(*k.Y)
		if err != nil || len(yBytes) == 0 || len(yBytes) > 48 {
			return false
		}
		if len(sigBytes) != 96 {
			return false
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P384(),
			X:     new(big.Int).SetBytes(xBytes),
			Y:     new(big.Int).SetBytes(yBytes),
		}
		if !isValidECPublicKey(pub) {
			return false
		}
		r := new(big.Int).SetBytes(sigBytes[:48])
		s := new(big.Int).SetBytes(sigBytes[48:])
		digest := sha512.Sum384(signingInput)
		return ecdsa.Verify(pub, digest[:], r, s)

	case "RS256":
		if k.Kty != "RSA" || k.N == "" || k.E == "" {
			return false
		}
		nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil || len(nBytes) == 0 {
			return false
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 8 {
			return false
		}
		eVal := new(big.Int).SetBytes(eBytes)
		if !eVal.IsInt64() || eVal.Int64() < 3 {
			return false
		}
		pub := &rsa.PublicKey{
			N: new(big.Int).SetBytes(nBytes),
			E: int(eVal.Int64()),
		}
		digest := sha256.Sum256(signingInput)
		return rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes) == nil

	default:
		return false
	}
}

func isValidECPublicKey(pub *ecdsa.PublicKey) bool {
	if pub == nil || pub.X == nil || pub.Y == nil {
		return false
	}
	ecdhKey, err := pub.ECDH()
	return err == nil && ecdhKey != nil
}

func parseTokenClaims(payloadBytes []byte) (claims TokenClaims, audList []string, hasExp, hasNbf bool, err error) {
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(payloadBytes, &raw); err != nil {
		return TokenClaims{}, nil, false, false, err
	}
	readStr := func(key string) string {
		v, ok := raw[key]
		if !ok || string(v) == "null" {
			return ""
		}
		var s string
		if json.Unmarshal(v, &s) == nil {
			return s
		}
		return ""
	}
	readInt64 := func(key string) (int64, bool, error) {
		v, ok := raw[key]
		if !ok || string(v) == "null" {
			return 0, false, nil
		}
		var n int64
		if err := json.Unmarshal(v, &n); err == nil {
			return n, true, nil
		}
		var f float64
		if err := json.Unmarshal(v, &f); err == nil {
			return int64(f), true, nil
		}
		return 0, false, fmt.Errorf("claim %s is not numeric", key)
	}

	claims.Iss = readStr("iss")
	claims.Sub = readStr("sub")
	claims.SID = readStr("sid")
	claims.DeviceID = readStr("device_id")
	claims.Handle = readStr("handle")
	claims.Name = readStr("name")
	claims.AvatarURL = readStr("avatar_url")
	claims.Email = readStr("email")
	claims.JTI = readStr("jti")
	if sv, hasSV, svErr := readInt64("session_version"); svErr != nil {
		return TokenClaims{}, nil, false, false, svErr
	} else if hasSV {
		claims.SessionVersion = int(sv)
	}

	if audRaw, ok := raw["aud"]; ok && string(audRaw) != "null" {
		var single string
		if json.Unmarshal(audRaw, &single) == nil {
			claims.Aud = single
			if single != "" {
				audList = []string{single}
			}
		} else {
			var arr []string
			if json.Unmarshal(audRaw, &arr) == nil {
				audList = arr
				if len(arr) > 0 {
					claims.Aud = arr[0]
				}
			}
		}
	}

	claims.IAT, _, err = readInt64("iat")
	if err != nil {
		return TokenClaims{}, nil, false, false, err
	}
	claims.NBF, hasNbf, err = readInt64("nbf")
	if err != nil {
		return TokenClaims{}, nil, false, false, err
	}
	claims.Exp, hasExp, err = readInt64("exp")
	if err != nil {
		return TokenClaims{}, nil, false, false, err
	}
	return claims, audList, hasExp, hasNbf, nil
}
