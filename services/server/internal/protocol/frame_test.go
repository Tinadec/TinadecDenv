package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestEncodeDecodeFrameHeaderVectorParity(t *testing.T) {
	payload := []byte(`{"op":"ctrl.hello","data":{"device_id":"dev_1"}}`)
	raw, err := EncodeFrame(Frame{
		ChannelID: WireChannelIM,
		FrameType: WireFrameKindJSONEvent,
		Flags:     WireFlagExpectACK,
		Reserved:  0x9999, // must be zeroed on wire
		ReqID:     0x12345678,
		Payload:   payload,
	})
	if err != nil {
		t.Fatalf("EncodeFrame failed: %v", err)
	}

	if len(raw) != 16+len(payload) {
		t.Fatalf("expected length %d, got %d", 16+len(payload), len(raw))
	}

	// Exact 16B Big-Endian vector matching e2e-tests/src/helpers/ws_frame.ts
	expectedHeader := []byte{
		0x44,       // Magic 'D'
		0x01,       // Version 1
		0x01,       // ChannelId IM
		0x01,       // FrameType JSON_EVENT
		0x00, 0x01, // Flags BE (EXPECT_ACK)
		0x00, 0x00, // Reserved BE (zeroed)
		0x12, 0x34, 0x56, 0x78, // ReqID BE
		0x00, 0x00, 0x00, byte(len(payload)), // PayloadLength BE
	}
	if !bytes.Equal(raw[:16], expectedHeader) {
		t.Fatalf("header mismatch: got %x, want %x", raw[:16], expectedHeader)
	}

	decoded, err := DecodeFrame(raw)
	if err != nil {
		t.Fatalf("DecodeFrame failed: %v", err)
	}
	if decoded.Magic != 0x44 || decoded.Version != 0x01 || decoded.ChannelID != WireChannelIM ||
		decoded.FrameType != WireFrameKindJSONEvent || decoded.Flags != WireFlagExpectACK ||
		decoded.Reserved != 0 || decoded.ReqID != 0x12345678 {
		t.Fatalf("unexpected decoded header: %+v", decoded)
	}
	if !bytes.Equal(decoded.Payload, payload) {
		t.Fatalf("payload mismatch")
	}

	// Mutating original raw slice must not alias decoded.Payload
	raw[16] = 'X'
	if decoded.Payload[0] == 'X' {
		t.Fatalf("decoded payload aliased caller buffer")
	}
}

func TestFrameValidationAndBoundaries(t *testing.T) {
	// < 16 bytes
	if _, err := DecodeFrame(make([]byte, 15)); !errors.Is(err, ErrFrameTooShort) {
		t.Fatalf("expected ErrFrameTooShort, got %v", err)
	}

	valid, err := EncodeFrame(Frame{
		ChannelID: WireChannelCtrl,
		FrameType: WireFrameKindPing,
		ReqID:     7,
	})
	if err != nil {
		t.Fatalf("EncodeFrame ping failed: %v", err)
	}

	cases := []struct {
		name string
		mut  func(b []byte) []byte
		want error
	}{
		{
			name: "bad magic",
			mut: func(b []byte) []byte {
				b[0] = 0x45
				return b
			},
			want: ErrInvalidMagic,
		},
		{
			name: "bad version",
			mut: func(b []byte) []byte {
				b[1] = 0x02
				return b
			},
			want: ErrUnsupportedVersion,
		},
		{
			name: "bad channel",
			mut: func(b []byte) []byte {
				b[2] = 0x05
				return b
			},
			want: ErrInvalidChannel,
		},
		{
			name: "bad frame type 0x00",
			mut: func(b []byte) []byte {
				b[3] = 0x00
				return b
			},
			want: ErrInvalidFrameType,
		},
		{
			name: "bad frame type 0x06",
			mut: func(b []byte) []byte {
				b[3] = 0x06
				return b
			},
			want: ErrInvalidFrameType,
		},
		{
			name: "forged payload len 4MiB+1",
			mut: func(b []byte) []byte {
				binary.BigEndian.PutUint32(b[12:16], WireProtocolMaxPayloadBytes+1)
				return b
			},
			want: ErrPayloadTooLarge,
		},
		{
			name: "truncated payload",
			mut: func(b []byte) []byte {
				binary.BigEndian.PutUint32(b[12:16], 10)
				return b
			},
			want: ErrTruncatedFrame,
		},
		{
			name: "trailing bytes",
			mut: func(b []byte) []byte {
				return append(b, 0x00)
			},
			want: ErrTrailingBytes,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := append([]byte(nil), valid...)
			buf = tc.mut(buf)
			if _, err := DecodeFrame(buf); !errors.Is(err, tc.want) {
				t.Fatalf("got err=%v, want %v", err, tc.want)
			}
		})
	}

	// Exact 4 MiB boundary succeeds; 4 MiB + 1 rejected on EncodeFrame and EncodeFrameAutoCompress.
	exactMax := make([]byte, WireProtocolMaxPayloadBytes)
	encodedMax, err := EncodeFrame(Frame{
		ChannelID: WireChannelStream,
		FrameType: WireFrameKindBinaryChunk,
		Payload:   exactMax,
	})
	if err != nil {
		t.Fatalf("exact 4 MiB encode failed: %v", err)
	}
	decodedMax, err := DecodeFrame(encodedMax)
	if err != nil || len(decodedMax.Payload) != int(WireProtocolMaxPayloadBytes) {
		t.Fatalf("exact 4 MiB decode failed: len=%d err=%v", len(decodedMax.Payload), err)
	}

	tooBig := make([]byte, WireProtocolMaxPayloadBytes+1)
	if _, err := EncodeFrame(Frame{
		ChannelID: WireChannelStream,
		FrameType: WireFrameKindBinaryChunk,
		Payload:   tooBig,
	}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("EncodeFrame 4MiB+1 got %v, want ErrPayloadTooLarge", err)
	}
	if _, err := EncodeFrameAutoCompress(Frame{
		ChannelID: WireChannelStream,
		FrameType: WireFrameKindBinaryChunk,
		Payload:   tooBig,
	}); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("EncodeFrameAutoCompress 4MiB+1 got %v, want ErrPayloadTooLarge", err)
	}
}

