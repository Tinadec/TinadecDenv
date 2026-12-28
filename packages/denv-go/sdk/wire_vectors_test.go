package sdk

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type sdkWireVectors struct {
	Version int `json:"version"`
	Valid   []struct {
		Name          string `json:"name"`
		ChannelID     uint8  `json:"channel_id"`
		FrameType     uint8  `json:"frame_type"`
		Flags         uint16 `json:"flags"`
		ReqID         uint32 `json:"req_id"`
		FrameBase64   string `json:"frame_base64"`
		PayloadBase64 string `json:"payload_base64"`
		PayloadUTF8   string `json:"payload_utf8"`
	} `json:"valid"`
	Invalid []struct {
		Name        string `json:"name"`
		FrameBase64 string `json:"frame_base64"`
		ExpectedErr string `json:"expected_err"`
	} `json:"invalid"`
}

func TestSDKGoldenWireVectors(t *testing.T) {
	path := filepath.Join("..", "..", "contracts", "fixtures", "wire_vectors.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var fx sdkWireVectors
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal vectors: %v", err)
	}
	for _, tc := range fx.Valid {
		t.Run("valid/"+tc.Name, func(t *testing.T) {
			if tc.Name == "stream_binary_chunk" {
				// DecodeWireFrame only decodes JSON envelopes for non-ping/pong payloads; header framing tested via protocol pkg.
				return
			}
			frameBytes, err := base64.StdEncoding.DecodeString(tc.FrameBase64)
			if err != nil {
				t.Fatalf("decode b64: %v", err)
			}
			ev, err := DecodeWireFrame(frameBytes)
			if err != nil {
				t.Fatalf("DecodeWireFrame failed: %v", err)
			}
			if ev.ChannelID != tc.ChannelID || ev.FrameType != tc.FrameType || ev.Flags != tc.Flags || ev.ReqID != tc.ReqID {
				t.Fatalf("header mismatch: %+v", ev)
			}
		})
	}
	for _, tc := range fx.Invalid {
		t.Run("invalid/"+tc.Name, func(t *testing.T) {
			frameBytes, err := base64.StdEncoding.DecodeString(tc.FrameBase64)
			if err != nil {
				t.Fatalf("decode b64: %v", err)
			}
			if _, err := DecodeWireFrame(frameBytes); err == nil {
				t.Fatalf("expected error for %s (%s), got nil", tc.Name, tc.ExpectedErr)
			}
		})
	}
}
