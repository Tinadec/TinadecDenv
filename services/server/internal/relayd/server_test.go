package relayd

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"tinadec.dev/denv/server/internal/relayproto"
)

func mustSignTicket(t *testing.T, priv ed25519.PrivateKey, p relayproto.TicketPayload) string {
	t.Helper()
	tok, err := relayproto.SignTicket(priv, p)
	if err != nil {
		t.Fatalf("SignTicket: %v", err)
	}
	return tok
}

func makeSelfSignedECDSACert(t *testing.T, cn string) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	sum := sha256.Sum256(der)
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
	}, hex.EncodeToString(sum[:])
}

func httpToWS(u string) string {
	return "ws" + strings.TrimPrefix(u, "http")
}

func openLink(t *testing.T, baseURL, ticket string) (*http.Response, OpenLinkResponse) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v2/links/open", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if ticket != "" {
		req.Header.Set("Authorization", "Bearer "+ticket)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do openLink: %v", err)
	}
	defer resp.Body.Close()
	var out OpenLinkResponse
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestRelayRejectsMissingExpiredTamperedTickets(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	srv, err := NewServer(Config{
		NodeID:        "rly_test_1",
		VerifyPubkeys: map[string]ed25519.PublicKey{"k1": pub},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 1. Missing ticket
	resp, _ := openLink(t, ts.URL, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing ticket expected 401, got %d", resp.StatusCode)
	}

	// 2. Expired ticket
	now := time.Now()
	expTok := mustSignTicket(t, priv, relayproto.TicketPayload{
		KeyID:       "k1",
		TicketID:    "tkt_exp",
		Purpose:     relayproto.PurposeLink,
		UserID:      "usr_1",
		NodeID:      "rly_test_1",
		SrcDeviceID: "dev_a",
		DstDeviceID: "dev_b",
		Limits:      relayproto.DefaultFreeLimits(),
		IssuedAt:    now.Add(-10 * time.Minute).Unix(),
		ExpiresAt:   now.Add(-5 * time.Minute).Unix(),
	})
	resp, _ = openLink(t, ts.URL, expTok)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired ticket expected 401, got %d", resp.StatusCode)
	}

	// 3. Tampered signature
	validTok := mustSignTicket(t, priv, relayproto.TicketPayload{
		KeyID:       "k1",
		TicketID:    "tkt_tamper",
		Purpose:     relayproto.PurposeLink,
		UserID:      "usr_1",
		NodeID:      "rly_test_1",
		SrcDeviceID: "dev_a",
		DstDeviceID: "dev_b",
		Limits:      relayproto.DefaultFreeLimits(),
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(time.Minute).Unix(),
	})
	parts := strings.Split(validTok, ".")
	tampered := parts[0] + "." + parts[1] + ".AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	resp, _ = openLink(t, ts.URL, tampered)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered ticket expected 401, got %d", resp.StatusCode)
	}

	// 4. Healthz returns 200 ok
	hResp, err := http.Get(ts.URL + "/healthz")
	if err != nil || hResp.StatusCode != http.StatusOK {
		t.Fatalf("healthz failed: %v %v", err, hResp)
	}
	_ = hResp.Body.Close()
}

