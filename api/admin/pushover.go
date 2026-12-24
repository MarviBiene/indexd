package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"go.sia.tech/core/types"
	"go.sia.tech/indexd/alerts"
	"go.sia.tech/jape"
	"go.uber.org/zap"
)

type pushSettings struct {
	Enabled     bool   `json:"enabled"`
	ThresholdSC uint64 `json:"thresholdSc"`
	Warnings    bool   `json:"warnings"`
	Token       string `json:"token,omitempty"`
	User        string `json:"user,omitempty"`
}

type pushService struct {
	mu     sync.Mutex
	path   string
	config pushSettings
	client *http.Client
}

var validPushKey = regexp.MustCompile("^[A-Za-z0-9]{30}$")

func (c pushSettings) valid() bool {
	if c.ThresholdSC > 1_000_000_000_000 {
		return false
	}
	if c.Token == "" && c.User == "" {
		return !c.Enabled
	}
	return validPushKey.MatchString(c.Token) && validPushKey.MatchString(c.User)
}

func (p *pushService) snapshot() pushSettings {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.config
}

// A blank key retains the saved key. Never send credentials to the browser.
func (p *pushService) save(c pushSettings, clearKeys bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if clearKeys {
		c.Token, c.User, c.Enabled = "", "", false
	} else {
		if c.Token == "" {
			c.Token = p.config.Token
		}
		if c.User == "" {
			c.User = p.config.User
		}
	}
	if !c.valid() {
		return errors.New("invalid Pushover settings")
	}
	f, err := os.CreateTemp(filepath.Dir(p.path), ".pushover-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(c)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p.path); err != nil {
		return err
	}
	p.config = c
	return nil
}

// StartPushover starts the optional notification worker. Its lifetime is
// independent of browser sessions. Stop it before closing wallet or storage.
func StartPushover(ctx context.Context, dir string, chain ChainManager, sub Subscriber, wallet Wallet, alerter Alerter, log *zap.Logger) (Option, func()) {
	p := &pushService{
		path:   filepath.Join(dir, "pushover.json"),
		config: pushSettings{Warnings: true},
		client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
	var saved pushSettings
	if data, err := os.ReadFile(p.path); err == nil {
		if json.Unmarshal(data, &saved) == nil && saved.valid() {
			p.config = saved
		} else {
			log.Warn("invalid pushover.json, notifications disabled")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Warn("cannot read pushover.json, notifications disabled", zap.Error(err))
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		var state pushState
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				c := p.snapshot()
				if !c.Enabled {
					state = pushState{}
					continue
				}
				var balance *types.Currency
				if c.ThresholdSC > 0 {
					tip := chain.TipState()
					scanned, err := sub.LastScannedIndex()
					if err == nil && scanned == tip.Index && time.Since(tip.PrevTimestamps[0]) < 3*time.Hour {
						if b, err := wallet.Balance(); err == nil {
							balance = &b.Spendable
						}
					}
				}
				list, err := alerter.Alerts(0, 0)
				if err != nil {
					log.Warn("cannot read indexd alerts", zap.Error(err))
					continue
				}
				state.check(now, c, balance, list, func(message string, high bool) bool {
					if err := p.send(ctx, c, message, high); err != nil {
						log.Warn("Pushover delivery failed", zap.Error(err))
						return false
					}
					return true
				})
			}
		}
	}()
	return func(a *admin) { a.push = p }, func() {
		cancel()
		<-done
	}
}

type pushState struct {
	last       pushSettings
	low        bool
	samples    int
	seen       map[types.Hash256]string
	retryAfter time.Time
}

