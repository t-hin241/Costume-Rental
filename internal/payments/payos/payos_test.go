package payos

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The worked example of the payOS documentation ("Kiểm tra dữ liệu với
// signature"): this key, this data and this signature. The key is the
// documentation's sample, not a real one.
const (
	docKey       = "1a54716c8f0efb2744fb28b6e38b25da7f67a925d98bc1c18bd8faaecadd7675"
	docSignature = "412e915d2871504ed31be63c8f62a149a4410d34c4c42affc9006ef9917eaa03"
	docData      = `{"orderCode":123,"amount":3000,"description":"VQRIO123","accountNumber":"12345678","reference":"TF230204212323","transactionDateTime":"2023-02-04 18:25:00","currency":"VND","paymentLinkId":"124c33293c43417ab7879e14c8d9eb18","code":"00","desc":"Thành công","counterAccountBankId":"","counterAccountBankName":"","counterAccountName":"","counterAccountNumber":"","virtualAccountName":"","virtualAccountNumber":""}`
)

func docClient(t *testing.T) *Client {
	t.Helper()
	c, err := New(Config{ClientID: "id", APIKey: "key", ChecksumKey: docKey})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func webhook(data, signature string) []byte {
	return []byte(`{"code":"00","desc":"success","success":true,"data":` + data + `,"signature":"` + signature + `"}`)
}

func sign(key, s string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(s))
	return hex.EncodeToString(m.Sum(nil))
}

func TestWebhookOfTheDocumentationVerifies(t *testing.T) {
	n, err := docClient(t).ParseWebhook(webhook(docData, docSignature))
	if err != nil {
		t.Fatal(err)
	}
	want := Notification{OrderCode: 123, Amount: 3000, Currency: "VND", LinkID: "124c33293c43417ab7879e14c8d9eb18", Reference: "TF230204212323", Paid: true}
	if n != want {
		t.Fatalf("got %+v, want %+v", n, want)
	}
	// Upper-case hex is the same signature.
	if _, err := docClient(t).ParseWebhook(webhook(docData, strings.ToUpper(docSignature))); err != nil {
		t.Errorf("upper-case signature: %v", err)
	}
}

func TestWebhookWithAWrongOrMissingSignatureIsRefused(t *testing.T) {
	c := docClient(t)
	other, _ := New(Config{ClientID: "id", APIKey: "key", ChecksumKey: "another-key"})
	tampered := strings.Replace(docData, `"amount":3000`, `"amount":300000`, 1)
	for name, body := range map[string][]byte{
		"tampered amount":    webhook(tampered, docSignature),
		"signature of other": webhook(docData, sign("another-key", "x")),
		"missing signature":  []byte(`{"code":"00","success":true,"data":` + docData + `}`),
		"not hex":            webhook(docData, "zz"),
		"empty body":         nil,
		"no data":            []byte(`{"code":"00","success":true,"signature":"` + docSignature + `"}`),
		"not json":           []byte(`code=00`),
	} {
		if _, err := c.ParseWebhook(body); !errors.Is(err, ErrInvalidSignature) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := other.ParseWebhook(webhook(docData, docSignature)); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("checked with another key: %v", err)
	}
}

// Nested values, '=' in a value and amounts that are not integers would make
// the signed string ambiguous; they are refused even when correctly signed.
func TestWebhookWithAmbiguousDataIsRefused(t *testing.T) {
	c := docClient(t)
	for name, data := range map[string]string{
		"nested":            `{"amount":3000,"orderCode":1,"x":{"a":1}}`,
		"array":             `{"amount":3000,"orderCode":1,"x":[1]}`,
		"equals":            `{"amount":3000,"orderCode":1,"x":"a=b"}`,
		"fraction":          `{"amount":30.5,"orderCode":1}`,
		"string order code": `{"amount":3000,"orderCode":"1"}`,
		"too large":         `{"amount":3000,"orderCode":9007199254740992}`,
		"zero amount":       `{"amount":0,"orderCode":1}`,
	} {
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		signed, _ := canonical(m) // signed the way payOS would, where it can be
		if _, err := c.ParseWebhook(webhook(data, sign(docKey, signed))); !errors.Is(err, ErrInvalidSignature) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// null and "" sign the same, and an '&' in a value passes through (it is not a
// separator payOS escapes).
func TestWebhookSignsNullAsEmptyAndKeepsAmpersands(t *testing.T) {
	c := docClient(t)
	data := `{"orderCode":7,"amount":5000,"code":"00","counterAccountName":"CONG TY A&B","virtualAccountName":null,"currency":"VND","paymentLinkId":"l","reference":"r"}`
	signed := "amount=5000&code=00&counterAccountName=CONG TY A&B&currency=VND&orderCode=7&paymentLinkId=l&reference=r&virtualAccountName="
	n, err := c.ParseWebhook(webhook(data, sign(docKey, signed)))
	if err != nil || n.OrderCode != 7 || !n.Paid {
		t.Fatalf("%+v, %v", n, err)
	}
	// A failed transfer verifies but is not paid.
	failed := strings.Replace(data, `"code":"00"`, `"code":"01"`, 1)
	n, err = c.ParseWebhook(webhook(failed, sign(docKey, strings.Replace(signed, "code=00", "code=01", 1))))
	if err != nil || n.Paid {
		t.Fatalf("failed transfer: %+v, %v", n, err)
	}
}

// fakePayOS answers like the payOS API and records what it was sent.
type fakePayOS struct {
	t        *testing.T
	requests []*http.Request
	bodies   []map[string]any
	answer   func(r *http.Request) (int, string)
}

func (f *fakePayOS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("request body: %v", err)
		}
	}
	f.requests = append(f.requests, r)
	f.bodies = append(f.bodies, body)
	status, out := f.answer(r)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, out)
}

