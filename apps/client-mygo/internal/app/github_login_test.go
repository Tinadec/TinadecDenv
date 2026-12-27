package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/sdk"
	"tinadec.dev/denv/go-sdk/testutil"
)

func TestGitHubBrowserAttemptLifecycle(t *testing.T) {
	official, self := startMockOfficialAndSelfHost(t)
	defer official.Close()
	defer self.Close()
	var exchanges atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/official/handoff/exchange" && exchanges.Add(1) == 1 {
			http.Error(w, "exchange declined", http.StatusUnauthorized)
			return
		}
		official.Config.Handler.ServeHTTP(w, r)
	}))
	defer hub.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	post, calls := testUIQueue(ctx)
	var opened []string
	focus := 0
	m := NewAppModel(Options{OfficialURL: hub.URL, StatePath: "memory", CacheDir: testutil.CacheDir(t), PostToUI: post, OpenURL: func(raw string) { opened = append(opened, raw) }, Window: &WindowControls{Focus: func() { focus++ }}})
	defer m.Close()
	s := ui.NewTester(m.Render, 1220, 800)
	defer s.Close()
	s.Frame()
	click := func(label string) {
		t.Helper()
		if err := s.Click(label); err != nil {
			t.Fatalf("control not clickable: %s", label)
		}
		s.Advance(300 * time.Millisecond)
	}
	pump := func(done func() bool) {
		t.Helper()
		for !done() {
			select {
			case f := <-calls:
				f()
				s.Frame()
			case <-ctx.Done():
				t.Fatal("no login result")
			}
		}
		s.Advance(300 * time.Millisecond)
	}
	start := func() string {
		t.Helper()
		n := len(opened)
		click("使用 GitHub 登录 Tinadec")
		if len(opened) != n+1 || !m.AuthPending || !s.HasText("重新打开浏览器") {
			t.Fatal("missing pending login controls")
		}
		u, err := url.Parse(opened[n])
		if err != nil || u.Scheme+"://"+u.Host != hub.URL || u.Path != "/api/v1/auth/github/start" || u.Query().Get("intent") != "desktop_login" {
			t.Fatal("wrong official entry")
		}
		target, err := url.Parse(u.Query().Get("return_to"))
		if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || target.String() != m.authSess.CallbackURL {
			t.Fatal("wrong loopback target")
		}
		return target.String()
	}
	browser := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	defer browser.CloseIdleConnections()
	visit := func(target, query string, want int) {
		t.Helper()
		res, err := browser.Get(target + "?" + query)
		if err != nil {
			if want != 0 {
				t.Fatal("callback unreachable")
			}
			return
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("callback returned %d, want %d", res.StatusCode, want)
		}
	}
	old := start()
	click("重新打开浏览器")
	if len(opened) != 2 || opened[0] != opened[1] {
		t.Fatal("reopened a different attempt")
	}
	click("取消")
	visit(old, "error=cancelled", 0)
	if m.AuthPending || m.AuthPendingURL != "" || m.authSess != nil || m.StatusMessage != "" {
		t.Fatal("cancel left an active login")
	}
	current := start()
	if current == old {
		t.Fatal("old callback reused")
	}
	visit(current, "error=declined", http.StatusBadRequest)
	pump(func() bool { return m.authSess == nil })
	if m.Authenticated || m.AuthPending || m.StatusMessage != "" || m.ErrorMessage == "" || !s.HasText(m.ErrorMessage) || exchanges.Load() != 0 {
		t.Fatal("browser failure left a waiting or successful state")
	}
	visit(start(), "official_intent=desktop_login&official_code=first", http.StatusOK)
	pump(func() bool { return m.authSess == nil })
	if m.Authenticated || m.ErrorMessage == "" || m.AuthPending || m.AuthPendingURL != "" || exchanges.Load() != 1 || focus != 0 {
		t.Fatal("failed exchange activated a workspace or left login pending")
	}
	visit(start(), "official_intent=desktop_login&official_code=second", http.StatusOK)
	pump(func() bool { return m.authSess == nil })
	if !m.Authenticated || m.SelfUser == nil || m.SelfUser.ID != "usr_ada" || exchanges.Load() != 2 || focus != 1 || m.AuthPending || m.AuthPendingURL != "" {
		t.Fatal("retry did not activate the verified account")
	}
	m.SignOut()
	s.Advance(time.Second)
	logout := start()
	m.SignOut()
	visit(logout, "error=closed", 0)
	s.Advance(time.Second)
	quit := start()
	m.Close()
	visit(quit, "error=closed", 0)
}

func TestGitHubBrowserDeadlineClearsWait(t *testing.T) {
	m := NewAppModel(Options{StatePath: "memory", CacheDir: testutil.CacheDir(t), OfficialURL: "https://official.example"})
	defer m.Close()
	session, err := sdk.StartDesktopGitHubLogin(m.officialURL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	m.authSess, m.authCancel, m.AuthPending, m.AuthPendingURL = session, cancel, true, session.StartURL
	m.waitForGitHubLogin(ctx, session)
	if m.AuthPending || m.AuthPendingURL != "" || m.authSess != nil || m.StatusMessage != "" || m.ErrorMessage != "GitHub 登录超时，请重新登录" {
		t.Fatal("deadline did not restore the sign-in action")
	}
}
