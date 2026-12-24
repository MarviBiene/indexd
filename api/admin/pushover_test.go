package admin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.sia.tech/core/types"
	"go.sia.tech/indexd/alerts"
)

type pushTransport func(*http.Request) (*http.Response, error)

func (f pushTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestPushAdmin(t *testing.T) {
	token, user := strings.Repeat("A", 30), strings.Repeat("b", 30)
	sent := false
	p := &pushService{path: filepath.Join(t.TempDir(), "pushover.json")}
	p.client = &http.Client{Transport: pushTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.pushover.net/1/messages.json" || r.PostFormValue("user") != user || r.PostFormValue("token") != token || r.PostFormValue("message") == "" {
			t.Fatal("invalid outgoing request")
		}
		sent = true
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":1}`))}, nil
	})}
	h := NewAPI(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, func(a *admin) { a.push = p })
	request := func(method, suffix, body string) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/settings/pushover"+suffix, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, r)
		if w.Code < 200 || w.Code >= 300 || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), user) {
			t.Fatalf("unexpected status or secret exposure: %d", w.Code)
		}
		return w.Body.String()
	}
	request("PUT", "", `{"enabled":true,"token":"`+token+`","user":"`+user+`"}`)
	request("PUT", "", `{"enabled":true,"thresholdSc":100}`)
	if info, err := os.Stat(p.path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("expected private settings file")
	}
	if body := request("GET", "", ""); !strings.Contains(body, "configured") {
		t.Fatal("missing redacted status")
	}
	if sent {
		t.Fatal("saving settings sent a test message")
	}
	request("POST", "/test", "{}")
	if !sent {
		t.Fatal("test message missing")
	}
	request("PUT", "", `{"clearKeys":true}`)
	if c := p.snapshot(); c.Enabled || c.Token != "" || c.User != "" {
		t.Fatal("keys not cleared")
	}
}

func TestPushTransitions(t *testing.T) {
	var state pushState
	c := pushSettings{Enabled: true, ThresholdSC: 100, Warnings: true}
	low, ok := types.Siacoins(99), types.Siacoins(100)
	var messages []string
	var list []alerts.Alert
	check := func(funds *types.Currency) {
		state.check(time.Now(), c, funds, list, func(m string, high bool) bool {
			messages = append(messages, m)
			return true
		})
	}
	check(&low)
	check(nil)
	check(&low)
	if len(messages) != 0 {
		t.Fatal("alert on transient dip or missing balance")
	}
	check(&low)
	check(&low)
	check(&ok)
	check(&ok)
	if len(messages) != 2 || !strings.Contains(messages[0], "niedrig") || !strings.Contains(messages[1], "wieder OK") {
		t.Fatal(messages)
	}
	list = []alerts.Alert{{ID: types.Hash256{1}, Severity: alerts.SeverityWarning, Message: "Lost sectors"}}
	check(&ok)
	check(&ok)
	list[0].Severity = alerts.SeverityCritical
	check(&ok)
	if len(messages) != 4 {
		t.Fatal(messages)
	}
}
