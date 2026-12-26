package sdk

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func newAttachmentReceiptClient(t *testing.T, channelID string, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL)
	client.SetAuth("tok_access", "tok_refresh", channelID)
	return client
}

// A receipt may omit optional metadata but must never place the bytes in another
// channel, a non-conversation scope, another conversation, or at another size.
func TestUploadAttachmentReceiptMatchesRequest(t *testing.T) {
	const conv, size = "cnv_keep", 8
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{name: "blank id", body: `{"id":"  "}`},
		{name: "id only", body: `{"id":"att_keep"}`, ok: true},
		{name: "matching receipt", body: `{"id":"att_keep","channel_id":"chn_keep","scope_kind":"conversation","scope_id":"cnv_keep","size_bytes":8}`, ok: true},
		{name: "foreign channel", body: `{"id":"att_keep","channel_id":"chn_other"}`},
		{name: "work item scope", body: `{"id":"att_keep","scope_kind":"work_item"}`},
		{name: "foreign conversation", body: `{"id":"att_keep","scope_id":"cnv_other"}`},
		{name: "foreign size", body: `{"id":"att_keep","size_bytes":9}`},
		{name: "negative size", body: `{"id":"att_keep","size_bytes":-1}`},
		{name: "zero size", body: `{"id":"att_keep","size_bytes":0}`},
		{name: "null size", body: `{"id":"att_keep","size_bytes":null}`},
		{name: "empty channel", body: `{"id":"att_keep","channel_id":""}`},
		{name: "empty kind", body: `{"id":"att_keep","scope_kind":""}`},
		{name: "empty conversation", body: `{"id":"att_keep","scope_id":""}`},
		{name: "null conversation", body: `{"id":"att_keep","scope_id":null}`},
		{name: "null channel", body: `{"id":"att_keep","channel_id":null}`},
		{name: "null kind", body: `{"id":"att_keep","scope_kind":null}`},
		{name: "empty uploader", body: `{"id":"att_keep","uploader_id":""}`},
		{name: "null uploader", body: `{"id":"att_keep","uploader_id":null}`},
		{name: "mismatched with matching parts", body: `{"id":"att_keep","channel_id":"chn_keep","scope_id":"cnv_other","size_bytes":8}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := newAttachmentReceiptClient(t, "chn_keep", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/attachments/upload" ||
					r.URL.Query().Get("scope_kind") != "conversation" || r.URL.Query().Get("scope_id") != conv ||
					r.Header.Get("X-Channel-Id") != "chn_keep" {
					t.Errorf("unexpected upload request: %s %s channel=%q", r.Method, r.URL, r.Header.Get("X-Channel-Id"))
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != "payload!" {
					t.Errorf("unexpected upload body: %q err=%v", body, err)
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, tc.body)
			})
			att, err := client.UploadAttachment(t.Context(), conv, "note.txt", "text/plain", strings.NewReader("payload!"), size)
			if calls.Load() != 1 {
				t.Fatalf("upload calls = %d", calls.Load())
			}
			if tc.ok {
				if err != nil || att == nil || att.ID != "att_keep" {
					t.Fatalf("valid receipt refused: att=%+v err=%v", att, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("receipt %s accepted: %+v", tc.body, att)
			}
		})
	}
}

type retargetOnRead struct {
	io.ReadCloser
	client *Client
}

func (b *retargetOnRead) Read(p []byte) (int, error) {
	if b.client != nil {
		b.client.SetChannelID("chn_B")
		b.client.SetChannelID("chn_A")
		b.client = nil
	}
	return b.ReadCloser.Read(p)
}

type receiptTransport struct{ client *Client }

func (tr receiptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		resp.Body = &retargetOnRead{resp.Body, tr.client}
	}
	return resp, err
}

func TestUploadAttachmentRetiredWhileReadingReceipt(t *testing.T) {
	client := newAttachmentReceiptClient(t, "chn_A", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"id":"att_old","channel_id":"chn_A"}`)
	})
	client.httpClient.Transport = receiptTransport{client}
	att, err := client.UploadAttachment(t.Context(), "cnv_A", "a.txt", "text/plain", strings.NewReader("x"), 1)
	if att != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("accepted a receipt for the previous activation: %v", err)
	}
}

