package billingemails

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/email"
	"dimacron/internal/shared"
)

type customer struct {
	ID              string  `json:"id"`
	ExternalID      *string `json:"external_id"`
	Email           string  `json:"email"`
	DefaultMethodID *string `json:"default_payment_method_id"`
}

type subscription struct {
	ID          string    `json:"id"`
	Status      string    `json:"status"`
	Currency    string    `json:"currency"`
	ProductID   string    `json:"product_id"`
	Interval    string    `json:"recurring_interval"`
	PeriodStart time.Time `json:"current_period_start"`
	PeriodEnd   time.Time `json:"current_period_end"`
	TrialStart  time.Time `json:"trial_start"`
	TrialEnd    time.Time `json:"trial_end"`
	PastDueAt   time.Time `json:"past_due_at"`
	Canceling   bool      `json:"cancel_at_period_end"`
	Pausing     bool      `json:"pause_at_period_end"`
	Customer    customer  `json:"customer"`
	Pending     *struct {
		ProductID string `json:"product_id"`
	} `json:"pending_update"`
}

// renewing is false for trials (Polar sends its own notice for those), for
// plans that end or pause, and for the Free plan.
func (s subscription) renewing() bool {
	return s.Status == "active" && !s.Canceling && !s.Pausing && s.ProductID != billing.FreeProductID
}

type order struct {
	ID          string       `json:"id"`
	Status      string       `json:"status"`
	Paid        bool         `json:"paid"`
	Reason      string       `json:"billing_reason"`
	Currency    string       `json:"currency"`
	Subtotal    int64        `json:"subtotal_amount"`
	Discount    int64        `json:"discount_amount"`
	Tax         int64        `json:"tax_amount"`
	Due         int64        `json:"due_amount"` // total after the customer's balance
	HasInvoice  bool         `json:"is_invoice_generated"`
	ProductID   string       `json:"product_id"`
	NextTry     time.Time    `json:"next_payment_attempt_at"`
	Customer    customer     `json:"customer"`
	Subscribed  subscription `json:"subscription"`
	ProductInfo struct {
		Name string `json:"name"`
	} `json:"product"`
}

func (o order) charge() email.Charge {
	return email.Charge{Currency: o.Currency, Subtotal: o.Subtotal, Discount: o.Discount, Tax: o.Tax, Total: o.Due}
}

type settings struct {
	emails    map[string]*bool
	graceDays int
}

type list[T any] struct {
	Items      []T `json:"items"`
	Pagination struct {
		MaxPage int `json:"max_page"`
	} `json:"pagination"`
}

type payment struct {
	Status   string `json:"status"`
	Method   string `json:"method"`
	Metadata struct {
		Brand string `json:"brand"`
		Last4 string `json:"last4"`
	} `json:"method_metadata"`
}

type polarAPI struct {
	env    *core.Env
	client *billing.Client
}

func (p polarAPI) get(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return p.client.Get(ctx, path, out)
}

func (p polarAPI) settings(ctx context.Context) (settings, error) {
	var orgs list[struct {
		Emails        map[string]*bool `json:"customer_email_settings"`
		Subscriptions struct {
			Grace *int `json:"benefit_revocation_grace_period"`
		} `json:"subscription_settings"`
	}]
	if err := p.get(ctx, "/v1/organizations/?limit=2", &orgs); err != nil {
		return settings{}, err
	}
	// Guessing here could send a second copy of Polar's own email.
	if len(orgs.Items) != 1 || orgs.Items[0].Subscriptions.Grace == nil {
		return settings{}, errors.New("unexpected Polar organization settings")
	}
	for _, name := range switches {
		if orgs.Items[0].Emails[name] == nil {
			return settings{}, errors.New("Polar email switch " + name + " is missing")
		}
	}
	return settings{orgs.Items[0].Emails, *orgs.Items[0].Subscriptions.Grace}, nil
}

func (p polarAPI) subscriptions(ctx context.Context) ([]subscription, error) {
	var out []subscription
	for page := 1; page <= 50; page++ {
		var l list[subscription]
		if err := p.get(ctx, "/v1/subscriptions/?active=true&limit=100&page="+strconv.Itoa(page), &l); err != nil {
			return nil, err
		}
		out = append(out, l.Items...)
		if page >= l.Pagination.MaxPage {
			return out, nil
		}
	}
	return nil, errors.New("Polar subscription list exceeded its page bound")
}

func (p polarAPI) subscription(ctx context.Context, id string) (s subscription, err error) {
	err = p.get(ctx, "/v1/subscriptions/"+url.PathEscape(id), &s)
	return s, err
}

func (p polarAPI) order(ctx context.Context, id string) (o order, err error) {
	err = p.get(ctx, "/v1/orders/"+url.PathEscape(id), &o)
	return o, err
}

