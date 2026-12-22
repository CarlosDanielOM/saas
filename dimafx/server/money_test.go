package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestForgedAndForeignReceiptsNeverReachTheAPI(t *testing.T) {
	l := newLab(t, nil)
	forged := signWith([]byte("attacker"), `{"alg":"HS256"}`, fields{"topic": "bits_transaction_receipt"})
	unsigned := signWith(testKey, `{"alg":"none"}`, fields{"topic": "bits_transaction_receipt"})
	stale := l.clock.Add(-31 * 24 * time.Hour)
	for name, value := range map[string]any{
		"forged": forged, "alg none": unsigned, "not a string": 5, "null": nil, "object": fields{}, "empty": "",
		"another buyer": l.receipt(fields{"userId": "88"}, nil), "no buyer": l.receipt(fields{"userId": absent}, nil),
		"fractional buyer": l.receipt(fields{"userId": 7.5}, nil), "no transaction": l.receipt(fields{"transactionId": absent}, nil),
		"key in another case": l.receipt(fields{"transactionId": absent, "TransactionID": "verified-tx"}, nil),
		"long transaction":    l.receipt(fields{"transactionId": strings.Repeat("x", 257)}, nil),
		"wrong topic":         sign(fields{"topic": "other", "data": fields{"transactionId": "verified-tx", "userId": "77"}}),
		"currency":            l.receipt(nil, fields{"cost": fields{"amount": 5, "type": "money"}}),
		"negative amount":     l.receipt(nil, fields{"cost": fields{"amount": -5, "type": "bits"}}),
		"fractional amount":   l.receipt(nil, fields{"cost": fields{"amount": 5.5, "type": "bits"}}),
		"unsafe amount":       l.receipt(nil, fields{"cost": fields{"amount": "9007199254740993", "type": "bits"}}),
		"blank sku":           l.receipt(nil, fields{"sku": " "}), "numeric sku": l.receipt(nil, fields{"sku": 5}),
		"old, seconds": l.receipt(fields{"time": fmt.Sprint(stale.Unix())}, nil), "old, milliseconds": l.receipt(fields{"time": stale.UnixMilli()}, nil),
		"old, date": l.receipt(fields{"time": stale.UTC().Format(time.RFC3339)}, nil), "old, Go date": l.receipt(fields{"time": stale.UTC().String()}, nil),
		"from the future": l.receipt(fields{"time": l.clock.Add(time.Hour).UnixMilli()}, nil),
		"test product":    l.receipt(nil, fields{"inDevelopment": true}), "test product, text": l.receipt(nil, fields{"inDevelopment": "true"}),
	} {
		body := expect(t, name, l.purchase(fields{"transactionReceipt": value}, l.viewer(nil)), 400)
		if body["code"] != "INVALID_BITS_RECEIPT" {
			t.Errorf("%s: code %v", name, body["code"])
		}
	}
	if len(l.calls) != 0 || l.tokens != 0 {
		t.Fatalf("%d API calls, %d Twitch tokens", len(l.calls), l.tokens)
	}
}

