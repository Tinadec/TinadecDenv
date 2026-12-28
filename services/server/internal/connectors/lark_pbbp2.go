package connectors

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Minimal zero-dependency protobuf codec for Feishu/Lark long-connection `pbbp2.Frame`:
// message Header { string key = 1; string value = 2; }
// message Frame {
//   uint64 SeqID = 1;
//   uint64 LogID = 2;
//   int32 service = 3;
//   int32 method = 4; // 0=control (ping/pong), 1=data (event/card)
//   repeated Header headers = 5;
//   string payload_encoding = 6;
//   string payload_type = 7;
//   bytes payload = 8;
//   string LogIDNew = 9;
// }
type larkPbbp2Header struct {
	Key   string
	Value string
}

type larkPbbp2Frame struct {
	SeqID           uint64
	LogID           uint64
	Service         int32
	Method          int32
	Headers         []larkPbbp2Header
	PayloadEncoding string
	PayloadType     string
	Payload         []byte
	LogIDNew        string
}

func (f larkPbbp2Frame) header(key string) string {
	for _, h := range f.Headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

func appendVarint(dst []byte, v uint64) []byte {
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(buf[:], v)
	return append(dst, buf[:n]...)
}

func appendPBVarintField(dst []byte, fieldNum uint64, v uint64) []byte {
	dst = appendVarint(dst, (fieldNum<<3)|0)
	return appendVarint(dst, v)
}

func appendPBBytesField(dst []byte, fieldNum uint64, b []byte) []byte {
	dst = appendVarint(dst, (fieldNum<<3)|2)
	dst = appendVarint(dst, uint64(len(b)))
	return append(dst, b...)
}

func encodeLarkPbbp2Frame(f larkPbbp2Frame) []byte {
	var out []byte
	if f.SeqID != 0 {
		out = appendPBVarintField(out, 1, f.SeqID)
	}
	if f.LogID != 0 {
		out = appendPBVarintField(out, 2, f.LogID)
	}
	if f.Service != 0 {
		out = appendPBVarintField(out, 3, uint64(uint32(f.Service)))
	}
	if f.Method != 0 {
		out = appendPBVarintField(out, 4, uint64(uint32(f.Method)))
	}
	for _, h := range f.Headers {
		var hb []byte
		if h.Key != "" {
			hb = appendPBBytesField(hb, 1, []byte(h.Key))
		}
		if h.Value != "" {
			hb = appendPBBytesField(hb, 2, []byte(h.Value))
		}
		out = appendPBBytesField(out, 5, hb)
	}
	if f.PayloadEncoding != "" {
		out = appendPBBytesField(out, 6, []byte(f.PayloadEncoding))
	}
	if f.PayloadType != "" {
		out = appendPBBytesField(out, 7, []byte(f.PayloadType))
	}
	if len(f.Payload) > 0 {
		out = appendPBBytesField(out, 8, f.Payload)
	}
	if f.LogIDNew != "" {
		out = appendPBBytesField(out, 9, []byte(f.LogIDNew))
	}
	return out
}

func decodeLarkPbbp2Header(raw []byte) (larkPbbp2Header, error) {
	var h larkPbbp2Header
	pos := 0
	for pos < len(raw) {
		tag, n := binary.Uvarint(raw[pos:])
		if n <= 0 {
			return h, errors.New("invalid pbbp2 header tag")
		}
		pos += n
		field, wire := tag>>3, tag&7
		if wire != 2 {
			return h, errors.New("unexpected pbbp2 header wire type")
		}
		ln, n := binary.Uvarint(raw[pos:])
		if n <= 0 || pos+n+int(ln) > len(raw) {
			return h, errors.New("truncated pbbp2 header string")
		}
		pos += n
		val := string(raw[pos : pos+int(ln)])
		pos += int(ln)
		switch field {
		case 1:
			h.Key = val
		case 2:
			h.Value = val
		}
	}
	return h, nil
}

func decodeLarkPbbp2Frame(raw []byte) (larkPbbp2Frame, error) {
	var f larkPbbp2Frame
	pos := 0
	for pos < len(raw) {
		tag, n := binary.Uvarint(raw[pos:])
		if n <= 0 {
			return f, errors.New("invalid pbbp2 tag")
		}
		pos += n
		field, wire := tag>>3, tag&7
		switch wire {
		case 0:
			v, n := binary.Uvarint(raw[pos:])
			if n <= 0 {
				return f, errors.New("invalid pbbp2 varint")
			}
			pos += n
			switch field {
			case 1:
				f.SeqID = v
			case 2:
				f.LogID = v
			case 3:
				f.Service = int32(v)
			case 4:
				f.Method = int32(v)
			}
		case 2:
			ln, n := binary.Uvarint(raw[pos:])
			if n <= 0 || pos+n+int(ln) > len(raw) {
				return f, errors.New("truncated pbbp2 bytes")
			}
			pos += n
			chunk := raw[pos : pos+int(ln)]
			pos += int(ln)
			switch field {
			case 5:
				h, err := decodeLarkPbbp2Header(chunk)
				if err != nil {
					return f, err
				}
				f.Headers = append(f.Headers, h)
			case 6:
				f.PayloadEncoding = string(chunk)
			case 7:
				f.PayloadType = string(chunk)
			case 8:
				f.Payload = append([]byte(nil), chunk...)
			case 9:
				f.LogIDNew = string(chunk)
			}
		default:
			return f, fmt.Errorf("unsupported pbbp2 wire type %d", wire)
		}
	}
	return f, nil
}

func (d *larkDriver) fetchLongConnEndpoint(ctx context.Context, dctx DriverContext) (string, time.Duration, int32, error) {
	base := strings.TrimRight(strings.TrimSpace(dctx.Credentials["api_base_url"]), "/")
	if base == "" {
		base = strings.TrimRight(dctx.Config.LarkAPIBaseURL, "/")
	}
	body, _ := json.Marshal(map[string]string{
		"AppID":     dctx.Credentials["app_id"],
		"AppSecret": dctx.Credentials["app_secret"],
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/callback/ws/endpoint", bytes.NewReader(body))
	if err != nil {
		return "", 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("locale", "zh")
	resp, err := dctx.HTTPClient.Do(req)
	if err != nil {
		return "", 0, 0, err
	}
	defer resp.Body.Close()
	var parsed struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			URL          string `json:"URL"`
			ClientConfig struct {
				PingInterval int `json:"PingInterval"`
			} `json:"ClientConfig"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil || parsed.Code != 0 || parsed.Data.URL == "" {
		return "", 0, 0, newError(ErrUpstreamFailed.HTTPStatus, ErrUpstreamFailed.Code, fmt.Sprintf("Lark ws endpoint failed: code=%d msg=%s", parsed.Code, parsed.Msg), err)
	}
	ping := time.Duration(parsed.Data.ClientConfig.PingInterval) * time.Second
	if ping <= 0 {
		ping = 120 * time.Second
	}
	var serviceID int32
	if idx := strings.Index(parsed.Data.URL, "service_id="); idx >= 0 {
		rest := parsed.Data.URL[idx+len("service_id="):]
		if end := strings.IndexByte(rest, '&'); end >= 0 {
			rest = rest[:end]
		}
		if v, pErr := strconv.ParseInt(rest, 10, 32); pErr == nil {
			serviceID = int32(v)
		}
	}
	return parsed.Data.URL, ping, serviceID, nil
}

func (d *larkDriver) runPbbp2Loop(ctx context.Context, conn *websocket.Conn, dctx DriverContext, pingInterval time.Duration, serviceID int32) {
	defer conn.Close(websocket.StatusNormalClosure, "shutdown")
	if pingInterval <= 0 {
		pingInterval = 120 * time.Second
	}
	go func() {
		t := time.NewTicker(pingInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pingFrame := encodeLarkPbbp2Frame(larkPbbp2Frame{
					Service: serviceID,
					Method:  0,
					Headers: []larkPbbp2Header{{Key: "type", Value: "ping"}},
				})
				_ = conn.Write(ctx, websocket.MessageBinary, pingFrame)
			}
		}
	}()

	for {
		msgType, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if msgType == websocket.MessageText {
			var frame struct {
				FrameID string          `json:"frame_id"`
				Payload json.RawMessage `json:"payload"`
			}
			rawEvt := data
			if json.Unmarshal(data, &frame) == nil && len(frame.Payload) > 0 {
				rawEvt = frame.Payload
			}
			pErr := d.dispatchLarkEvent(ctx, dctx, rawEvt)
			if frame.FrameID != "" && pErr == nil {
				ack, _ := json.Marshal(map[string]any{"type": "ack", "frame_id": frame.FrameID, "code": 200})
				_ = conn.Write(ctx, websocket.MessageText, ack)
			}
			continue
		}
		pbFrame, err := decodeLarkPbbp2Frame(data)
		if err != nil {
			continue
		}
		if pbFrame.Method == 0 {
			continue // control frame (pong)
		}
		startMs := time.Now().UnixMilli()
		pErr := d.dispatchLarkEvent(ctx, dctx, pbFrame.Payload)
		code := 200
		if pErr != nil {
			code = 500
		}
		respPayload, _ := json.Marshal(map[string]any{"code": code})
		headers := append([]larkPbbp2Header(nil), pbFrame.Headers...)
		headers = append(headers, larkPbbp2Header{Key: "biz_rt", Value: strconv.FormatInt(time.Now().UnixMilli()-startMs, 10)})
		ack := encodeLarkPbbp2Frame(larkPbbp2Frame{
			SeqID:           pbFrame.SeqID,
			LogID:           pbFrame.LogID,
			Service:         pbFrame.Service,
			Method:          1,
			Headers:         headers,
			PayloadEncoding: pbFrame.PayloadEncoding,
			PayloadType:     pbFrame.PayloadType,
			Payload:         respPayload,
			LogIDNew:        pbFrame.LogIDNew,
		})
		_ = conn.Write(ctx, websocket.MessageBinary, ack)
	}
}

func (d *larkDriver) dispatchLarkEvent(ctx context.Context, dctx DriverContext, rawEvt []byte) error {
	res, pErr := parseLarkEventJSON(rawEvt)
	if pErr != nil {
		return pErr
	}
	for _, evt := range res.Events {
		if dctx.OnInbound != nil {
			if err := dctx.OnInbound(ctx, dctx.Binding.ID, evt); err != nil {
				return err
			}
		}
	}
	if res.CardAction != nil && dctx.OnCard != nil {
		return dctx.OnCard(ctx, dctx.Binding.ID, *res.CardAction)
	}
	return nil
}
