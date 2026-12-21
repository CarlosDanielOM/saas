package billing

import (
	"context"
	"encoding/json"
	"math"
	"math/big"
	"net"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// The same table runs in TypeScript (dimabot/src/utils/brand_banner_discount.test.ts).
type discountVectors struct {
	Discounted [][2]float64 `json:"discounted"`
	Resolve    []struct {
		Name     string `json:"name"`
		Credits  float64
		Discount struct {
			Mode        string  `json:"mode"`
			Eligible    bool    `json:"eligible"`
			ListCredits float64 `json:"listCredits"`
		} `json:"discount"`
		After float64  `json:"credits_after"`
		List  *float64 `json:"list"`
	} `json:"resolve"`
}

func loadVectors(t *testing.T) discountVectors {
	t.Helper()
	raw, err := os.ReadFile("../../../dimabot/src/utils/brand_banner_discount.vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v discountVectors
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Discounted) < 20 || len(v.Resolve) < 10 {
		t.Fatal("vectors", err)
	}
	return v
}

func TestDiscountVectorsSharedWithTypeScript(t *testing.T) {
	v := loadVectors(t)
	for _, row := range v.Discounted {
		if got := DiscountedCredits(row[0]); got != row[1] || DiscountCanSave(row[0]) != (row[1] < row[0]) {
			t.Fatalf("credits %v: got %v want %v", row[0], got, row[1])
		}
	}
	for credits := int64(1); credits <= 10000; credits++ {
		exact := new(big.Int).Div(big.NewInt(credits*9+9), big.NewInt(10)).Int64()
		if DiscountedCredits(float64(credits)) != float64(exact) {
			t.Fatal(credits)
		}
	}
	for _, credits := range []float64{0, -1, -25000, 1.5, math.NaN(), math.Inf(1), maxSafeInteger} {
		if got := DiscountedCredits(credits); !(got == credits || (math.IsNaN(got) && math.IsNaN(credits))) {
			t.Fatal(credits, got)
		}
	}
	for _, row := range v.Resolve {
		d := ApplyDiscount(row.Discount.Eligible)
		if row.Discount.Mode == "preapplied" {
			d = PreappliedDiscount(row.Discount.ListCredits)
		}
		credits, list, ok := ResolveDiscount(row.Credits, d)
		if credits != row.After || ok != (row.List != nil) || (ok && list != *row.List) {
			t.Fatalf("%s: %v %v %v", row.Name, credits, list, ok)
		}
	}
	// A discounted charge re-sent as preapplied stays as it is.
	credits, list, _ := ResolveDiscount(2750, ApplyDiscount(true))
	if again, againList, ok := ResolveDiscount(credits, PreappliedDiscount(list)); !ok || again != 2475 || againList != 2750 {
		t.Fatal("preapplied replay")
	}
}

func TestDiscountedEventShapes(t *testing.T) {
	fixed, characters, zero := 48.0, 32, 0.0
	llm := &LLM{Model: "openai/test:model", PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
	list := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name         string
		u            Usage
		usd, credits float64
		cents        any
		listCredits  *float64
	}{
		// LLM: _cost and cost stay the real provider charge; only credits change.
		{"llm eligible", Usage{Cost: 0.001234, LLM: llm, Discount: ApplyDiscount(true)}, 0.001234, 112, 0.1234, list(124)},
		{"llm not eligible", Usage{Cost: 0.001234, LLM: llm, Discount: ApplyDiscount(false)}, 0.001234, 124, 0.1234, nil},
		{"llm zero value", Usage{Cost: 0.001234, LLM: llm}, 0.001234, 124, 0.1234, nil},
		{"llm saves nothing", Usage{Cost: 0.000007, LLM: llm, Discount: ApplyDiscount(true)}, 0.000007, 1, 0.0007, nil},
		{"included review", Usage{Cost: 0.001234, LLM: llm, NoCharge: true, Discount: ApplyDiscount(true)}, 0.001234, 0, 0.1234, nil},
		// Voice: credits arrive preapplied; cost and _cost never change.
		{"voice preapplied", Usage{Cost: 0.00041, Credits: list(44), Characters: &characters, Discount: PreappliedDiscount(48)}, 0.00041, 44, 0.041, list(48)},
		{"voice preapplied without saving", Usage{Cost: 0.00041, Credits: &fixed, Characters: &characters, Discount: PreappliedDiscount(48)}, 0.00041, 48, 0.041, nil},
		{"token plan voice", Usage{Cost: 0.00192, ProviderCost: &zero, Credits: list(44), Characters: &characters, Discount: PreappliedDiscount(48)}, 0.00192, 44, 0.0, list(48)},
		// Fixed price (clips): cost is our price, so it follows the credits.
		{"clip eligible", Usage{Cost: 2.75, Discount: ApplyDiscount(true)}, 0.02475, 2475, nil, list(2750)},
		{"clip not eligible", Usage{Cost: 2.75}, 0.0275, 2750, nil, nil},
		{"activation", Usage{Cost: -25, Reason: "Free benefits", Discount: ApplyDiscount(true)}, -0.25, -25000, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := tc.u
			u.CustomerID = "c"
			e, err := u.event()
			if err != nil {
				t.Fatal(err)
			}
			m := e.Metadata
			if m["credits"] != tc.credits || m["cost"] != tc.usd || object(m["_cost"])["amount"] != tc.cents {
				t.Fatalf("accounting: %#v", m)
			}
			if tc.listCredits == nil {
				for _, key := range []string{"discount", "discount_bps", "credits_list"} {
					if _, ok := m[key]; ok {
						t.Fatalf("unexpected %s: %#v", key, m)
					}
				}
				return
			}
			if m["discount"] != "brand_banner" || m["discount_bps"] != 1000 || m["credits_list"] != *tc.listCredits {
				t.Fatalf("discount fields: %#v", m)
			}
			wire, _ := json.Marshal(wireEvent(e))
			var back struct{ Metadata map[string]any }
			if json.Unmarshal(wire, &back) != nil || back.Metadata["discount"] != "brand_banner" || back.Metadata["credits_list"] != *tc.listCredits {
				t.Fatal(string(wire))
			}
			r := buildReceipt(e, "42", nil, time.UnixMilli(1))
			if r["credits"] != tc.credits || r["discount"] != "brand_banner" || r["listCredits"] != *tc.listCredits {
				t.Fatalf("receipt: %#v", r)
			}
		})
	}
	// An undiscounted charge's receipt has no discount fields.
	e, _ := Usage{CustomerID: "c", Cost: 0.001234, LLM: llm}.event()
	if r := buildReceipt(e, "42", nil, time.UnixMilli(1)); r["discount"] != nil || r["listCredits"] != nil {
		t.Fatal(r)
	}
}

