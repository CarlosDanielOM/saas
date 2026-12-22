package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	twitchTokenURL        = "https://id.twitch.tv/oauth2/token"
	twitchTransactionsURL = "https://api.twitch.tv/helix/extensions/transactions"
)

// transaction is a Bits transaction confirmed by Twitch, as the dimabot API expects it.
type transaction struct {
	TransactionID     string `json:"transactionID"`
	UserID            string `json:"userID"`
	SKU               string `json:"sku"`
	Amount            int64  `json:"amount"`
	Time              string `json:"time"`
	InDevelopment     bool   `json:"inDevelopment"`
	VerifiedChannelID string `json:"verifiedChannelID"`
}

type lookup int

const (
	confirmed lookup = iota
	pending          // Twitch cannot confirm it yet: the panel keeps the receipt and tries again
	mismatch         // final: not this channel, buyer or product
)

type appToken struct {
	value      string
	validUntil time.Time
}

type twitch struct {
	cfg  config
	http *http.Client
	now  func() time.Time

	mu      sync.Mutex
	token   *appToken
	refresh func() (*appToken, error) // the request in progress, shared by everyone who needs a token
}

func (t *twitch) appToken() (*appToken, error) {
	t.mu.Lock()
	if t.token != nil && t.token.validUntil.After(t.now()) {
		defer t.mu.Unlock()
		return t.token, nil
	}
	if t.refresh == nil {
		t.refresh = sync.OnceValues(func() (*appToken, error) {
			token, err := t.issueToken()
			t.mu.Lock()
			defer t.mu.Unlock()
			t.refresh = nil
			if err == nil {
				t.token = token
			}
			return token, err
		})
	}
	refresh := t.refresh
	t.mu.Unlock()
	return refresh()
}

func (t *twitch) issueToken() (*appToken, error) {
	if t.cfg.clientSecret == "" {
		return nil, errors.New("DimaFX Twitch API credentials unavailable")
	}
	form := url.Values{"client_id": {t.cfg.clientID}, "client_secret": {t.cfg.clientSecret}, "grant_type": {"client_credentials"}}
	var issued struct {
		AccessToken string  `json:"access_token"`
		ExpiresIn   float64 `json:"expires_in"`
	}
	status, err := t.do(http.MethodPost, twitchTokenURL, 4500*time.Millisecond, strings.NewReader(form.Encode()),
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, &issued)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK || issued.AccessToken == "" || issued.ExpiresIn <= 0 {
		return nil, errors.New("DimaFX Twitch app authorization unavailable")
	}
	return &appToken{issued.AccessToken, t.now().Add(time.Duration(issued.ExpiresIn-60) * time.Second)}, nil
}

// do sends one request to Twitch and decodes a 2xx JSON answer. It is never tied to the viewer's own request:
// closing the panel must not abandon a checkout halfway.
func (t *twitch) do(method, address string, timeout time.Duration, body io.Reader, header http.Header, into any) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return 0, err
	}
	req.Header = header
	res, err := t.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return res.StatusCode, nil
	}
	content, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, err
	}
	return res.StatusCode, json.Unmarshal(content, into)
}

// confirm asks Helix for the receipt's transaction. A valid signature alone cannot establish the channel. Test
// transactions are indexed by Helix too, so both modes need matching attribution and the same payer. The
// second result is a fixed reason to log, empty when confirmed.
func (t *twitch) confirm(bits *receipt, channelID string) (lookup, *transaction, string) {
	if t.cfg.clientID == "" {
		return pending, nil, "configuration"
	}
	token, err := t.appToken()
	if err != nil {
		return pending, nil, "lookup-failed"
	}
	query := url.Values{"extension_id": {t.cfg.clientID}, "id": {bits.transactionID}}
	var answer struct {
		Data []map[string]any `json:"data"`
	}
	status, err := t.do(http.MethodGet, twitchTransactionsURL+"?"+query.Encode(), 5*time.Second, nil,
		http.Header{"Client-Id": {t.cfg.clientID}, "Authorization": {"Bearer " + token.value}}, &answer)
	if err != nil {
		return pending, nil, "lookup-failed"
	}
	if status == http.StatusUnauthorized {
		t.mu.Lock()
		if t.token == token {
			t.token = nil
		}
		t.mu.Unlock()
	}
	if status < 200 || status > 299 {
		return pending, nil, "helix-http"
	}
	var record map[string]any
	for _, candidate := range answer.Data {
		if candidate["id"] == bits.transactionID {
			record = candidate
			break
		}
	}
	if record == nil {
		return pending, nil, "not-indexed"
	}

	text := func(from map[string]any, name string) string { value, _ := from[name].(string); return value }
	product, _ := record["product_data"].(map[string]any)
	cost, _ := product["cost"].(map[string]any)
	sku, broadcasterID, userID, stamp := text(product, "sku"), text(record, "broadcaster_id"), text(record, "user_id"), text(record, "timestamp")
	if cost == nil || sku == "" || broadcasterID == "" || userID == "" || stamp == "" {
		return pending, nil, "incomplete"
	}
	development, ok := product["inDevelopment"].(bool)
	if !ok {
		return pending, nil, "development-flag"
	}
	at, timeErr := time.Parse(time.RFC3339, stamp)
	amount, whole := wholeNumber(cost["amount"], maxSafeInteger)
	switch {
	case broadcasterID != channelID, userID != bits.userID,
		record["product_type"] != "BITS_IN_EXTENSION",
		timeErr != nil, !recentTransaction(at, t.now()),
		!isBits(cost["type"]), !whole, amount < 1 && !development,
		development && !t.cfg.allowDevelopmentProducts,
		bits.development && !development,
		bits.sku != nil && *bits.sku != sku,
		bits.amount != nil && *bits.amount != amount && !(development && *bits.amount == 0):
		return mismatch, nil, "helix-mismatch"
	}
	if development {
		amount = 0 // test transactions never fund a real wallet, even when Twitch reports the list cost
	}
	return confirmed, &transaction{TransactionID: bits.transactionID, UserID: userID, SKU: sku, Amount: amount,
		Time: at.UTC().Format("2006-01-02T15:04:05.000Z"), InDevelopment: development, VerifiedChannelID: channelID}, ""
}
