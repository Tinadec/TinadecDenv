package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tinadec.dev/denv/server/internal/relayd"
	"tinadec.dev/denv/server/internal/relayproto"
)

func main() {
	var (
		listenAddr     = envOrDefault("DENV_RELAY_LISTEN", "127.0.0.1:48741")
		nodeID         = envOrDefault("DENV_RELAY_NODE_ID", "rly_local")
		verifyPubkeys  = strings.TrimSpace(os.Getenv("DENV_RELAY_VERIFY_PUBKEYS"))
		maxLinks       = envIntOrDefault("DENV_RELAY_MAX_LINKS", 150)
		maxTotalMbps   = envIntOrDefault("DENV_RELAY_MAX_TOTAL_MBPS", 80)
		maxPerLinkKbps = envIntOrDefault("DENV_RELAY_MAX_PER_LINK_KBPS", 2048)
		behindTunnel   = envBoolOrDefault("DENV_RELAY_BEHIND_TUNNEL", false)
		controlURL     = strings.TrimSpace(os.Getenv("DENV_RELAY_CONTROL_URL"))
		nodeKeyFile    = strings.TrimSpace(os.Getenv("DENV_RELAY_NODE_KEY_FILE"))
		allowAnyNodeID = envBoolOrDefault("DENV_RELAY_ALLOW_ANY_NODE_ID", false)
		printNodePub   = false
	)

	flag.StringVar(&listenAddr, "listen", listenAddr, "HTTP listen address")
	flag.StringVar(&nodeID, "node-id", nodeID, "Registered relay node ID")
	flag.StringVar(&verifyPubkeys, "verify-pubkeys", verifyPubkeys, "Comma-separated kid:hex64 Ed25519 verification pubkeys")
	flag.IntVar(&maxLinks, "max-links", maxLinks, "Maximum concurrent relay links on this node")
	flag.IntVar(&maxTotalMbps, "max-total-mbps", maxTotalMbps, "Node-wide aggregate throughput ceiling (Mbps)")
	flag.IntVar(&maxPerLinkKbps, "max-per-link-kbps", maxPerLinkKbps, "Per-link hard throughput ceiling (kbps)")
	flag.BoolVar(&behindTunnel, "behind-tunnel", behindTunnel, "Enable 25s WebSocket keepalive pings for Cloudflare Tunnel deployments")
	flag.StringVar(&controlURL, "control-url", controlURL, "Optional control-plane base URL for signed async heartbeats")
	flag.StringVar(&nodeKeyFile, "node-key-file", nodeKeyFile, "Path to node Ed25519 key file (auto-created if missing)")
	flag.BoolVar(&allowAnyNodeID, "allow-any-node-id", allowAnyNodeID, "Allow tickets targeting any node_id (single-node / dev alias)")
	flag.BoolVar(&printNodePub, "print-node-pubkey", false, "Print this node's Ed25519 public key hex and exit")
	flag.Parse()

	var nodePriv ed25519.PrivateKey
	if nodeKeyFile != "" {
		var err error
		nodePriv, err = loadOrCreateNodeKey(nodeKeyFile)
		if err != nil {
			log.Fatalf("denv-relayd: failed loading node key: %v", err)
		}
		if printNodePub {
			pub := nodePriv.Public().(ed25519.PublicKey)
			fmt.Println(hex.EncodeToString(pub))
			return
		}
	} else if printNodePub {
		log.Fatal("denv-relayd: --node-key-file is required with --print-node-pubkey")
	}

	pubMap, err := relayproto.ParsePubkeyMap(verifyPubkeys)
	if err != nil {
		log.Fatalf("denv-relayd: invalid --verify-pubkeys: %v", err)
	}

	srv, err := relayd.NewServer(relayd.Config{
		NodeID:         nodeID,
		VerifyPubkeys:  pubMap,
		MaxLinks:       maxLinks,
		MaxTotalMbps:   maxTotalMbps,
		MaxPerLinkKbps: maxPerLinkKbps,
		BehindTunnel:   behindTunnel,
		ControlURL:     controlURL,
		NodePrivkey:    nodePriv,
		AllowAnyNodeID: allowAnyNodeID,
	})
	if err != nil {
		log.Fatalf("denv-relayd: init failed: %v", err)
	}

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("denv-relayd %s listening on %s (node_id=%s max_links=%d max_total_mbps=%d max_per_link_kbps=%d behind_tunnel=%v)",
			relayd.Version, listenAddr, nodeID, maxLinks, maxTotalMbps, maxPerLinkKbps, behindTunnel)
		errCh <- httpSrv.ListenAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		log.Printf("denv-relayd: received %v, shutting down...", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		_ = srv.Close()
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("denv-relayd: server error: %v", err)
		}
	}
}

func loadOrCreateNodeKey(path string) (ed25519.PrivateKey, error) {
	if raw, err := os.ReadFile(path); err == nil {
		trimmed := strings.TrimSpace(string(raw))
		if trimmed != "" {
			b, decErr := hex.DecodeString(trimmed)
			if decErr != nil {
				return nil, decErr
			}
			if len(b) == ed25519.SeedSize {
				return ed25519.NewKeyFromSeed(b), nil
			}
			if len(b) == ed25519.PrivateKeySize {
				return ed25519.PrivateKey(b), nil
			}
			return nil, fmt.Errorf("unexpected ed25519 key length %d", len(b))
		}
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return priv, nil
}

func envOrDefault(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envIntOrDefault(k string, def int) int {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBoolOrDefault(k string, def bool) bool {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
	}
	return def
}
