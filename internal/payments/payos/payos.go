// Package payos is the adapter for the payOS hosted checkout (VietQR bank
// transfer, decision D57): create, read and cancel payment links, and verify
// webhooks. payOS has no refund API, so refunds of online payments stay
// manual bank transfers (D32).
//
// Requests are signed and webhooks verified with HMAC-SHA256 under the
// channel's checksum key, as the payOS documentation describes. Card data
// never passes through this system.
package payos

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Provider is the name stored on payments and sessions.
const Provider = "payos"

// DefaultBaseURL is the payOS merchant API.
const DefaultBaseURL = "https://api-merchant.payos.vn"

// maxSafeInteger bounds order codes and amounts (payOS and its SDKs treat them
// as JavaScript-safe integers).
const maxSafeInteger = 1<<53 - 1

// Config holds the channel credentials; they come from the environment.
type Config struct {
	ClientID    string
	APIKey      string
	ChecksumKey string
	// BaseURL replaces DefaultBaseURL, for tests.
	BaseURL string
	// HTTPClient replaces the default client (10 s timeout), for tests.
	HTTPClient *http.Client
}

// Client calls the payOS API.
type Client struct {
	cfg  Config
	base *url.URL
	http *http.Client
}

// New checks the configuration. Every credential is required.
func New(cfg Config) (*Client, error) {
	if cfg.ClientID == "" || cfg.APIKey == "" || cfg.ChecksumKey == "" {
		return nil, errors.New("payos: client id, api key and checksum key are required")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	base, err := url.Parse(cfg.BaseURL)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return nil, errors.New("payos: invalid base URL")
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{cfg: cfg, base: base, http: hc}, nil
}

// Provider names this gateway.
func (c *Client) Provider() string { return Provider }

// LinkRequest asks for a payment link. Amount is in đồng, worked out by the
// backend; Description is what the customer's bank transfer will carry.
type LinkRequest struct {
	OrderCode   int64
	Amount      int64
	Description string
	ReturnURL   string
	CancelURL   string
	ExpiresAt   time.Time
}

// Link is a created payment link.
type Link struct {
	CheckoutURL string
	LinkID      string
}

// Link statuses reported by payOS.
const (
	StatusPending    = "PENDING"
	StatusProcessing = "PROCESSING"
	StatusPaid       = "PAID"
	StatusUnderpaid  = "UNDERPAID"
	StatusCancelled  = "CANCELLED"
	StatusExpired    = "EXPIRED"
	StatusFailed     = "FAILED"
)

// LinkState is what payOS reports about a link.
type LinkState struct {
	LinkID     string
	Status     string
	Amount     int64
	AmountPaid int64
}

// APIError is a refusal from payOS: a non-"00" code or a non-2xx status.
type APIError struct {
	HTTPStatus int
	Code       string
	Desc       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("payos: status %d code %q: %s", e.HTTPStatus, e.Code, e.Desc)
}

// CreateLink creates a payment link. A failure leaves no link to pay: the
// caller gives up the payment.
func (c *Client) CreateLink(ctx context.Context, r LinkRequest) (Link, error) {
	if r.OrderCode <= 0 || r.OrderCode > maxSafeInteger || r.Amount <= 0 || r.Amount > maxSafeInteger {
		return Link{}, errors.New("payos: order code and amount must be positive safe integers")
	}
	if r.Description == "" || strings.ContainsAny(r.Description, "&=") {
		return Link{}, errors.New("payos: invalid description")
	}
	body := map[string]any{
		"orderCode": r.OrderCode, "amount": r.Amount, "description": r.Description,
		"returnUrl": r.ReturnURL, "cancelUrl": r.CancelURL, "expiredAt": r.ExpiresAt.Unix(),
		"signature": c.signLink(r),
	}
	var out struct {
		CheckoutURL   string `json:"checkoutUrl"`
		PaymentLinkID string `json:"paymentLinkId"`
		Amount        int64  `json:"amount"`
		OrderCode     int64  `json:"orderCode"`
	}
	if err := c.call(ctx, http.MethodPost, "/v2/payment-requests", body, &out); err != nil {
		return Link{}, err
	}
	if out.OrderCode != r.OrderCode || out.Amount != r.Amount || out.PaymentLinkID == "" {
		return Link{}, errors.New("payos: the created link does not match the request")
	}
	u, err := url.Parse(out.CheckoutURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return Link{}, errors.New("payos: the created link has no https checkout URL")
	}
	return Link{CheckoutURL: out.CheckoutURL, LinkID: out.PaymentLinkID}, nil
}

// signLink signs the five fields payOS checks, sorted by name.
func (c *Client) signLink(r LinkRequest) string {
	s := "amount=" + strconv.FormatInt(r.Amount, 10) + "&cancelUrl=" + r.CancelURL + "&description=" + r.Description +
		"&orderCode=" + strconv.FormatInt(r.OrderCode, 10) + "&returnUrl=" + r.ReturnURL
	return c.mac(s)
}

func (c *Client) mac(s string) string {
	m := hmac.New(sha256.New, []byte(c.cfg.ChecksumKey))
	m.Write([]byte(s))
	return hex.EncodeToString(m.Sum(nil))
}

// LinkStatus reads a link by its order code.
func (c *Client) LinkStatus(ctx context.Context, orderCode int64) (LinkState, error) {
	var out struct {
		ID         string `json:"id"`
		OrderCode  int64  `json:"orderCode"`
		Amount     int64  `json:"amount"`
		AmountPaid int64  `json:"amountPaid"`
		Status     string `json:"status"`
	}
	if err := c.call(ctx, http.MethodGet, "/v2/payment-requests/"+strconv.FormatInt(orderCode, 10), nil, &out); err != nil {
		return LinkState{}, err
	}
	if out.OrderCode != orderCode || out.Status == "" {
		return LinkState{}, errors.New("payos: the link read does not match the order code")
	}
	return LinkState{LinkID: out.ID, Status: out.Status, Amount: out.Amount, AmountPaid: out.AmountPaid}, nil
}

// CancelLink cancels a link that is still waiting, so it can no longer be paid.
func (c *Client) CancelLink(ctx context.Context, orderCode int64, reason string) error {
	return c.call(ctx, http.MethodPost, "/v2/payment-requests/"+strconv.FormatInt(orderCode, 10)+"/cancel",
		map[string]any{"cancellationReason": reason}, nil)
}

// call sends one request and decodes the data of a "00" answer. It does not
// retry: the callers either give the payment up or try again on the next
// reconciliation pass.
func (c *Client) call(ctx context.Context, method, path string, body any, data any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("payos: encode request: %w", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.JoinPath(path).String(), reader)
	if err != nil {
		return fmt.Errorf("payos: %w", err)
	}
	req.Header.Set("x-client-id", c.cfg.ClientID)
	req.Header.Set("x-api-key", c.cfg.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("payos %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("payos %s %s: read answer: %w", method, path, err)
	}
	var envelope struct {
		Code string          `json:"code"`
		Desc string          `json:"desc"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return &APIError{HTTPStatus: res.StatusCode, Code: "", Desc: "unreadable answer"}
	}
	if res.StatusCode/100 != 2 || envelope.Code != "00" {
		return &APIError{HTTPStatus: res.StatusCode, Code: envelope.Code, Desc: envelope.Desc}
	}
	if data != nil {
		if err := json.Unmarshal(envelope.Data, data); err != nil {
			return fmt.Errorf("payos %s %s: decode data: %w", method, path, err)
		}
	}
	return nil
}

// Notification is a verified webhook: a transfer into a payment link.
type Notification struct {
	OrderCode int64
	Amount    int64
	Currency  string
	LinkID    string
	// Reference is the bank's transaction reference.
	Reference string
	// Paid is true when payOS reports the transfer succeeded.
	Paid bool
}

// ErrInvalidSignature means the webhook was not signed with our checksum key,
// or its data cannot be checked.
var ErrInvalidSignature = errors.New("payos: invalid webhook signature")

// ParseWebhook verifies a webhook body and returns what it reports. The
// signature covers the data object only: its fields sorted by name, joined as
// key=value with "&", null as an empty value. payOS sends no timestamp, so
// replays are absorbed by the ledger's per-event deduplication instead.
func (c *Client) ParseWebhook(body []byte) (Notification, error) {
	var envelope struct {
		Code      string          `json:"code"`
		Success   bool            `json:"success"`
		Data      json.RawMessage `json:"data"`
		Signature string          `json:"signature"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Data) == 0 || envelope.Signature == "" {
		return Notification{}, ErrInvalidSignature
	}
	dec := json.NewDecoder(bytes.NewReader(envelope.Data))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil || data == nil {
		return Notification{}, ErrInvalidSignature
	}
	signed, err := canonical(data)
	if err != nil {
		return Notification{}, err
	}
	want, err := hex.DecodeString(c.mac(signed))
	if err != nil {
		return Notification{}, ErrInvalidSignature
	}
	got, err := hex.DecodeString(strings.ToLower(envelope.Signature))
	if err != nil || !hmac.Equal(got, want) {
		return Notification{}, ErrInvalidSignature
	}

	orderCode, okOrder := safeInt(data["orderCode"])
	amount, okAmount := safeInt(data["amount"])
	if !okOrder || !okAmount || orderCode <= 0 || amount <= 0 {
		return Notification{}, fmt.Errorf("%w: order code and amount must be positive integers", ErrInvalidSignature)
	}
	str := func(k string) string { s, _ := data[k].(string); return s }
	return Notification{
		OrderCode: orderCode, Amount: amount, Currency: str("currency"), LinkID: str("paymentLinkId"), Reference: str("reference"),
		Paid: envelope.Code == "00" && envelope.Success && str("code") == "00",
	}, nil
}

// canonical builds the string payOS signs from a webhook's data. Nested values
// and values holding "=" are refused, as the official SDK does: they would make
// the string ambiguous.
func canonical(data map[string]any) (string, error) {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		var v string
		switch x := data[k].(type) {
		case nil:
		case string:
			if x != "null" && x != "undefined" {
				v = x
			}
		case json.Number:
			v = x.String()
		case bool:
			v = strconv.FormatBool(x)
		default:
			return "", fmt.Errorf("%w: field %s is not a plain value", ErrInvalidSignature, k)
		}
		if strings.Contains(k, "=") || strings.Contains(v, "=") {
			return "", fmt.Errorf("%w: field %s holds '='", ErrInvalidSignature, k)
		}
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, "&"), nil
}

func safeInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || i < -maxSafeInteger || i > maxSafeInteger {
		return 0, false
	}
	return i, true
}