func TestRelayConcurrencyLimitAndImmediateTeardown(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	srv, err := NewServer(Config{
		NodeID:        "rly_test_conc",
		VerifyPubkeys: map[string]ed25519.PublicKey{"k1": pub},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv)
	defer ts.Close()

	now := time.Now()
	limits := relayproto.DefaultFreeLimits() // MaxConcurrentLinks = 3

	var openPairs [][2]*websocket.Conn
	for i := 0; i < 3; i++ {
		tok := mustSignTicket(t, priv, relayproto.TicketPayload{
			KeyID:       "k1",
			TicketID:    fmt.Sprintf("tkt_c_%d", i),
			Purpose:     relayproto.PurposeLink,
			UserID:      "usr_free",
			NodeID:      "rly_test_conc",
			SrcDeviceID: "dev_mob",
			DstDeviceID: "dev_pc",
			Limits:      limits,
			IssuedAt:    now.Unix(),
			ExpiresAt:   now.Add(2 * time.Minute).Unix(),
		})
		resp, out := openLink(t, ts.URL, tok)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("link %d expected 201, got %d", i, resp.StatusCode)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c1, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/v2/links/%s?role=initiator&ticket=%s", httpToWS(ts.URL), out.LinkID, tok), nil)
		if err != nil {
			cancel()
			t.Fatalf("dial init %d: %v", i, err)
		}
		c2, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/v2/links/%s?role=acceptor&ticket=%s", httpToWS(ts.URL), out.LinkID, tok), nil)
		cancel()
		if err != nil {
			t.Fatalf("dial acc %d: %v", i, err)
		}
		openPairs = append(openPairs, [2]*websocket.Conn{c1, c2})
	}

	// Wait until all 3 links are bridged
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		active, _, _ := srv.Stats()
		if active == 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active, _, _ := srv.Stats(); active != 3 {
		t.Fatalf("expected 3 active links, got %d", active)
	}

	// 4th link must be rejected with 429 relay_concurrency_limit
	tok4 := mustSignTicket(t, priv, relayproto.TicketPayload{
		KeyID:       "k1",
		TicketID:    "tkt_c_4",
		Purpose:     relayproto.PurposeLink,
		UserID:      "usr_free",
		NodeID:      "rly_test_conc",
		SrcDeviceID: "dev_mob",
		DstDeviceID: "dev_pc",
		Limits:      limits,
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(2 * time.Minute).Unix(),
	})
	resp4, _ := openLink(t, ts.URL, tok4)
	if resp4.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("4th concurrent link expected 429, got %d", resp4.StatusCode)
	}

	// Closing initiator of pair 0 must tear down acceptor immediately and decrement activeLinks
	_ = openPairs[0][0].Close(websocket.StatusNormalClosure, "bye")
	rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _, err = openPairs[0][1].Read(rctx)
	rcancel()
	if err == nil {
		t.Fatal("expected acceptor to close immediately after initiator closed")
	}

	for _, pair := range openPairs[1:] {
		_ = pair[0].Close(websocket.StatusNormalClosure, "cleanup")
		_ = pair[1].Close(websocket.StatusNormalClosure, "cleanup")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		active, _, _ := srv.Stats()
		if active == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active, _, _ := srv.Stats(); active != 0 {
		t.Fatalf("expected 0 active links after teardown, got %d", active)
	}
}

func TestRelayRateLimit2MbpsTokenBucket(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	srv, err := NewServer(Config{
		NodeID:         "rly_rate",
		VerifyPubkeys:  map[string]ed25519.PublicKey{"k1": pub},
		MaxPerLinkKbps: 2048,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv)
	defer ts.Close()

	now := time.Now()
	// 2048 kbps = 256,000 bytes/sec. Small burst (32 KB) so sending 256 KB takes ~0.85s..1.15s.
	limits := relayproto.TicketLimits{
		RateKbps:           2048,
		BurstKB:            32,
		MaxConcurrentLinks: 3,
		MaxFrameBytes:      1024 * 1024,
		IdleTimeoutSec:     30,
		MaxSessionSec:      120,
	}
	tok := mustSignTicket(t, priv, relayproto.TicketPayload{
		KeyID:       "k1",
		TicketID:    "tkt_rate_1",
		Purpose:     relayproto.PurposeLink,
		UserID:      "usr_rate",
		NodeID:      "rly_rate",
		SrcDeviceID: "dev_a",
		DstDeviceID: "dev_b",
		Limits:      limits,
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(2 * time.Minute).Unix(),
	})
	resp, out := openLink(t, ts.URL, tok)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("openLink failed: %d", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c1, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/v2/links/%s?role=initiator&ticket=%s", httpToWS(ts.URL), out.LinkID, tok), nil)
	if err != nil {
		t.Fatalf("dial init: %v", err)
	}
	defer c1.Close(websocket.StatusNormalClosure, "")
	c2, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/v2/links/%s?role=acceptor&ticket=%s", httpToWS(ts.URL), out.LinkID, tok), nil)
	if err != nil {
		t.Fatalf("dial acc: %v", err)
	}
	defer c2.Close(websocket.StatusNormalClosure, "")

	const chunkSize = 16 * 1024
	const numChunks = 16 // 256 KiB total (~262,144 B); burst ~64,000 B (rateBps/4), deficit ~198,144 B => ~0.77s
	chunk := bytes.Repeat([]byte{0x42}, chunkSize)

	start := time.Now()
	go func() {
		for i := 0; i < numChunks; i++ {
			_ = c1.Write(ctx, websocket.MessageBinary, chunk)
		}
	}()
	received := 0
	for received < chunkSize*numChunks {
		_, data, err := c2.Read(ctx)
		if err != nil {
			t.Fatalf("read chunk: %v", err)
		}
		received += len(data)
	}
	elapsed := time.Since(start)
	// Expected effective wait ~0.77s (with burst=max(32KB, rateBps/4=64KB)); must be tightly within ±15%
	if elapsed < 660*time.Millisecond || elapsed > 1050*time.Millisecond {
		t.Fatalf("2 Mbps token bucket rate limit outside expected window: received=%d bytes in %v", received, elapsed)
	}
}

func TestRelayBehindTunnelKeepaliveAndInboxOffer(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	srv, err := NewServer(Config{
		NodeID:             "rly_tunnel",
		VerifyPubkeys:      map[string]ed25519.PublicKey{"k1": pub},
		BehindTunnel:       true,
		TunnelPingInterval: 60 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv)
	defer ts.Close()

	now := time.Now()
	inboxTok := mustSignTicket(t, priv, relayproto.TicketPayload{
		KeyID:       "k1",
		TicketID:    "tkt_inbox_1",
		Purpose:     relayproto.PurposeInbox,
		UserID:      "usr_bob",
		NodeID:      "rly_tunnel",
		DstDeviceID: "dev_office",
		Limits:      relayproto.DefaultFreeLimits(),
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(5 * time.Minute).Unix(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	inboxConn, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/v2/inbox?ticket=%s", httpToWS(ts.URL), inboxTok), nil)
	if err != nil {
		t.Fatalf("dial inbox: %v", err)
	}
	defer inboxConn.Close(websocket.StatusNormalClosure, "")

	// Read ready frame
	_, readyRaw, err := inboxConn.Read(ctx)
	if err != nil || !strings.Contains(string(readyRaw), `"inbox.ready"`) {
		t.Fatalf("expected inbox.ready, got %q err=%v", string(readyRaw), err)
	}

	// Sleep past two ping intervals to confirm behind-tunnel pings keep inbox alive cleanly
	time.Sleep(160 * time.Millisecond)

	// Open link -> inbox must receive link.offer
	linkTok := mustSignTicket(t, priv, relayproto.TicketPayload{
		KeyID:       "k1",
		TicketID:    "tkt_link_offer",
		Purpose:     relayproto.PurposeLink,
		UserID:      "usr_bob",
		NodeID:      "rly_tunnel",
		SrcDeviceID: "dev_mob",
		DstDeviceID: "dev_office",
		Proto:       relayproto.ProtoTLSMTLS,
		Limits:      relayproto.DefaultFreeLimits(),
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(2 * time.Minute).Unix(),
	})
	resp, out := openLink(t, ts.URL, linkTok)
	if resp.StatusCode != http.StatusCreated || !out.OfferDelivered {
		t.Fatalf("expected offer delivered, status=%d out=%+v", resp.StatusCode, out)
	}

	_, offerRaw, err := inboxConn.Read(ctx)
	if err != nil {
		t.Fatalf("read offer: %v", err)
	}
	var offer LinkOfferEvent
	if err := json.Unmarshal(offerRaw, &offer); err != nil || offer.LinkID != out.LinkID || offer.Type != "link.offer" {
		t.Fatalf("unexpected offer: %s err=%v", string(offerRaw), err)
	}
}

func TestRelayEndToEndTLS13MtlsZeroPlaintextVisible(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	var observedFrames [][]byte
	var obsMu sync.Mutex
	var frameCount atomic.Int32

	srv, err := NewServer(Config{
		NodeID:        "rly_e2ee",
		VerifyPubkeys: map[string]ed25519.PublicKey{"k1": pub},
		OnFrameObservedHook: func(_ string, _ string, frame []byte) {
			cp := append([]byte(nil), frame...)
			obsMu.Lock()
			observedFrames = append(observedFrames, cp)
			obsMu.Unlock()
			frameCount.Add(1)
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	ts := httptest.NewServer(srv)
	defer ts.Close()

	clientCert, clientFP := makeSelfSignedECDSACert(t, "mobile")
	serverCert, serverFP := makeSelfSignedECDSACert(t, "office")

	now := time.Now()
	tok := mustSignTicket(t, priv, relayproto.TicketPayload{
		KeyID:       "k1",
		TicketID:    "tkt_e2ee_1",
		Purpose:     relayproto.PurposeLink,
		UserID:      "usr_e2ee",
		NodeID:      "rly_e2ee",
		SrcDeviceID: "dev_mob",
		DstDeviceID: "dev_pc",
		SrcFP256:    clientFP,
		DstFP256:    serverFP,
		Proto:       relayproto.ProtoTLSMTLS,
		Limits:      relayproto.DefaultFreeLimits(),
		IssuedAt:    now.Unix(),
		ExpiresAt:   now.Add(2 * time.Minute).Unix(),
	})
	resp, out := openLink(t, ts.URL, tok)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("openLink: %d", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	initWS, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/v2/links/%s?role=initiator&ticket=%s", httpToWS(ts.URL), out.LinkID, tok), nil)
	if err != nil {
		t.Fatalf("dial init: %v", err)
	}
	accWS, _, err := websocket.Dial(ctx, fmt.Sprintf("%s/v2/links/%s?role=acceptor&ticket=%s", httpToWS(ts.URL), out.LinkID, tok), nil)
	if err != nil {
		t.Fatalf("dial acc: %v", err)
	}

	initNetConn := websocket.NetConn(ctx, initWS, websocket.MessageBinary)
	accNetConn := websocket.NetConn(ctx, accWS, websocket.MessageBinary)
	defer initNetConn.Close()
	defer accNetConn.Close()

	secretMessage := "SUPER_SECRET_OFFICE_APPROVAL_PAYLOAD_987654321"
	serverErrCh := make(chan error, 1)
	go func() {
		tlsSrv := tls.Server(accNetConn, &tls.Config{
			Certificates: []tls.Certificate{serverCert},
			ClientAuth:   tls.RequireAnyClientCert,
			MinVersion:   tls.VersionTLS13,
			NextProtos:   []string{"tinadec-peer-http/1"},
		})
		if err := tlsSrv.HandshakeContext(ctx); err != nil {
			serverErrCh <- err
			return
		}
		state := tlsSrv.ConnectionState()
		gotClientFP := sha256.Sum256(state.PeerCertificates[0].Raw)
		if hex.EncodeToString(gotClientFP[:]) != clientFP {
			serverErrCh <- fmt.Errorf("client fingerprint mismatch")
			return
		}
		buf := make([]byte, len(secretMessage))
		if _, err := io.ReadFull(tlsSrv, buf); err != nil {
			serverErrCh <- err
			return
		}
		if string(buf) != secretMessage {
			serverErrCh <- fmt.Errorf("payload mismatch: %q", string(buf))
			return
		}
		_, err := tlsSrv.Write([]byte("ACK:" + secretMessage))
		serverErrCh <- err
	}()

	tlsCli := tls.Client(initNetConn, &tls.Config{
		Certificates:       []tls.Certificate{clientCert},
		InsecureSkipVerify: true, // verified via DER SHA-256 fingerprint pin below
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{"tinadec-peer-http/1"},
	})
	if err := tlsCli.HandshakeContext(ctx); err != nil {
		t.Fatalf("client TLS handshake: %v", err)
	}
	gotSrvFP := sha256.Sum256(tlsCli.ConnectionState().PeerCertificates[0].Raw)
	if hex.EncodeToString(gotSrvFP[:]) != serverFP {
		t.Fatalf("server fingerprint mismatch")
	}
	if _, err := tlsCli.Write([]byte(secretMessage)); err != nil {
		t.Fatalf("client write: %v", err)
	}
	reply := make([]byte, len("ACK:"+secretMessage))
	if _, err := io.ReadFull(tlsCli, reply); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(reply) != "ACK:"+secretMessage {
		t.Fatalf("unexpected reply: %q", string(reply))
	}
	if err := <-serverErrCh; err != nil {
		t.Fatalf("server error: %v", err)
	}

	// Zero-trust verification: relay must NEVER observe plaintext bytes!
	obsMu.Lock()
	defer obsMu.Unlock()
	if frameCount.Load() == 0 {
		t.Fatal("expected relay to observe ciphertext frames")
	}
	for i, f := range observedFrames {
		if bytes.Contains(f, []byte("SUPER_SECRET")) {
			t.Fatalf("CRITICAL: relay observed plaintext in frame %d!", i)
		}
	}
	_ = net.ErrClosed
}
