package httpapi_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"webee_rentor/internal/payments/payos"
)

const testChecksumKey = "test-checksum-key"

// fakePayOS answers the payOS link API: it creates links echoing the request.
type fakePayOS struct {
	mu    sync.Mutex
	links map[int64]int64 // order code -> amount
}

func (f *fakePayOS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body struct {
		OrderCode int64 `json:"orderCode"`
		Amount    int64 `json:"amount"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	f.links[body.OrderCode] = body.Amount
	_, _ = fmt.Fprintf(w, `{"code":"00","desc":"success","data":{"orderCode":%d,"amount":%d,"paymentLinkId":"pl-%d","status":"PENDING","checkoutUrl":"https://pay.payos.vn/web/pl-%d"}}`,
		body.OrderCode, body.Amount, body.OrderCode, body.OrderCode)
}

func (f *fakePayOS) only(t *testing.T) (int64, int64) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.links) != 1 {
		t.Fatalf("%d links, want 1", len(f.links))
	}
	for code, amount := range f.links {
		return code, amount
	}
	return 0, 0
}

func payOSShop(t *testing.T) (*shop, *fakePayOS) {
	t.Helper()
	fake := &fakePayOS{links: map[int64]int64{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client, err := payos.New(payos.Config{ClientID: "c", APIKey: "k", ChecksumKey: testChecksumKey, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return shopWith(t, options{payos: client}), fake
}

// paidWebhook is the notification payOS sends for a transfer, signed with key.
func paidWebhook(key string, code, amount int64) string {
	fields := map[string]string{
		"accountNumber": "123", "amount": fmt.Sprint(amount), "code": "00", "currency": "VND", "desc": "Thành công",
		"description": "X", "orderCode": fmt.Sprint(code), "paymentLinkId": fmt.Sprintf("pl-%d", code), "reference": "FT1",
		"transactionDateTime": "2026-11-01 10:00:00",
	}
	keys := []string{"accountNumber", "amount", "code", "currency", "desc", "description", "orderCode", "paymentLinkId", "reference", "transactionDateTime"}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + fields[k]
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(strings.Join(parts, "&")))
	return fmt.Sprintf(`{"code":"00","desc":"success","success":true,"data":{"orderCode":%d,"amount":%d,"description":"X","accountNumber":"123","reference":"FT1","transactionDateTime":"2026-11-01 10:00:00","currency":"VND","paymentLinkId":"pl-%d","code":"00","desc":"Thành công"},"signature":"%s"}`,
		code, amount, code, hex.EncodeToString(m.Sum(nil)))
}

type sessionBody struct {
	ID          string `json:"id"`
	BookingID   string `json:"booking_id"`
	Purpose     string `json:"purpose"`
	Status      string `json:"status"`
	CheckoutURL string `json:"checkout_url"`
	Amount      struct {
		Amount int64 `json:"amount"`
	} `json:"amount"`
}

func TestCustomerPaysOnlineAndTheWebhookConfirmsTheMoney(t *testing.T) {
	s, fake := payOSShop(t)
	s.f.Assets(s.c.JacketM, 1)

	info := decode[struct {
		Online   bool     `json:"online_payment_available"`
		Channels []string `json:"payment_channels"`
		Methods  []string `json:"payment_methods"`
	}](t, s.send(nil, "GET", "/store/info", "", http.StatusOK))
	if !info.Online || len(info.Channels) != 1 || info.Channels[0] != "BANK_QR" || len(info.Methods) != 3 {
		t.Fatalf("store info = %+v", info)
	}

	b := s.place(s.customer, "online", "")
	options := decode[struct {
		Options []struct {
			Purpose string `json:"purpose"`
			Amount  struct {
				Amount int64 `json:"amount"`
			} `json:"amount"`
		} `json:"payment_options"`
	}](t, s.send(s.customer, "GET", "/bookings/"+b.ID, "", http.StatusOK))
	if len(options.Options) != 2 || options.Options[1].Purpose != "FULL" || options.Options[1].Amount.Amount <= options.Options[0].Amount.Amount {
		t.Fatalf("options = %+v", options.Options)
	}
	full := options.Options[1].Amount.Amount

	// The client names the purpose, never the amount; an amount is refused.
	s.send(s.customer, "POST", "/bookings/"+b.ID+"/payment-sessions", `{"purpose":"FULL","channel":"BANK_QR","idempotency_key":"k","amount":1}`, http.StatusBadRequest)
	s.send(nil, "POST", "/bookings/"+b.ID+"/payment-sessions", `{"purpose":"FULL","channel":"BANK_QR","idempotency_key":"k"}`, http.StatusUnauthorized)
	s.send(s.staff, "POST", "/bookings/"+b.ID+"/payment-sessions", `{"purpose":"FULL","channel":"BANK_QR","idempotency_key":"k"}`, http.StatusForbidden)
	session := decode[sessionBody](t, s.send(s.customer, "POST", "/bookings/"+b.ID+"/payment-sessions", `{"purpose":"FULL","channel":"BANK_QR","idempotency_key":"k"}`, http.StatusCreated))
	code, amount := fake.only(t)
	if session.Amount.Amount != full || amount != full || session.Status != "PENDING" || !strings.HasPrefix(session.CheckoutURL, "https://pay.payos.vn/") {
		t.Fatalf("session = %+v, link amount %d", session, amount)
	}
	stranger := s.signIn("online-stranger")
	s.send(stranger, "GET", "/payment-sessions/"+session.ID, "", http.StatusNotFound)

	webhook := func(body string, status int) {
		t.Helper()
		w := s.do(call{method: "POST", path: "/api/v1/webhooks/payments/payos", body: body})
		if w.Code != status {
			t.Fatalf("webhook = %d, want %d: %s", w.Code, status, w.Body)
		}
	}
	// Signed with another key, or tampered: refused and nothing recorded.
	webhook(paidWebhook("someone-else", code, full), http.StatusUnauthorized)
	webhook(strings.Replace(paidWebhook(testChecksumKey, code, full), fmt.Sprintf(`"amount":%d`, full), `"amount":1`, 1), http.StatusUnauthorized)
	if got := decode[sessionBody](t, s.send(s.customer, "GET", "/payment-sessions/"+session.ID, "", http.StatusOK)); got.Status != "PENDING" {
		t.Fatalf("after refused webhooks: %s", got.Status)
	}
	// A correctly signed amount other than the link's is kept out of the
	// ledger, without making payOS retry.
	webhook(paidWebhook(testChecksumKey, code, full-1), http.StatusOK)
	if got := decode[sessionBody](t, s.send(s.customer, "GET", "/payment-sessions/"+session.ID, "", http.StatusOK)); got.Status != "PENDING" {
		t.Fatalf("after a wrong amount: %s", got.Status)
	}
	// The payOS registration test (an order we never made) is acknowledged.
	webhook(paidWebhook(testChecksumKey, 123, 3000), http.StatusOK)

	// The real one, twice at once (payOS retries): money counted once.
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			w := s.do(call{method: "POST", path: "/api/v1/webhooks/payments/payos", body: paidWebhook(testChecksumKey, code, full)})
			if w.Code != http.StatusOK {
				t.Errorf("webhook = %d: %s", w.Code, w.Body)
			}
		})
	}
	wg.Wait()
	webhook(paidWebhook(testChecksumKey, code, full), http.StatusOK) // a replay later
	got := decode[sessionBody](t, s.send(s.customer, "GET", "/payment-sessions/"+session.ID, "", http.StatusOK))
	if got.Status != "SUCCEEDED" {
		t.Fatalf("session = %s", got.Status)
	}
	var paid, count int64
	if err := s.f.Pool.QueryRow(context.Background(), `SELECT coalesce(sum(amount), 0), count(*) FROM payments WHERE booking_id = $1 AND status = 'SUCCEEDED'`, b.ID).Scan(&paid, &count); err != nil {
		t.Fatal(err)
	}
	if paid != full || count != 1 {
		t.Fatalf("recorded %d in %d payments, want %d once", paid, count, full)
	}
	// Nothing more to pay online.
	if d := decode[struct {
		Options []any `json:"payment_options"`
	}](t, s.send(s.customer, "GET", "/bookings/"+b.ID, "", http.StatusOK)); len(d.Options) != 0 {
		t.Fatalf("options after paying = %v", d.Options)
	}
}

func TestWebhookIsOffWithoutAGateway(t *testing.T) {
	s := newShop(t)
	w := s.do(call{method: "POST", path: "/api/v1/webhooks/payments/payos", body: paidWebhook(testChecksumKey, 1, 1000)})
	if w.Code != http.StatusConflict {
		t.Fatalf("webhook = %d: %s", w.Code, w.Body)
	}
	info := decode[struct {
		Online bool `json:"online_payment_available"`
	}](t, s.send(nil, "GET", "/store/info", "", http.StatusOK))
	if info.Online {
		t.Fatal("online payment on without a gateway")
	}
}