func fakeClient(t *testing.T, answer func(r *http.Request) (int, string)) (*Client, *fakePayOS) {
	t.Helper()
	f := &fakePayOS{t: t, answer: answer}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := New(Config{ClientID: "client-1", APIKey: "api-1", ChecksumKey: docKey, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, f
}

func TestCreateLinkSignsTheRequestAndReadsTheCheckoutURL(t *testing.T) {
	c, f := fakeClient(t, func(*http.Request) (int, string) {
		return 200, `{"code":"00","desc":"success","data":{"orderCode":100001,"amount":350000,"paymentLinkId":"pl-1","status":"PENDING","checkoutUrl":"https://pay.payos.vn/web/pl-1"},"signature":"x"}`
	})
	expires := time.Date(2026, 12, 9, 10, 15, 0, 0, time.UTC)
	link, err := c.CreateLink(context.Background(), LinkRequest{
		OrderCode: 100001, Amount: 350000, Description: "A1B2C3D4", ReturnURL: "https://shop.test/payment/return?session=p1",
		CancelURL: "https://shop.test/payment/return?session=p1", ExpiresAt: expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	if link != (Link{CheckoutURL: "https://pay.payos.vn/web/pl-1", LinkID: "pl-1"}) {
		t.Fatalf("link = %+v", link)
	}
	r, body := f.requests[0], f.bodies[0]
	if r.Method != http.MethodPost || r.URL.Path != "/v2/payment-requests" || r.Header.Get("x-client-id") != "client-1" || r.Header.Get("x-api-key") != "api-1" {
		t.Fatalf("request %s %s %v", r.Method, r.URL.Path, r.Header)
	}
	want := sign(docKey, "amount=350000&cancelUrl=https://shop.test/payment/return?session=p1&description=A1B2C3D4&orderCode=100001&returnUrl=https://shop.test/payment/return?session=p1")
	if body["signature"] != want {
		t.Errorf("signature %v, want %s", body["signature"], want)
	}
	if body["expiredAt"] != float64(expires.Unix()) || body["amount"] != float64(350000) {
		t.Errorf("body = %v", body)
	}
}

func TestCreateLinkRefusalsAndSurprisesAreErrors(t *testing.T) {
	req := LinkRequest{OrderCode: 5, Amount: 1000, Description: "X", ReturnURL: "https://s/r", CancelURL: "https://s/r", ExpiresAt: time.Now()}
	for name, answer := range map[string]struct {
		status int
		body   string
	}{
		"refused":        {200, `{"code":"231","desc":"Đơn thanh toán đã tồn tại"}`},
		"unauthorised":   {401, `{"code":"401","desc":"unauthorized"}`},
		"other amount":   {200, `{"code":"00","data":{"orderCode":5,"amount":999,"paymentLinkId":"p","checkoutUrl":"https://pay.payos.vn/web/p"}}`},
		"plain checkout": {200, `{"code":"00","data":{"orderCode":5,"amount":1000,"paymentLinkId":"p","checkoutUrl":"http://pay.payos.vn/web/p"}}`},
		"not json":       {502, `<html>bad gateway</html>`},
	} {
		c, _ := fakeClient(t, func(*http.Request) (int, string) { return answer.status, answer.body })
		if _, err := c.CreateLink(context.Background(), req); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	c, f := fakeClient(t, func(*http.Request) (int, string) { return 200, `{}` })
	for name, r := range map[string]LinkRequest{
		"zero amount":      {OrderCode: 5, Description: "X"},
		"unsafe order":     {OrderCode: 1 << 53, Amount: 1, Description: "X"},
		"ampersand note":   {OrderCode: 5, Amount: 1, Description: "A&B"},
		"no description":   {OrderCode: 5, Amount: 1},
		"negative order":   {OrderCode: -1, Amount: 1, Description: "X"},
		"equals sign note": {OrderCode: 5, Amount: 1, Description: "a=b"},
	} {
		if _, err := c.CreateLink(context.Background(), r); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if len(f.requests) != 0 {
		t.Errorf("invalid requests reached payOS: %d", len(f.requests))
	}
}

func TestLinkStatusAndCancel(t *testing.T) {
	c, f := fakeClient(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodGet {
			return 200, `{"code":"00","data":{"id":"pl-1","orderCode":42,"amount":15000,"amountPaid":15000,"amountRemaining":0,"status":"PAID","transactions":[]}}`
		}
		return 200, `{"code":"00","data":{"id":"pl-1","orderCode":42,"status":"CANCELLED"}}`
	})
	st, err := c.LinkStatus(context.Background(), 42)
	if err != nil || st != (LinkState{LinkID: "pl-1", Status: StatusPaid, Amount: 15000, AmountPaid: 15000}) {
		t.Fatalf("%+v, %v", st, err)
	}
	if _, err := c.LinkStatus(context.Background(), 43); err == nil {
		t.Error("a link for another order code was accepted")
	}
	if err := c.CancelLink(context.Background(), 42, "payment time is over"); err != nil {
		t.Fatal(err)
	}
	last := f.requests[len(f.requests)-1]
	if last.URL.Path != "/v2/payment-requests/42/cancel" || f.bodies[len(f.bodies)-1]["cancellationReason"] != "payment time is over" {
		t.Errorf("cancel %s %v", last.URL.Path, f.bodies[len(f.bodies)-1])
	}
}

func TestNewNeedsEveryCredential(t *testing.T) {
	for _, cfg := range []Config{
		{APIKey: "k", ChecksumKey: "c"}, {ClientID: "i", ChecksumKey: "c"}, {ClientID: "i", APIKey: "k"},
		{ClientID: "i", APIKey: "k", ChecksumKey: "c", BaseURL: "ftp://x"},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%+v accepted", cfg)
		}
	}
}