type bannerHook map[string]string

func (h bannerHook) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) { panic("network forbidden") }
}
func (h bannerHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		key, _ := cmd.Args()[1].(string)
		if value, ok := h[key]; ok && value != "error" {
			cmd.(*redis.StringCmd).SetVal(value)
		} else if ok {
			cmd.SetErr(redis.ErrClosed)
		} else {
			cmd.SetErr(redis.Nil)
		}
		return cmd.Err()
	}
}
func (h bannerHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestBrandBannerEligibleFailsClosed(t *testing.T) {
	cache := redis.NewClient(&redis.Options{Addr: "offline.invalid:1", MaxRetries: -1})
	t.Cleanup(func() { _ = cache.Close() })
	cache.AddHook(bannerHook{
		"twitch:1:brand-banner:verified": `{"since":1,"sceneId":"s","design":"01"}`,
		"twitch:2:brand-banner:verified": "",
		"twitch:3:brand-banner:verified": "error",
	})
	if BrandBannerVerifiedKey("1") != "twitch:1:brand-banner:verified" {
		t.Fatal("key")
	}
	for channel, want := range map[string]bool{"1": true, "2": false, "3": false, "4": false, "": false, "a:b": false} {
		if got := BrandBannerEligible(t.Context(), cache, channel); got != want {
			t.Fatal(channel, got)
		}
	}
	if BrandBannerEligible(t.Context(), nil, "1") || (*Client)(nil).BrandBannerEligible(t.Context(), "1") {
		t.Fatal("nil cache")
	}
}
