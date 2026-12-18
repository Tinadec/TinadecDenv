package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// ZstdCompressThresholdBytes is the minimum raw payload length (strictly greater than 2048)
// above which EncodeFrameAutoCompress applies zstd compression.
const ZstdCompressThresholdBytes = 2048

var (
	ErrFrameTooShort      = errors.New("protocol: frame shorter than 16-byte header")
	ErrInvalidMagic       = errors.New("protocol: invalid wire magic byte")
	ErrUnsupportedVersion = errors.New("protocol: unsupported wire version")
	ErrInvalidChannel     = errors.New("protocol: unknown channel id")
	ErrInvalidFrameType   = errors.New("protocol: unknown frame type")
	ErrPayloadTooLarge    = errors.New("protocol: payload exceeds 4 MiB limit")
	ErrTruncatedFrame     = errors.New("protocol: truncated frame payload")
	ErrTrailingBytes      = errors.New("protocol: unexpected trailing bytes after frame")
	ErrDecompressFailed   = errors.New("protocol: zstd decompression failed")
)

// Frame represents a 16-byte Big-Endian multiplexed binary wire frame.
type Frame struct {
	Magic     uint8
	Version   uint8
	ChannelID uint8
	FrameType uint8
	Flags     uint16
	Reserved  uint16
	ReqID     uint32
	Payload   []byte
}

var (
	zstdEncoderOnce sync.Once
	zstdEncoder     *zstd.Encoder
	zstdEncoderErr  error

	zstdDecoderOnce sync.Once
	zstdDecoder     *zstd.Decoder
	zstdDecoderErr  error
)

func getZstdEncoder() (*zstd.Encoder, error) {
	zstdEncoderOnce.Do(func() {
		zstdEncoder, zstdEncoderErr = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
	})
	return zstdEncoder, zstdEncoderErr
}

func getZstdDecoder() (*zstd.Decoder, error) {
	zstdDecoderOnce.Do(func() {
		maxBytes := uint64(WireProtocolMaxPayloadBytes)
		zstdDecoder, zstdDecoderErr = zstd.NewReader(
			nil,
			zstd.WithDecoderMaxMemory(maxBytes),
			zstd.WithDecoderMaxWindow(maxBytes),
		)
	})
	return zstdDecoder, zstdDecoderErr
}

// ValidChannel reports whether ch is one of the 5 defined WireChannel values (0x00..0x04).
func ValidChannel(ch uint8) bool {
	return ch <= WireChannelSignal
}

// ValidFrameType reports whether ft is one of the 5 defined WireFrameKind values (0x01..0x05).
func ValidFrameType(ft uint8) bool {
	return ft >= WireFrameKindJSONEvent && ft <= WireFrameKindPong
}

// HasFlag reports whether all bits of flag are set on f.Flags.
func (f Frame) HasFlag(flag uint16) bool {
	return f.Flags&flag == flag
}

// EncodeFrame validates ChannelID, FrameType, and Payload length <= 4 MiB,
// writes the 16-byte Big-Endian header (Magic=0x44, Version=0x01, Reserved=0),
// and appends Payload verbatim without auto-compressing.
func EncodeFrame(f Frame) ([]byte, error) {
	if !ValidChannel(f.ChannelID) {
		return nil, fmt.Errorf("%w: 0x%02x", ErrInvalidChannel, f.ChannelID)
	}
	if !ValidFrameType(f.FrameType) {
		return nil, fmt.Errorf("%w: 0x%02x", ErrInvalidFrameType, f.FrameType)
	}
	if len(f.Payload) > int(WireProtocolMaxPayloadBytes) {
		return nil, fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, len(f.Payload))
	}

	out := make([]byte, int(WireProtocolHeaderSize)+len(f.Payload))
	out[0] = uint8(WireProtocolMagic)
	out[1] = uint8(WireProtocolVersion)
	out[2] = f.ChannelID
	out[3] = f.FrameType
	binary.BigEndian.PutUint16(out[4:6], f.Flags)
	binary.BigEndian.PutUint16(out[6:8], 0)
	binary.BigEndian.PutUint32(out[8:12], f.ReqID)
	binary.BigEndian.PutUint32(out[12:16], uint32(len(f.Payload)))
	copy(out[int(WireProtocolHeaderSize):], f.Payload)
	return out, nil
}

// EncodeFrameAutoCompress auto-compresses Payload with zstd when len(Payload) > 2048,
// WireFlagCompressedZstd is not already set, FrameType is not PING/PONG, and the
// compressed output is strictly smaller than the raw payload.
func EncodeFrameAutoCompress(f Frame) ([]byte, error) {
	if !ValidChannel(f.ChannelID) {
		return nil, fmt.Errorf("%w: 0x%02x", ErrInvalidChannel, f.ChannelID)
	}
	if !ValidFrameType(f.FrameType) {
		return nil, fmt.Errorf("%w: 0x%02x", ErrInvalidFrameType, f.FrameType)
	}
	if len(f.Payload) > int(WireProtocolMaxPayloadBytes) {
		return nil, fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, len(f.Payload))
	}

	if len(f.Payload) > ZstdCompressThresholdBytes &&
		!f.HasFlag(WireFlagCompressedZstd) &&
		f.FrameType != WireFrameKindPing &&
		f.FrameType != WireFrameKindPong {
		enc, err := getZstdEncoder()
		if err != nil {
			return nil, fmt.Errorf("protocol: zstd encoder init: %w", err)
		}
		compressed := enc.EncodeAll(f.Payload, nil)
		if len(compressed) < len(f.Payload) {
			f.Payload = compressed
			f.Flags |= WireFlagCompressedZstd
		}
	}

	return EncodeFrame(f)
}