func TestVerifiedReceiptReplacesEverythingTheClientClaims(t *testing.T) {
	l := newLab(t, nil)
	expect(t, "purchase", l.purchase(fields{"transactionReceipt": l.receipt(nil, nil), "transactionID": "fake", "sku": "fake", "userID": "fake",
		"amount": 999, "displayName": "fake", "identityShared": false, "bitsTransaction": fields{"amount": 9999}, "action": "use_now", "ttsText": "hi <b>"}, l.viewer(nil)), 200)
	want := fields{"userID": "77", "opaqueUserID": "U77", "sku": "fake", "action": "use_now", "ttsText": "hi <b>", "identityShared": true,
		"bitsTransaction": fields{"transactionID": "verified-tx", "userID": "77", "sku": "bits5", "amount": 5.0, "inDevelopment": false,
			"verifiedChannelID": "42", "time": l.clock.UTC().Format("2006-01-02T15:04:05.000Z")}}
	if got := l.lastBody(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
	if call := l.calls[0]; call.path != "/extensions/dimafx/internal/channels/42/items/item/purchase" || call.token != "fixture-service-token" {
		t.Fatalf("call %+v", call)
	}
}

func TestLiveBitsNeedMatchingHelixAttribution(t *testing.T) {
	l := newLab(t, nil)
	cost := func(kind any, amount any) fields { return fields{"cost": fields{"type": kind, "amount": amount}} }
	for name, record := range map[string]fields{
		"other channel": l.record(fields{"broadcaster_id": "99"}, nil), "other buyer": l.record(fields{"user_id": "9"}, nil),
		"other kind": l.record(fields{"product_type": "OTHER"}, nil), "other product": l.record(nil, fields{"sku": "bits100"}),
		"other amount": l.record(nil, cost("bits", 10)), "free live product": l.record(nil, cost("bits", 0)), "amount as text": l.record(nil, cost("bits", "5")),
		"money": l.record(nil, cost("money", 5)), "test product": l.record(nil, fields{"inDevelopment": true}),
		"too old": l.record(fields{"timestamp": l.clock.Add(-31 * 24 * time.Hour).UTC().Format(time.RFC3339)}, nil), "bad time": l.record(fields{"timestamp": "yesterday"}, nil),
	} {
		l.helix = func() (int, string) { return 200, helixAnswer(record) }
		body := expect(t, name, l.purchase(fields{"transactionReceipt": l.receipt(nil, nil)}, l.viewer(nil)), 403)
		if body["code"] != "INVALID_BITS_RECEIPT" {
			t.Errorf("%s: code %v", name, body["code"])
		}
	}
	// Anything Twitch cannot settle yet keeps the receipt alive: 503, never a final answer.
	for name, answer := range map[string]func() (int, string){
		"not indexed": func() (int, string) { return 200, helixAnswer() }, "another record": func() (int, string) { return 200, helixAnswer(l.record(fields{"id": "x"}, nil)) },
		"401": func() (int, string) { return 401, "{}" }, "429": func() (int, string) { return 429, "{}" }, "503": func() (int, string) { return 503, "" },
		"not JSON": func() (int, string) { return 200, "<html>" }, "no data": func() (int, string) { return 200, "{}" },
		"no cost": func() (int, string) { return 200, helixAnswer(l.record(nil, fields{"cost": absent})) },
		"no flag": func() (int, string) { return 200, helixAnswer(l.record(nil, fields{"inDevelopment": absent})) },
		"no time": func() (int, string) { return 200, helixAnswer(l.record(fields{"timestamp": absent}, nil)) },
	} {
		l.helix = answer
		expect(t, name, l.purchase(fields{"transactionReceipt": l.receipt(nil, nil)}, l.viewer(nil)), 503)
	}
	if len(l.calls) != 0 {
		t.Fatalf("%d unconfirmed purchases reached the API", len(l.calls))
	}
	l.helix = func() (int, string) { return 200, helixAnswer(l.record(nil, nil)) }
	expect(t, "recovered", l.purchase(fields{"transactionReceipt": l.receipt(nil, nil)}, l.viewer(nil)), 200)
}

func TestSignedTestTransactionsNeverFundAWallet(t *testing.T) {
	l := newLab(t, map[string]string{"DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS": "true"})
	dev := l.record(nil, fields{"sku": "bits25", "inDevelopment": true, "cost": fields{"type": "bits", "amount": 25}})
	seconds := fmt.Sprint(l.clock.Unix())
	compact := fields{"transactionId": "verified-tx", "userId": "77", "time": seconds}
	asText, _ := json.Marshal(compact)
	for name, data := range map[string]any{
		"compact": compact, "as text": string(asText), "other spelling": fields{"transactionID": "verified-tx", "userID": 77, "time": l.clock.UnixMilli()},
		"empty product": with(compact, fields{"product": fields{"sku": "", "cost": fields{"type": "BITS", "amount": nil}, "inDevelopment": false}}),
		"zero cost":     with(compact, fields{"product": fields{"sku": "bits25", "cost": fields{"type": "bits", "amount": "0"}, "inDevelopment": true}}),
		"null fallback": with(compact, fields{"transactionId": nil, "transactionID": "verified-tx"}),
	} {
		l.helix = func() (int, string) { return 200, helixAnswer(dev) }
		signed := sign(fields{"topic": "bits_transaction_receipt", "data": data})
		expect(t, name, l.purchase(fields{"transactionReceipt": signed, "sku": "bits10000"}, l.viewer(nil)), 200)
		paid := l.lastBody()["bitsTransaction"].(map[string]any)
		if paid["amount"] != 0.0 || paid["sku"] != "bits25" || paid["inDevelopment"] != true {
			t.Errorf("%s: forwarded %v", name, paid)
		}
	}
	// A receipt that says "test" must not be confirmed by a live record.
	l.helix = func() (int, string) { return 200, helixAnswer(l.record(nil, nil)) }
	expect(t, "test receipt, live record", l.purchase(fields{"transactionReceipt": l.receipt(nil, fields{"inDevelopment": true})}, l.viewer(nil)), 403)
}

func TestLoggedOutViewersOnlyCheckOutWithBits(t *testing.T) {
	l := newLab(t, nil)
	token := l.viewer(fields{"opaque_user_id": "A77", "user_id": absent})
	for _, path := range []string{"purchase", "purchase/", "use-credit", "redeem", "tts-check"} {
		expect(t, path, l.request("POST", "/v1/channels/42/items/item/"+path, token, fields{"sku": "free"}), 403)
	}
	expect(t, "config", l.request("PATCH", "/v1/channels/42/me/config", token, "{}"), 403)
	if len(l.calls) != 0 {
		t.Fatal("a logged-out viewer changed something")
	}
	body := expect(t, "Bits", l.purchase(fields{"transactionReceipt": l.receipt(nil, nil)}, token), 200)
	if data := body["data"].(map[string]any); data["accepted"] != true || data["inventory"] != nil {
		t.Fatalf("a receipt must not open a private wallet: %v", data)
	}
	sent := l.lastBody()
	if _, present := sent["userID"]; present || sent["identityShared"] != false || sent["bitsTransaction"].(map[string]any)["userID"] != "77" {
		t.Fatalf("sent %v", sent)
	}
}

func TestOnlyReadsAndVerifiedPurchasesAreSentTwice(t *testing.T) {
	l := newLab(t, nil)
	paid := fields{"transactionReceipt": l.receipt(nil, nil)}
	for _, failure := range []int{0, 500, 503, 400, 409} {
		l.api = func(apiCall) (int, string) { return failure, `{"error":true}` }
		for _, test := range []struct {
			method, path string
			body         any
			safe         bool
		}{
			{"GET", "/v1/channels/42/items", nil, true}, {"GET", "/v1/channels/42/overlay-status", nil, true},
			{"POST", "/v1/channels/42/items/item/purchase", paid, true}, {"POST", "/v1/channels/42/items/item/purchase", fields{}, false},
			{"POST", "/v1/channels/42/items/item/use-credit", fields{}, false}, {"POST", "/v1/channels/42/items/item/redeem", fields{}, false},
			{"POST", "/v1/channels/42/items/item/tts-check", fields{}, false}, {"PATCH", "/v1/channels/42/me/config", fields{}, false},
			{"GET", "/v1/me", nil, false},
		} {
			l.calls = nil
			w := l.request(test.method, test.path, l.viewer(nil), test.body)
			want := []string{"internal"}
			if test.safe && (failure == 0 || failure >= 500) {
				want = append(want, "public")
			}
			var hosts []string
			for _, call := range l.calls {
				hosts = append(hosts, call.host)
			}
			if !reflect.DeepEqual(hosts, want) {
				t.Errorf("%s %s after %d: sent to %v, want %v", test.method, test.path, failure, hosts, want)
			}
			if failure == 0 && strings.Contains(w.Body.String(), "internal\"") || strings.Contains(w.Body.String(), "EOF") {
				t.Errorf("%s leaks the cause: %s", test.path, w.Body)
			}
		}
	}
	l.api = func(call apiCall) (int, string) {
		if call.host == "internal" {
			return 0, ""
		}
		return 200, `{"error":false,"data":[1]}`
	}
	expect(t, "public API answers", l.request("GET", "/v1/channels/42/items", l.viewer(nil), nil), 200)
}

// The panel forgets a paid receipt on a status below 500, so an answer that settles nothing must not have one.
func TestUnclearAnswersNeverLookFinal(t *testing.T) {
	l := newLab(t, nil)
	paid := fields{"transactionReceipt": l.receipt(nil, nil)}
	for name, test := range map[string]struct {
		status, want int
		body         string
	}{
		"cut off": {200, 503, cutOff}, "a page": {200, 502, "<html>"}, "empty": {204, 502, ""}, "cut off refusal": {409, 503, cutOff},
		"redirect": {302, 503, ""}, "permanent redirect": {308, 503, ""}, "a refusal page": {404, 404, "<html>"},
	} {
		l.api = func(apiCall) (int, string) { return test.status, test.body }
		for path, body := range map[string]fields{"purchase": paid, "use-credit": {}, "redeem": {}} {
			l.calls = nil
			expect(t, name+" "+path, l.request("POST", "/v1/channels/42/items/item/"+path, l.viewer(nil), body), test.want)
			want := 1
			if path == "purchase" && test.want >= 500 {
				want = 2
			}
			if len(l.calls) != want {
				t.Errorf("%s %s: %d calls, want %d", name, path, len(l.calls), want)
			}
			for _, call := range l.calls {
				if call.method != "POST" || call.host == "elsewhere" {
					t.Errorf("%s %s: followed to %s %s", name, path, call.method, call.host)
				}
			}
		}
		l.api = func(call apiCall) (int, string) {
			if call.host == "internal" {
				return test.status, test.body
			}
			return 200, `{"error":false,"data":{}}`
		}
		if test.want >= 500 {
			expect(t, name+", then the public API", l.purchase(paid, l.viewer(nil)), 200)
		}
	}
}

func TestAppTokenIsSharedAndRenewed(t *testing.T) {
	l := newLab(t, nil)
	buy := func() int { return l.purchase(fields{"transactionReceipt": l.receipt(nil, nil)}, l.viewer(nil)).Code }
	var wait sync.WaitGroup
	for range 20 {
		wait.Go(func() {
			if code := buy(); code != 200 {
				t.Errorf("status %d", code)
			}
		})
	}
	wait.Wait()
	if l.tokens < 1 || l.tokens > 2 {
		t.Fatalf("%d tokens for one burst", l.tokens)
	}
	before := l.tokens
	l.clock = l.clock.Add(3541 * time.Second)
	buy()
	if l.tokens != before+1 {
		t.Fatal("a token about to expire must be renewed")
	}
	l.helix = func() (int, string) { return 401, "{}" }
	if buy() != 503 || l.tokens != before+1 {
		t.Fatal("a refused token is a retryable failure")
	}
	l.helix = func() (int, string) { return 200, helixAnswer(l.record(nil, nil)) }
	if buy() != 200 || l.tokens != before+2 {
		t.Fatal("a refused token must be replaced")
	}
}

func TestReceiptWarningsAreFixedAndRare(t *testing.T) {
	l := newLab(t, nil)
	lines := captureLog(t)
	l.purchase(fields{"transactionReceipt": "private-receipt"}, l.viewer(nil))
	l.purchase(fields{"transactionReceipt": l.receipt(fields{"userId": "88"}, nil)}, l.viewer(nil))
	if lines.String() != "DimaFX receipt check: signature\n" {
		t.Fatalf("logged %q", lines)
	}
	l.clock = l.clock.Add(time.Minute)
	l.purchase(fields{"transactionReceipt": l.receipt(fields{"userId": "88"}, nil)}, l.viewer(nil))
	if !strings.HasSuffix(lines.String(), "DimaFX receipt check: account\n") {
		t.Fatalf("logged %q", lines)
	}
}
