package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// identity is what a verified Twitch extension JWT says about the caller. IDs are nil when the token has none.
type identity struct {
	channelID    string
	userID       *string // only after the viewer shared their identity
	opaqueUserID *string
	broadcaster  bool
}

func (id *identity) shared() bool { return id.userID != nil && *id.userID != "" }
func (id *identity) loggedIn() bool {
	return id.opaqueUserID != nil && strings.HasPrefix(*id.opaqueUserID, "U")
}
func (id *identity) loggedOut() bool {
	return id.opaqueUserID != nil && strings.HasPrefix(*id.opaqueUserID, "A")
}

// authenticate verifies the caller's Twitch token, or answers the request and returns nil.
func (s *server) authenticate(w http.ResponseWriter, r *http.Request) *identity {
	if problem := s.cfg.problem(); problem != "" {
		log.Print(problem)
		sendError(w, http.StatusServiceUnavailable, "DimaFX production configuration invalid; operator action required")
		return nil
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer {
		token = r.Header.Get("X-Extension-Jwt")
	}
	if token == "" {
		sendError(w, http.StatusUnauthorized, "Missing Twitch Extension token")
		return nil
	}
	var claims map[string]any
	if len(s.cfg.signingKey) > 0 {
		claims = verifyJWT(token, s.cfg.signingKey)
	} else if !s.cfg.production && s.cfg.allowUnverifiedJWT {
		claims = decodeClaims(token)
	}
	id := identityFrom(claims, s.now())
	if id == nil {
		sendError(w, http.StatusUnauthorized, "Invalid Twitch Extension token")
	}
	return id
}

func identityFrom(claims map[string]any, now time.Time) *identity {
	channelID, _ := claims["channel_id"].(string)
	userID, userOK := optionalString(claims, "user_id")
	opaqueUserID, opaqueOK := optionalString(claims, "opaque_user_id")
	expires, ok := claims["exp"].(float64)
	if channelID == "" || !userOK || !opaqueOK || !ok || expires*1000 <= float64(now.UnixMilli()) {
		return nil
	}
	return &identity{channelID: channelID, userID: userID, opaqueUserID: opaqueUserID, broadcaster: claims["role"] == "broadcaster"}
}

// optionalString accepts a missing claim or a string. Anything else, null included, is not acceptable.
func optionalString(claims map[string]any, name string) (*string, bool) {
	value, present := claims[name]
	if !present {
		return nil, true
	}
	text, ok := value.(string)
	return &text, ok
}

// verifyJWT returns the claims of a token signed with key, or nil. It does not look at the expiry:
// authentication requires one, receipts have their own age rule.
func verifyJWT(token string, key []byte) map[string]any {
	parts := strings.Split(token, ".")
	if len(key) == 0 || len(parts) != 3 || parts[0] == "" || parts[1] == "" {
		return nil
	}
	if header := decodeSegment(parts[0]); header["alg"] != "HS256" {
		return nil
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(decodeBase64(parts[2]), mac.Sum(nil)) {
		return nil
	}
	return decodeSegment(parts[1])
}

// decodeClaims reads a token without checking it. Local development only.
func decodeClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	return decodeSegment(parts[1])
}

func decodeSegment(segment string) map[string]any {
	var value map[string]any
	if json.Unmarshal(decodeBase64(segment), &value) != nil {
		return nil
	}
	return value
}

// receipt is what a signed Bits receipt says. It identifies the transaction; the authoritative product and
// time come from the matching Helix record, in Local and Hosted Test too. Nil means the receipt did not say.
type receipt struct {
	transactionID, userID string
	sku                   *string
	amount                *int64
	development           bool
}

const maxReceiptAge = 30 * 24 * time.Hour

func recentTransaction(at, now time.Time) bool {
	return !at.After(now.Add(5*time.Minute)) && !at.Before(now.Add(-maxReceiptAge))
}

// verifyReceipt checks a receipt sent by the panel. On failure it returns nil and one fixed, loggable reason.
func (s *server) verifyReceipt(raw json.RawMessage, id *identity) (*receipt, string) {
	var signed string
	if json.Unmarshal(raw, &signed) != nil {
		return nil, "signature"
	}
	claims := verifyJWT(signed, s.cfg.signingKey)
	if claims == nil {
		return nil, "signature"
	}
	if claims["topic"] != "bits_transaction_receipt" {
		return nil, "topic"
	}
	content := claims["data"]
	if text, ok := content.(string); ok {
		if json.Unmarshal([]byte(text), &content) != nil {
			return nil, "data"
		}
	}
	data, ok := content.(map[string]any)
	if !ok {
		return nil, "data"
	}
	transactionID, ok := firstOf(data, "transactionId", "transactionID").(string)
	if !ok || strings.TrimSpace(transactionID) == "" || len(transactionID) > 256 {
		return nil, "transaction"
	}
	payer := firstOf(data, "userId", "userID")
	userID, ok := payer.(string)
	if number, isNumber := wholeNumber(payer, maxSafeInteger); isNumber && number > 0 {
		userID, ok = strconv.FormatInt(number, 10), true
	}
	if !ok || strings.TrimSpace(userID) == "" {
		return nil, "payer"
	}
	if id.shared() && *id.userID != userID {
		return nil, "account"
	}
	// A readable receipt time is checked here as well as the mandatory Helix timestamp.
	if at, readable := receiptTime(data["time"]); readable && !recentTransaction(at, s.now()) {
		return nil, "age"
	}

	// Never infer that a missing product, cost or development flag means a live payment.
	result := &receipt{transactionID: transactionID, userID: userID}
	product, _ := data["product"].(map[string]any)
	if value := product["sku"]; value != nil && value != "" {
		sku, ok := value.(string)
		if !ok || strings.TrimSpace(sku) == "" {
			return nil, "sku"
		}
		result.sku = &sku
	}
	cost, _ := product["cost"].(map[string]any)
	if value := cost["type"]; value != nil && value != "" && !isBits(value) {
		return nil, "currency"
	}
	if value := cost["amount"]; value != nil && value != "" {
		amount, ok := wholeNumber(value, maxSafeInteger)
		if text, isText := value.(string); isText && digits.MatchString(text) {
			amount, ok = parseWhole(text)
		}
		if !ok {
			return nil, "amount"
		}
		result.amount = &amount
	}
	mode := product["inDevelopment"]
	result.development = mode == true || mode == "true"
	if result.development && !s.cfg.allowDevelopmentProducts {
		return nil, "development"
	}
	return result, ""
}

const maxSafeInteger = 1<<53 - 1

var digits = regexp.MustCompile(`^[0-9]+$`)

func isBits(value any) bool {
	text, ok := value.(string)
	return ok && strings.ToLower(text) == "bits"
}

// wholeNumber accepts a JSON number that is an integer from 0 to max.
func wholeNumber(value any, max int64) (int64, bool) {
	number, ok := value.(float64)
	if !ok || number < 0 || number > float64(max) || number != math.Trunc(number) {
		return 0, false
	}
	return int64(number), true
}

func parseWhole(text string) (int64, bool) {
	number, err := strconv.ParseInt(text, 10, 64)
	return number, err == nil && number <= maxSafeInteger
}

func firstOf(data map[string]any, names ...string) any {
	for _, name := range names {
		if value := data[name]; value != nil {
			return value
		}
	}
	return nil
}

// receiptTime reads Unix seconds, Unix milliseconds or a date, whichever Twitch sent.
func receiptTime(value any) (time.Time, bool) {
	stamp, _ := value.(string)
	if number, ok := wholeNumber(value, maxSafeInteger); ok {
		stamp = strconv.FormatInt(number, 10)
	}
	if digits.MatchString(stamp) {
		number, _ := parseWhole(stamp)
		switch len(stamp) {
		case 10:
			return time.Unix(number, 0), true
		case 13:
			return time.UnixMilli(number), true
		}
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", time.DateTime, time.DateOnly, "2006-01-02 15:04:05 -0700 MST", time.RFC1123, time.RFC1123Z} {
		if at, err := time.Parse(layout, stamp); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}