func TestUploadAttachmentRefusesBlankRequest(t *testing.T) {
	var calls atomic.Int32
	client := newAttachmentReceiptClient(t, "chn_keep", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"id":"att_keep"}`)
	})
	if _, err := client.UploadAttachment(t.Context(), "   ", "note.txt", "text/plain", strings.NewReader("payload!"), 8); err == nil {
		t.Fatal("blank conversation ID reached the server")
	}
	for _, dm := range []string{"dm_old", "dmc_global"} {
		if _, err := client.UploadAttachment(t.Context(), dm, "note.txt", "text/plain", strings.NewReader("payload!"), 8); err == nil {
			t.Fatal("global DM accepted a file")
		}
	}
	if _, err := client.UploadAttachment(t.Context(), "cnv_keep", "note.txt", "text/plain", nil, 8); err == nil {
		t.Fatal("missing file reached the server")
	}
	if _, err := client.UploadAttachment(t.Context(), "cnv_keep", "note.txt", "text/plain", strings.NewReader(""), 0); err == nil {
		t.Fatal("empty size reached the server")
	}
	if _, err := client.UploadAttachment(t.Context(), "cnv_keep", "note.txt", "text/plain", strings.NewReader("payload!"), 64<<20+1); err == nil {
		t.Fatal("oversized file reached the server")
	}
	if calls.Load() != 0 {
		t.Fatalf("blank request issued %d uploads", calls.Load())
	}
}

// The download link stays on this client's own origin and only a token echoed
// for this attachment is accepted.
func TestAttachmentDownloadURLBindsTokenToAttachment(t *testing.T) {
	const id = "att_dl"
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{name: "blank token", body: `{"attachment_id":"att_dl","media_token":"   "}`},
		{name: "foreign attachment", body: `{"attachment_id":"att_other","media_token":"tok_dl"}`},
		{name: "blank attachment", body: `{"attachment_id":"","media_token":"tok_dl"}`},
		{name: "null attachment", body: `{"attachment_id":null,"media_token":"tok_dl"}`},
		{name: "matching attachment", body: `{"attachment_id":"att_dl","media_token":"tok_dl"}`, ok: true},
		{name: "omitted attachment id", body: `{"media_token":"tok_dl"}`, ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/attachments/att_dl/media-token" || r.Header.Get("X-Channel-Id") != "chn_keep" {
					t.Errorf("unexpected media-token request: %s %s", r.Method, r.URL)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			client := NewClient(srv.URL)
			client.SetAuth("tok_access", "tok_refresh", "chn_keep")
			link, err := client.AttachmentDownloadURL(t.Context(), id)
			if calls.Load() != 1 {
				t.Fatalf("media-token calls = %d", calls.Load())
			}
			if !tc.ok {
				if err == nil {
					t.Fatal("accepted a conflicting download receipt")
				}
				return
			}
			if err != nil || !strings.HasPrefix(link, srv.URL+"/api/v1/media/attachments/att_dl?download=1&mt=") ||
				strings.Count(link, "://") != 1 {
				t.Fatalf("invalid download origin: %v", err)
			}
		})
	}

	// A server-offered external download/media URL is never adopted.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"attachment_id":"att_dl","media_token":"tok_dl",
			"media_url":"https://evil.example/steal","download_url":"https://evil.example/steal?download=1",
			"external_url":"https://evil.example/steal"}`)
	}))
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL)
	client.SetAuth("tok_access", "tok_refresh", "chn_keep")
	link, err := client.AttachmentDownloadURL(t.Context(), id)
	if err != nil || calls.Load() != 1 || link != srv.URL+"/api/v1/media/attachments/att_dl?download=1&mt=tok_dl" ||
		strings.Contains(link, "evil.example") {
		t.Fatalf("server URL adopted: %v", err)
	}
	if link, err := client.AttachmentDownloadURL(t.Context(), "  "); err == nil || link != "" || calls.Load() != 1 {
		t.Fatalf("blank attachment ID reached the server: err=%v calls=%d", err, calls.Load())
	}
}
