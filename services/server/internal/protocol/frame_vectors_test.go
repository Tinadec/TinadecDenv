package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

type wireValidVector struct {
	Name           string `json:"name"`
	ChannelID      uint8  `json:"channel_id"`
	FrameType      uint8  `json:"frame_type"`
	Flags          uint16 `json:"flags"`
	ReqID          uint32 `json:"req_id"`
	FrameBase64    string `json:"frame_base64"`
	PayloadBase64  string `json:"payload_base64"`
	PayloadUTF8    string `json:"payload_utf8,omitempty"`
	CompressedZstd bool   `json:"compressed_zstd,omitempty"`
}

type wireInvalidVector struct {
	Name        string `json:"name"`
	FrameBase64 string `json:"frame_base64"`
	ExpectedErr string `json:"expected_err"`
}

type wireVectorsFixture struct {
	Version int                 `json:"version"`
	Valid   []wireValidVector   `json:"valid"`
	Invalid []wireInvalidVector `json:"invalid"`
}

func wireVectorsPath() string {
	return filepath.Join("..", "..", "..", "..", "packages", "contracts", "fixtures", "wire_vectors.json")
}

func buildWireVectorsFixture(t *testing.T) wireVectorsFixture {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	b64 := base64.StdEncoding.EncodeToString

	helloPayload := []byte(`{"op":"ctrl.hello","data":{"client_kind":"web","device_id":"dev_vec_1"}}`)
	helloFrame, err := EncodeFrame(Frame{
		ChannelID: WireChannelCtrl,
		FrameType: WireFrameKindJSONEvent,
		Flags:     WireFlagExpectACK,
		Reserved:  0x9999,
		ReqID:     0x12345678,
		Payload:   helloPayload,
	})
	must(err)

	pingFrame, err := EncodeFrame(Frame{ChannelID: WireChannelCtrl, FrameType: WireFrameKindPing, ReqID: 7})
	must(err)
	pongFrame, err := EncodeFrame(Frame{ChannelID: WireChannelCtrl, FrameType: WireFrameKindPong, ReqID: 7})
	must(err)

	binPayload := []byte{0x00, 0x01, 0x02, 0xfe, 0xff, 0x44, 0x7f, 0x80}
	binFrame, err := EncodeFrame(Frame{
		ChannelID: WireChannelStream,
		FrameType: WireFrameKindBinaryChunk,
		ReqID:     99,
		Payload:   binPayload,
	})
	must(err)

	longJSON := []byte(fmt.Sprintf(`{"op":"im.event","data":{"body":"%s"}}`, strings.Repeat("hello-denv-zstd-", 180)))
	zstdFrame, err := EncodeFrameAutoCompress(Frame{
		ChannelID: WireChannelIM,
		FrameType: WireFrameKindJSONEvent,
		Flags:     WireFlagExpectACK,
		ReqID:     42,
		Payload:   longJSON,
	})
	must(err)

	badMagic := append([]byte(nil), pingFrame...)
	badMagic[0] = 0x45
	badVer := append([]byte(nil), pingFrame...)
	badVer[1] = 0x02
	badCh := append([]byte(nil), pingFrame...)
	badCh[2] = 0x05
	badFt0 := append([]byte(nil), pingFrame...)
	badFt0[3] = 0x00
	badFt6 := append([]byte(nil), pingFrame...)
	badFt6[3] = 0x06
	tooLarge := append([]byte(nil), pingFrame...)
	binary.BigEndian.PutUint32(tooLarge[12:16], WireProtocolMaxPayloadBytes+1)
	truncated := append([]byte(nil), pingFrame...)
	binary.BigEndian.PutUint32(truncated[12:16], 10)
	trailing := append(append([]byte(nil), pingFrame...), 0x00)
	badZstd, err := EncodeFrame(Frame{
		ChannelID: WireChannelIM,
		FrameType: WireFrameKindJSONEvent,
		Flags:     WireFlagCompressedZstd,
		Payload:   []byte{0x28, 0xb5, 0x2f, 0xfd, 0xde, 0xad, 0xbe, 0xef},
	})
	must(err)
	enc, err := zstd.NewWriter(nil)
	must(err)
	bomb := enc.EncodeAll(bytes.Repeat([]byte("Z"), int(WireProtocolMaxPayloadBytes)+1), nil)
	_ = enc.Close()
	bombFrame, err := EncodeFrame(Frame{
		ChannelID: WireChannelExec,
		FrameType: WireFrameKindJSONEvent,
		Flags:     WireFlagCompressedZstd,
		Payload:   bomb,
	})
	must(err)

	return wireVectorsFixture{
		Version: 1,
		Valid: []wireValidVector{
			{Name: "ctrl_hello_expect_ack", ChannelID: WireChannelCtrl, FrameType: WireFrameKindJSONEvent, Flags: WireFlagExpectACK, ReqID: 0x12345678, FrameBase64: b64(helloFrame), PayloadBase64: b64(helloPayload), PayloadUTF8: string(helloPayload)},
			{Name: "ctrl_ping", ChannelID: WireChannelCtrl, FrameType: WireFrameKindPing, Flags: 0, ReqID: 7, FrameBase64: b64(pingFrame)},
			{Name: "ctrl_pong", ChannelID: WireChannelCtrl, FrameType: WireFrameKindPong, Flags: 0, ReqID: 7, FrameBase64: b64(pongFrame)},
			{Name: "stream_binary_chunk", ChannelID: WireChannelStream, FrameType: WireFrameKindBinaryChunk, Flags: 0, ReqID: 99, FrameBase64: b64(binFrame), PayloadBase64: b64(binPayload)},
			{Name: "im_event_zstd_compressed", ChannelID: WireChannelIM, FrameType: WireFrameKindJSONEvent, Flags: WireFlagExpectACK | WireFlagCompressedZstd, ReqID: 42, FrameBase64: b64(zstdFrame), PayloadBase64: b64(longJSON), PayloadUTF8: string(longJSON), CompressedZstd: true},
		},
		Invalid: []wireInvalidVector{
			{Name: "too_short_15b", FrameBase64: b64(make([]byte, 15)), ExpectedErr: "too_short"},
			{Name: "bad_magic", FrameBase64: b64(badMagic), ExpectedErr: "invalid_magic"},
			{Name: "bad_version", FrameBase64: b64(badVer), ExpectedErr: "unsupported_version"},
			{Name: "bad_channel", FrameBase64: b64(badCh), ExpectedErr: "invalid_channel"},
			{Name: "bad_frame_type_0", FrameBase64: b64(badFt0), ExpectedErr: "invalid_frame_type"},
			{Name: "bad_frame_type_6", FrameBase64: b64(badFt6), ExpectedErr: "invalid_frame_type"},
			{Name: "payload_too_large_header", FrameBase64: b64(tooLarge), ExpectedErr: "payload_too_large"},
			{Name: "truncated_payload", FrameBase64: b64(truncated), ExpectedErr: "truncated"},
			{Name: "trailing_bytes", FrameBase64: b64(trailing), ExpectedErr: "trailing_bytes"},
			{Name: "corrupt_zstd", FrameBase64: b64(badZstd), ExpectedErr: "decompress_failed"},
			{Name: "zstd_zip_bomb", FrameBase64: b64(bombFrame), ExpectedErr: "payload_too_large"},
		},
	}
}

