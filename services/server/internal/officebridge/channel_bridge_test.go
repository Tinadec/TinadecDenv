package officebridge

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestChannelBridgeOpenIdempotentReplayReverseAndLive2dSync(t *testing.T) {
	svc, _, _, _, spaceID, _ := setupBridgeTestEnv(t, 5*time.Second)

	sendCh := make(chan []byte, 16)
	nc := &nodeConn{
		nodeID:  "node-office-1",
		spaceID: spaceID,
		sendCh:  sendCh,
	}
	svc.connsMu.Lock()
	svc.conns[nc.nodeID] = nc
	svc.connsMu.Unlock()
	t.Cleanup(func() {
		svc.connsMu.Lock()
		delete(svc.conns, nc.nodeID)
		svc.connsMu.Unlock()
	})

	ctx := context.Background()

	// 1. Open bridge with recent_summary seed -> replies with channel.bridge.opened
	svc.handleChannelBridgeOpen(ctx, nc, ChannelBridgeOpenPayload{
		BridgeID:            "br-1",
		LocalConversationID: "grp-core",
		SpaceID:             spaceID,
		DenvChannelID:       "ch-core",
		DenvChannelName:     "core-squad",
		HistoryMode:         "recent_summary",
		RecentSummaryText:   "Earlier recap: CI green across Office and Denv.",
	})

	select {
	case raw := <-sendCh:
		var env WireEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal opened envelope: %v", err)
		}
		if env.Type != FrameTypeChannelBridgeOpened {
			t.Fatalf("expected %s, got %s", FrameTypeChannelBridgeOpened, env.Type)
		}
	default:
		t.Fatalf("expected channel.bridge.opened reply frame")
	}

	bridges := svc.ListChannelBridges(spaceID)
	if len(bridges) != 1 || bridges[0].DenvChannelName != "core-squad" {
		t.Fatalf("unexpected bridges: %+v", bridges)
	}

	// 2. Office->Denv message with client_message_id replay is strictly idempotent
	msgPayload := ChannelBridgeMessagePayload{
		BridgeID:            "br-1",
		SpaceID:             spaceID,
		DenvChannelID:       "ch-core",
		LocalConversationID: "grp-core",
		TopicID:             "topic-ci",
		Body:                "Queued offline update now delivered",
		AuthorName:          "Haru",
		ClientMessageID:     "outbox-msg-1",
	}
	svc.handleChannelBridgeMessage(ctx, nc, msgPayload)
	svc.handleChannelBridgeMessage(ctx, nc, msgPayload) // duplicate replay

	msgs := svc.ListChannelBridgeMessages(spaceID, "br-1")
	if len(msgs) != 2 { // 1 seed summary + 1 deduplicated message
		t.Fatalf("expected 2 messages (seed + deduplicated), got %d", len(msgs))
	}

	// 3. Denv->Office reverse message stores authoritatively & forwards over WS
	denvMsg, err := svc.PostChannelBridgeMessageFromDenv(ctx, spaceID, "br-1", "Alice", "Looks great from mobile!", "topic-ci")
	if err != nil {
		t.Fatalf("PostChannelBridgeMessageFromDenv: %v", err)
	}
	if denvMsg.Source != "denv" || denvMsg.TopicID != "topic-ci" {
		t.Fatalf("unexpected reverse msg: %+v", denvMsg)
	}
	select {
	case raw := <-sendCh:
		var env WireEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal reverse envelope: %v", err)
		}
		if env.Type != FrameTypeChannelBridgeMessage {
			t.Fatalf("expected %s, got %s", FrameTypeChannelBridgeMessage, env.Type)
		}
	default:
		t.Fatalf("expected forwarded channel.bridge.message frame to Office node")
	}

	// 4. Opt-in Live2D bundle sync stores metadata for Denv clients
	svc.handleCompanionLive2dSync(ctx, nc, CompanionLive2dSyncPayload{
		SpaceID:          spaceID,
		CompanionID:      "bot-haru",
		ModelID:          "l2d-haru",
		SyncModelBundle:  true,
		GatewayAssetBase: "http://127.0.0.1:48730/api/v1/companion-avatars/l2d-haru/assets",
	})
	bundle, ok := svc.GetCompanionLive2dBundle(spaceID, "bot-haru")
	if !ok || !bundle.SyncModelBundle || bundle.ModelID != "l2d-haru" {
		t.Fatalf("unexpected Live2D bundle: ok=%v bundle=%+v", ok, bundle)
	}

	// 5. Closing bridge marks closed while preserving history
	svc.handleChannelBridgeClose(ctx, nc, ChannelBridgeClosePayload{
		BridgeID:      "br-1",
		SpaceID:       spaceID,
		DenvChannelID: "ch-core",
	})
	if got := svc.ListChannelBridges(spaceID); len(got) != 1 || got[0].Status != "closed" {
		t.Fatalf("expected closed status, got %+v", got)
	}
	if gotMsgs := svc.ListChannelBridgeMessages(spaceID, "br-1"); len(gotMsgs) != 3 {
		t.Fatalf("expected history preserved (3 msgs), got %d", len(gotMsgs))
	}
}
