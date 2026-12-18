package protocol

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
)

var (
	idMu      sync.Mutex
	lastIDMs  int64
	lastRandA uint16
)

// NewID generates a lexicographically monotonic RFC 9562 UUIDv7 string with the given prefix.
func NewID(prefix string) string {
	var rnd [10]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		panic(fmt.Errorf("protocol: crypto/rand failed: %w", err))
	}

	idMu.Lock()
	ms := time.Now().UnixMilli()
	if ms > lastIDMs {
		lastIDMs = ms
		lastRandA = binary.BigEndian.Uint16(rnd[0:2]) & 0x0fff
	} else {
		lastRandA++
		if lastRandA > 0x0fff {
			lastIDMs++
			lastRandA = 0
		}
		ms = lastIDMs
	}
	randA := lastRandA
	idMu.Unlock()

	var b [16]byte
	// 48-bit big-endian Unix ms timestamp
	ums := uint64(ms)
	b[0] = byte(ums >> 40)
	b[1] = byte(ums >> 32)
	b[2] = byte(ums >> 24)
	b[3] = byte(ums >> 16)
	b[4] = byte(ums >> 8)
	b[5] = byte(ums)
	// 4-bit version (0b0111) + 12-bit monotonic rand_a
	binary.BigEndian.PutUint16(b[6:8], 0x7000|(randA&0x0fff))
	// 2-bit variant (0b10) + 62-bit rand_b
	copy(b[8:16], rnd[2:10])
	b[8] = (b[8] & 0x3f) | 0x80

	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])

	return prefix + string(out[:])
}

func marshalNoEscapeHTML(v any) ([]byte, error) {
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

// EncodeEnvelope marshals WireEnvelope{Op: op, Data: data} using SetEscapeHTML(false).
func EncodeEnvelope(op string, data any) ([]byte, error) {
	if op == "" {
		return nil, errors.New("protocol: empty envelope op")
	}
	var rawData json.RawMessage
	switch d := data.(type) {
	case nil:
		rawData = json.RawMessage("null")
	case json.RawMessage:
		if len(d) == 0 {
			rawData = json.RawMessage("null")
		} else {
			rawData = d
		}
	default:
		encoded, err := marshalNoEscapeHTML(d)
		if err != nil {
			return nil, fmt.Errorf("protocol: encode envelope data: %w", err)
		}
		rawData = json.RawMessage(encoded)
	}

	env := WireEnvelope{
		Op:   op,
		Data: rawData,
	}
	return marshalNoEscapeHTML(env)
}

// DecodeEnvelope unmarshals raw JSON into a WireEnvelope and rejects empty Op.
func DecodeEnvelope(raw []byte) (WireEnvelope, error) {
	var env WireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return WireEnvelope{}, fmt.Errorf("protocol: decode envelope: %w", err)
	}
	if env.Op == "" {
		return WireEnvelope{}, errors.New("protocol: envelope missing op")
	}
	return env, nil
}

// DecodeEnvelopeData decodes env.Data into dst.
func DecodeEnvelopeData(env WireEnvelope, dst any) error {
	if dst == nil {
		return errors.New("protocol: nil decode target")
	}
	if len(env.Data) == 0 {
		return errors.New("protocol: envelope missing data")
	}
	if err := json.Unmarshal(env.Data, dst); err != nil {
		return fmt.Errorf("protocol: decode envelope data for %s: %w", env.Op, err)
	}
	return nil
}

// CanonicalJSON produces compact, lexicographically sorted-key JSON matching
// e2e-tests/src/helpers/ed25519.ts canonicalJson.
func CanonicalJSON(v any) ([]byte, error) {
	if v == nil {
		return []byte("null"), nil
	}

	var src []byte
	if raw, ok := v.(json.RawMessage); ok {
		src = raw
	} else {
		var err error
		src, err = marshalNoEscapeHTML(v)
		if err != nil {
			return nil, fmt.Errorf("protocol: canonical json marshal: %w", err)
		}
	}

	dec := json.NewDecoder(bytes.NewReader(src))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("protocol: canonical json decode: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("protocol: canonical json trailing data")
	}

	var out bytes.Buffer
	if err := writeCanonicalValue(&out, parsed); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func writeCanonicalValue(out *bytes.Buffer, v any) error {
	switch val := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		if val {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case string:
		b, err := marshalNoEscapeHTML(val)
		if err != nil {
			return err
		}
		out.Write(b)
	case json.Number:
		out.WriteString(val.String())
	case []any:
		out.WriteByte('[')
		for i, item := range val {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := writeCanonicalValue(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			kb, err := marshalNoEscapeHTML(k)
			if err != nil {
				return err
			}
			out.Write(kb)
			out.WriteByte(':')
			if err := writeCanonicalValue(out, val[k]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		b, err := marshalNoEscapeHTML(val)
		if err != nil {
			return err
		}
		out.Write(b)
	}
	return nil
}