func TestZstdThresholdAndZipBombProtection(t *testing.T) {
	// Exactly 2048 bytes -> NOT compressed
	raw2048 := bytes.Repeat([]byte("A"), ZstdCompressThresholdBytes)
	frame2048, err := EncodeFrameAutoCompress(Frame{
		ChannelID: WireChannelIM,
		FrameType: WireFrameKindJSONEvent,
		Payload:   raw2048,
	})
	if err != nil {
		t.Fatalf("encode 2048 failed: %v", err)
	}
	decoded2048, err := DecodeFrame(frame2048)
	if err != nil {
		t.Fatalf("decode 2048 failed: %v", err)
	}
	if decoded2048.HasFlag(WireFlagCompressedZstd) {
		t.Fatalf("2048-byte payload must NOT set WireFlagCompressedZstd")
	}
	if !bytes.Equal(decoded2048.Payload, raw2048) {
		t.Fatalf("2048-byte payload round-trip mismatch")
	}

	// 2049 bytes -> compressed & round-trips identically
	raw2049 := bytes.Repeat([]byte("A"), ZstdCompressThresholdBytes+1)
	frame2049, err := EncodeFrameAutoCompress(Frame{
		ChannelID: WireChannelIM,
		FrameType: WireFrameKindJSONEvent,
		ReqID:     42,
		Flags:     WireFlagExpectACK,
		Payload:   raw2049,
	})
	if err != nil {
		t.Fatalf("encode 2049 failed: %v", err)
	}
	decoded2049, err := DecodeFrame(frame2049)
	if err != nil {
		t.Fatalf("decode 2049 failed: %v", err)
	}
	if !decoded2049.HasFlag(WireFlagCompressedZstd) || !decoded2049.HasFlag(WireFlagExpectACK) {
		t.Fatalf("expected WireFlagCompressedZstd | WireFlagExpectACK, got 0x%04x", decoded2049.Flags)
	}
	if !bytes.Equal(decoded2049.Payload, raw2049) {
		t.Fatalf("2049-byte payload round-trip mismatch")
	}

	// Craft zstd zip bomb: small compressed payload (~few hundred bytes) whose uncompressed size is 4 MiB + 1.
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd writer failed: %v", err)
	}
	defer enc.Close()
	bombRaw := bytes.Repeat([]byte("Z"), int(WireProtocolMaxPayloadBytes)+1)
	bombCompressed := enc.EncodeAll(bombRaw, nil)
	if len(bombCompressed) >= int(WireProtocolMaxPayloadBytes) {
		t.Fatalf("unexpected compressed bomb size %d", len(bombCompressed))
	}

	// Also test streaming zstd without FrameContentSize in header (both large window and small 64KiB window).
	var streamBufLargeWin bytes.Buffer
	streamEncLarge, err := zstd.NewWriter(&streamBufLargeWin)
	if err != nil {
		t.Fatalf("streaming zstd writer (large win) failed: %v", err)
	}
	if _, err := streamEncLarge.Write(bombRaw); err != nil {
		t.Fatalf("stream write failed: %v", err)
	}
	if err := streamEncLarge.Close(); err != nil {
		t.Fatalf("stream close failed: %v", err)
	}

	var streamBufSmallWin bytes.Buffer
	streamEncSmall, err := zstd.NewWriter(&streamBufSmallWin, zstd.WithWindowSize(64*1024))
	if err != nil {
		t.Fatalf("streaming zstd writer (64KiB win) failed: %v", err)
	}
	if _, err := streamEncSmall.Write(bombRaw); err != nil {
		t.Fatalf("stream write failed: %v", err)
	}
	if err := streamEncSmall.Close(); err != nil {
		t.Fatalf("stream close failed: %v", err)
	}

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{name: "single-shot bomb with FrameContentSize", data: bombCompressed},
		{name: "streaming bomb large window", data: streamBufLargeWin.Bytes()},
		{name: "streaming bomb 64KiB window", data: streamBufSmallWin.Bytes()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forged, err := EncodeFrame(Frame{
				ChannelID: WireChannelExec,
				FrameType: WireFrameKindJSONEvent,
				Flags:     WireFlagCompressedZstd,
				Payload:   tc.data,
			})
			if err != nil {
				t.Fatalf("EncodeFrame bomb header failed: %v", err)
			}
			if _, err := DecodeFrame(forged); !errors.Is(err, ErrPayloadTooLarge) {
				t.Fatalf("zip bomb must fail with ErrPayloadTooLarge, got %v", err)
			}
		})
	}
}