// DecodeFramePrefix decodes the next frame from raw and returns (frame, bytesRead, err).
// It validates Magic, Version, ChannelID, FrameType, and PayloadLength <= 4 MiB BEFORE
// allocating or decompressing the payload.
func DecodeFramePrefix(raw []byte) (Frame, int, error) {
	if len(raw) < int(WireProtocolHeaderSize) {
		return Frame{}, 0, ErrFrameTooShort
	}

	magic := raw[0]
	if magic != uint8(WireProtocolMagic) {
		return Frame{}, 0, fmt.Errorf("%w: 0x%02x", ErrInvalidMagic, magic)
	}
	version := raw[1]
	if version != uint8(WireProtocolVersion) {
		return Frame{}, 0, fmt.Errorf("%w: 0x%02x", ErrUnsupportedVersion, version)
	}
	channelID := raw[2]
	if !ValidChannel(channelID) {
		return Frame{}, 0, fmt.Errorf("%w: 0x%02x", ErrInvalidChannel, channelID)
	}
	frameType := raw[3]
	if !ValidFrameType(frameType) {
		return Frame{}, 0, fmt.Errorf("%w: 0x%02x", ErrInvalidFrameType, frameType)
	}

	flags := binary.BigEndian.Uint16(raw[4:6])
	reserved := binary.BigEndian.Uint16(raw[6:8])
	reqID := binary.BigEndian.Uint32(raw[8:12])
	payloadLen := binary.BigEndian.Uint32(raw[12:16])

	if payloadLen > WireProtocolMaxPayloadBytes {
		return Frame{}, 0, fmt.Errorf("%w: %d bytes", ErrPayloadTooLarge, payloadLen)
	}

	totalLen64 := uint64(WireProtocolHeaderSize) + uint64(payloadLen)
	if uint64(len(raw)) < totalLen64 {
		return Frame{}, 0, fmt.Errorf("%w: have %d bytes, need %d", ErrTruncatedFrame, len(raw)-int(WireProtocolHeaderSize), payloadLen)
	}

	totalLen := int(totalLen64)
	wirePayload := raw[int(WireProtocolHeaderSize):totalLen]

	var payload []byte
	if flags&WireFlagCompressedZstd != 0 {
		dec, err := getZstdDecoder()
		if err != nil {
			return Frame{}, 0, fmt.Errorf("%w: %v", ErrDecompressFailed, err)
		}
		decompressed, err := dec.DecodeAll(wirePayload, nil)
		if err != nil {
			if errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded) {
				return Frame{}, 0, fmt.Errorf("%w: %v", ErrPayloadTooLarge, err)
			}
			return Frame{}, 0, fmt.Errorf("%w: %v", ErrDecompressFailed, err)
		}
		if len(decompressed) > int(WireProtocolMaxPayloadBytes) {
			return Frame{}, 0, fmt.Errorf("%w: decompressed %d bytes", ErrPayloadTooLarge, len(decompressed))
		}
		payload = decompressed
	} else {
		payload = make([]byte, len(wirePayload))
		copy(payload, wirePayload)
	}

	return Frame{
		Magic:     magic,
		Version:   version,
		ChannelID: channelID,
		FrameType: frameType,
		Flags:     flags,
		Reserved:  reserved,
		ReqID:     reqID,
		Payload:   payload,
	}, totalLen, nil
}

// DecodeFrame decodes a single discrete frame and rejects trailing bytes.
func DecodeFrame(raw []byte) (Frame, error) {
	f, n, err := DecodeFramePrefix(raw)
	if err != nil {
		return Frame{}, err
	}
	if n != len(raw) {
		return Frame{}, fmt.Errorf("%w: %d trailing bytes", ErrTrailingBytes, len(raw)-n)
	}
	return f, nil
}

// EncodeJSONFrame encodes {op, data} into a WireEnvelope and wraps it in a Frame.
func EncodeJSONFrame(channelID, frameType uint8, reqID uint32, flags uint16, op string, data any, autoCompress bool) ([]byte, error) {
	payload, err := EncodeEnvelope(op, data)
	if err != nil {
		return nil, err
	}
	f := Frame{
		ChannelID: channelID,
		FrameType: frameType,
		Flags:     flags,
		ReqID:     reqID,
		Payload:   payload,
	}
	if autoCompress {
		return EncodeFrameAutoCompress(f)
	}
	return EncodeFrame(f)
}