// Send a single digest per interval. Failed deliveries do not consume alerts.
func (s *pushState) check(now time.Time, c pushSettings, funds *types.Currency, list []alerts.Alert, send func(string, bool) bool) {
	if s.last != c {
		*s = pushState{last: c, seen: make(map[types.Hash256]string)}
	}
	if !c.Enabled || now.Before(s.retryAfter) {
		return
	}
	var lines []string
	var high bool
	low := s.low
	if funds == nil || c.ThresholdSC == 0 || (funds.Cmp(types.Siacoins(1).Mul64(c.ThresholdSC)) < 0) == s.low {
		s.samples = 0
	} else if s.samples++; s.samples >= 2 {
		low = !s.low
		if low {
			high = true
			lines = append(lines, fmt.Sprintf("Wallet niedrig: %s verfügbar (Grenze %d SC)", funds.String(), c.ThresholdSC))
		} else {
			lines = append(lines, "Wallet wieder OK: "+funds.String()+" verfügbar")
		}
	}
	current := make(map[types.Hash256]string)
	for _, alert := range list {
		if alert.Severity < alerts.SeverityError && (!c.Warnings || alert.Severity != alerts.SeverityWarning) {
			continue
		}
		label := alert.Severity.String() + ": " + alert.Message
		// Track changing host sets, but never forward raw alert data or logs.
		key := label
		if hosts, ok := alert.Data["hostKeys"].([]types.PublicKey); ok {
			keys := make([]string, len(hosts))
			for i, hk := range hosts {
				keys[i] = hk.String()
			}
			slices.Sort(keys)
			key += strings.Join(keys, ",")
			label += fmt.Sprintf(" (%d Hosts)", len(keys))
		}
		current[alert.ID] = key
		if s.seen[alert.ID] != key {
			high = high || alert.Severity >= alerts.SeverityError
			lines = append(lines, label)
		}
	}
	if len(lines) > 0 {
		msg := strings.Join(lines, "\n")
		if chars := []rune(msg); len(chars) > 1000 {
			msg = string(chars[:980]) + "… (siehe indexd)"
		}
		if !send(msg, high) {
			s.retryAfter = now.Add(15 * time.Minute)
			return
		}
	}
	s.seen, s.low = current, low
}

func (p *pushService) send(ctx context.Context, c pushSettings, message string, high bool) error {
	if c.Token == "" || !c.valid() {
		return errors.New("save valid Pushover credentials first")
	}
	form := url.Values{"token": {c.Token}, "user": {c.User}, "title": {"indexd"}, "message": {message}}
	if high {
		form.Set("priority", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.pushover.net/1/messages.json", strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("cannot create Pushover request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client.Do(req)
	if err != nil {
		return errors.New("Pushover unreachable")
	}
	defer resp.Body.Close()
	var result struct {
		Status int `json:"status"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&result) != nil || result.Status != 1 {
		return fmt.Errorf("Pushover rejected message (HTTP %d)", resp.StatusCode)
	}
	return nil
}

func (a *admin) handlePush(jc jape.Context) {
	jc.ResponseWriter.Header().Set("Cache-Control", "no-store")
	switch jc.Request.Method {
	case http.MethodGet:
		c := a.push.snapshot()
		jc.Encode(map[string]any{
			"enabled": c.Enabled, "thresholdSc": c.ThresholdSC,
			"warnings": c.Warnings, "configured": c.Token != "" && c.User != "",
		})
	case http.MethodPut:
		var update struct {
			pushSettings
			ClearKeys bool `json:"clearKeys"`
		}
		body := http.MaxBytesReader(jc.ResponseWriter, jc.Request.Body, 4096)
		data, err := io.ReadAll(body)
		if err != nil || json.Unmarshal(data, &update) != nil {
			jc.Error(errors.New("invalid Pushover request"), http.StatusBadRequest)
			return
		}
		if err := a.push.save(update.pushSettings, update.ClearKeys); err != nil {
			jc.Error(errors.New("check Pushover keys, threshold and data directory permissions"), http.StatusBadRequest)
		}
	case http.MethodPost:
		if mediaType, _, _ := mime.ParseMediaType(jc.Request.Header.Get("Content-Type")); mediaType != "application/json" {
			jc.Error(errors.New("expected JSON request"), http.StatusUnsupportedMediaType)
			return
		}
		if err := a.push.send(jc.Request.Context(), a.push.snapshot(), "Testnachricht von indexd", false); err != nil {
			jc.Error(err, http.StatusBadGateway)
		}
	}
}