func TestDecodeFramePrefixAndEncodeJSONFrame(t *testing.T) {
	f1, err := EncodeJSONFrame(
		WireChannelCtrl,
		WireFrameKindJSONEvent,
		11,
		WireFlagExpectACK,
		WireOpCtrlHello,
		map[string]any{"msg": "a<b&c>d"},
		false,
	)
	if err != nil {
		t.Fatalf("EncodeJSONFrame 1 failed: %v", err)
	}
	longText := strings.Repeat("hello-zstd-", 300)
	f2, err := EncodeJSONFrame(
		WireChannelIM,
		WireFrameKindJSONEvent,
		12,
		WireFlagNone,
		WireOpIMSend,
		map[string]any{"body": longText},
		true,
	)
	if err != nil {
		t.Fatalf("EncodeJSONFrame 2 failed: %v", err)
	}

	combined := append(append([]byte(nil), f1...), f2...)
	dec1, n1, err := DecodeFramePrefix(combined)
	if err != nil {
		t.Fatalf("DecodeFramePrefix 1 failed: %v", err)
	}
	if dec1.ReqID != 11 || n1 != len(f1) {
		t.Fatalf("unexpected frame 1: req=%d bytes=%d", dec1.ReqID, n1)
	}
	if strings.Contains(string(dec1.Payload), `\u003c`) {
		t.Fatalf("HTML characters should not be escaped in JSON payload: %s", dec1.Payload)
	}
	env1, err := DecodeEnvelope(dec1.Payload)
	if err != nil {
		t.Fatalf("DecodeEnvelope 1 failed: %v", err)
	}
	var m1 map[string]string
	if err := DecodeEnvelopeData(env1, &m1); err != nil {
		t.Fatalf("DecodeEnvelopeData 1 failed: %v", err)
	}
	if m1["msg"] != "a<b&c>d" {
		t.Fatalf("unexpected decoded data: %+v", m1)
	}

	dec2, n2, err := DecodeFramePrefix(combined[n1:])
	if err != nil {
		t.Fatalf("DecodeFramePrefix 2 failed: %v", err)
	}
	if dec2.ReqID != 12 || n1+n2 != len(combined) || !dec2.HasFlag(WireFlagCompressedZstd) {
		t.Fatalf("unexpected frame 2: req=%d flags=0x%04x n2=%d", dec2.ReqID, dec2.Flags, n2)
	}
	env2, err := DecodeEnvelope(dec2.Payload)
	if err != nil {
		t.Fatalf("DecodeEnvelope 2 failed: %v", err)
	}
	var m2 map[string]string
	if err := DecodeEnvelopeData(env2, &m2); err != nil {
		t.Fatalf("DecodeEnvelopeData 2 failed: %v", err)
	}
	if m2["body"] != longText {
		t.Fatalf("decompressed JSON mismatch")
	}
}