// unpaidOrder is the renewal Polar keeps trying to charge.
func (p polarAPI) unpaidOrder(ctx context.Context, subscriptionID string) (*order, error) {
	var l list[order]
	if err := p.get(ctx, "/v1/orders/?limit=10&sorting=-created_at&subscription_id="+url.QueryEscape(subscriptionID), &l); err != nil {
		return nil, err
	}
	for _, o := range l.Items {
		if o.Status == "pending" && !o.Paid {
			return &o, nil
		}
	}
	return nil, nil
}

// preview is the exact next charge, with discount, tax and balance.
func (p polarAPI) preview(ctx context.Context, s subscription) (email.Charge, error) {
	var c struct {
		Subtotal int64  `json:"subtotal_amount"`
		Discount int64  `json:"discount_amount"`
		Tax      int64  `json:"tax_amount"`
		Due      *int64 `json:"due_amount"`
	}
	err := p.get(ctx, "/v1/subscriptions/"+url.PathEscape(s.ID)+"/charge-preview", &c)
	if err == nil && c.Due == nil {
		err = errors.New("Polar charge preview has no due amount")
	}
	if err != nil {
		return email.Charge{}, err
	}
	return email.Charge{Currency: s.Currency, Subtotal: c.Subtotal, Discount: c.Discount, Tax: c.Tax, Total: *c.Due}, nil
}

// packCredits reads the credits a one-time product grants.
func (p polarAPI) packCredits(ctx context.Context, productID string) (credits int, permanent bool, err error) {
	var product struct {
		Benefits []struct {
			Type       string `json:"type"`
			Properties struct {
				Units    int  `json:"units"`
				Rollover bool `json:"rollover"`
			} `json:"properties"`
		} `json:"benefits"`
	}
	if err = p.get(ctx, "/v1/products/"+url.PathEscape(productID), &product); err != nil {
		return 0, false, err
	}
	for _, b := range product.Benefits {
		if b.Type == "meter_credit" {
			return b.Properties.Units, b.Properties.Rollover, nil
		}
	}
	return 0, false, nil
}

// orderCard and savedCard are extra detail: without them the email leaves the
// card out.
func (p polarAPI) orderCard(ctx context.Context, orderID string) payment {
	var l list[payment]
	if p.get(ctx, "/v1/payments/?limit=10&sorting=-created_at&order_id="+url.QueryEscape(orderID), &l) != nil || len(l.Items) == 0 {
		return payment{}
	}
	for _, x := range l.Items {
		if x.Status == "succeeded" {
			return x
		}
	}
	return l.Items[0]
}

func (p polarAPI) savedCard(ctx context.Context, c customer) payment {
	var l list[struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Metadata struct {
			Brand string `json:"brand"`
			Last4 string `json:"last4"`
		} `json:"method_metadata"`
	}]
	if c.DefaultMethodID == nil || p.get(ctx, "/v1/customers/"+url.PathEscape(c.ID)+"/payment-methods?limit=100", &l) != nil {
		return payment{}
	}
	for _, m := range l.Items {
		if m.ID == *c.DefaultMethodID {
			return payment{Method: m.Type, Metadata: m.Metadata}
		}
	}
	return payment{}
}

const maxInvoice = 5 << 20

var errNoInvoice = errors.New("order has no invoice")

// invoice downloads the PDF. It returns errNoInvoice when Polar cannot make
// one, and nil bytes while Polar is still making it.
func (p polarAPI) invoice(ctx context.Context, o order, asked *bool) ([]byte, error) {
	path := "/v1/orders/" + url.PathEscape(o.ID) + "/invoice"
	var status *billing.HTTPError
	if !o.HasInvoice && !*asked {
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := p.client.Request(reqCtx, http.MethodPost, path, nil, nil)
		cancel()
		conflict := errors.As(err, &status) && status.Status == http.StatusConflict // already made, or being made
		if status != nil && status.Status == http.StatusUnprocessableEntity {
			return nil, errNoInvoice
		}
		*asked = err == nil || conflict
		if !conflict {
			return nil, err
		}
	}
	var link struct {
		URL string `json:"url"`
	}
	if err := p.get(ctx, path, &link); err != nil {
		if errors.As(err, &status) && status.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	// Polar's token must not reach the storage host behind this signed link.
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link.URL, nil)
	if err != nil || req.URL.Scheme != "https" {
		return nil, errors.New("invalid invoice link")
	}
	resp, err := shared.NoRedirectHTTP(p.env.HTTP).Do(req)
	if err != nil {
		return nil, errors.New("invoice download failed")
	}
	defer resp.Body.Close()
	pdf, err := io.ReadAll(io.LimitReader(resp.Body, maxInvoice+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(pdf) > maxInvoice || len(pdf) < 5 || string(pdf[:5]) != "%PDF-" {
		return nil, errors.New("invoice download is not a usable PDF")
	}
	return pdf, nil
}