func TestGoldenWireVectors(t *testing.T) {
	path := wireVectorsPath()
	if os.Getenv("UPDATE_WIRE_VECTORS") == "1" {
		fx := buildWireVectorsFixture(t)
		raw, err := json.MarshalIndent(fx, "", "  ")
		if err != nil {
			t.Fatalf("marshal fixture: %v", err)
		}
		raw = append(raw, '\n')
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir fixture dir: %v", err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var fx wireVectorsFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if fx.Version != 1 || len(fx.Valid) < 5 || len(fx.Invalid) < 10 {
		t.Fatalf("unexpected fixture metadata: version=%d valid=%d invalid=%d", fx.Version, len(fx.Valid), len(fx.Invalid))
	}

	for _, tc := range fx.Valid {
		t.Run("valid/"+tc.Name, func(t *testing.T) {
			frameBytes, err := base64.StdEncoding.DecodeString(tc.FrameBase64)
			if err != nil {
				t.Fatalf("decode frame b64: %v", err)
			}
			wantPayload, err := base64.StdEncoding.DecodeString(tc.PayloadBase64)
			if err != nil {
				t.Fatalf("decode payload b64: %v", err)
			}
			got, err := DecodeFrame(frameBytes)
			if err != nil {
				t.Fatalf("DecodeFrame failed: %v", err)
			}
			if got.ChannelID != tc.ChannelID || got.FrameType != tc.FrameType || got.Flags != tc.Flags || got.ReqID != tc.ReqID || got.Reserved != 0 {
				t.Fatalf("header mismatch: got=%+v want ch=%d ft=%d flags=0x%x req=%d", got, tc.ChannelID, tc.FrameType, tc.Flags, tc.ReqID)
			}
			if !bytes.Equal(got.Payload, wantPayload) {
				t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got.Payload), len(wantPayload))
			}
		})
	}

	wantErrMap := map[string]error{
		"too_short":           ErrFrameTooShort,
		"invalid_magic":       ErrInvalidMagic,
		"unsupported_version": ErrUnsupportedVersion,
		"invalid_channel":     ErrInvalidChannel,
		"invalid_frame_type":  ErrInvalidFrameType,
		"payload_too_large":   ErrPayloadTooLarge,
		"truncated":           ErrTruncatedFrame,
		"trailing_bytes":      ErrTrailingBytes,
		"decompress_failed":   ErrDecompressFailed,
	}
	for _, tc := range fx.Invalid {
		t.Run("invalid/"+tc.Name, func(t *testing.T) {
			frameBytes, err := base64.StdEncoding.DecodeString(tc.FrameBase64)
			if err != nil {
				t.Fatalf("decode frame b64: %v", err)
			}
			_, err = DecodeFrame(frameBytes)
			if err == nil {
				t.Fatalf("expected error %q, got nil", tc.ExpectedErr)
			}
			wantErr, ok := wantErrMap[tc.ExpectedErr]
			if !ok || !errors.Is(err, wantErr) {
				t.Fatalf("got err=%v, want %v (%s)", err, wantErr, tc.ExpectedErr)
			}
		})
	}
}
