package server

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopay-merchant-go/internal/gobiz"
	"gopay-merchant-go/internal/store"
	"gopay-merchant-go/internal/types"
)

func writeInquiryDummyData(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	orders := `[]`
	mutations := `[
		{"transaction_id":"01a1867d-b620-7000-838c-b6c85363a165","amount":12876,"transacted_at":"2026-10-29T10:05:00Z","source":"mock-gobiz-lokal","status":"settlement","payment_type":"QRIS"},
		{"transaction_id":"TX-MDR-LAIN","amount":12876,"transacted_at":"2026-10-29T10:06:00Z","source":"mock-gobiz-lokal"}
	]`
	if err := os.WriteFile(filepath.Join(dir, "orders.dummy.json"), []byte(orders), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mutations.dummy.json"), []byte(mutations), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInquirySinkronMockDanValidasi(t *testing.T) {
	// Token kosong di server -> 500 konfigurasi-tidak-valid.
	cfgEmpty := testConfig(t, writeInquiryDummyData(t))
	cfgEmpty.PollerInternalToken = ""
	srvEmpty := NewServer(cfgEmpty, store.NewMemoryStore())
	status, _ := doRequest(t, srvEmpty, http.MethodPost, "/inquiry", []byte(`{}`), map[string]string{"Content-Type": "application/json"})
	if status != 500 {
		t.Fatalf("inquiry token server kosong = %d, mau 500", status)
	}

	srv := NewServer(testConfig(t, writeInquiryDummyData(t)), store.NewMemoryStore())
	validBody := []byte(`{
		"order_id":"2tbTdtnnSv1d4ctV1pm4K",
		"total_snapshot":12876,
		"price":12000,
		"fee":0,
		"mdr":876,
		"created_at":"2026-10-29T10:00:00Z",
		"expiry_at":"2026-10-29T11:00:00Z",
		"grace_end_at":"2026-10-29T11:15:00Z",
		"status":"PENDING"
	}`)

	// Tanpa token / token salah -> 401.
	status, _ = doRequest(t, srv, http.MethodPost, "/inquiry", validBody, map[string]string{"Content-Type": "application/json"})
	if status != 401 {
		t.Fatalf("inquiry tanpa token = %d, mau 401", status)
	}
	status, _ = doRequest(t, srv, http.MethodPost, "/inquiry", validBody, map[string]string{"Content-Type": "application/json", "Authorization": "Bearer SALAH"})
	if status != 401 {
		t.Fatalf("inquiry token salah = %d, mau 401", status)
	}

	authHdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-INTERNAL-TEST"}

	// DIPERBARUI (kontrak docs/contracts/payment-notification.md A3):
	// nominal diperlakukan opaque; wajib hanya order_id, total_snapshot,
	// status PENDING, dan timestamp. price/fee/mdr opsional dan tidak
	// divalidasi rentang 199..1999 atau rumus turunan.
	badPayloads := []string{
		`{"order_id":"","total_snapshot":12876,"created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`,
		`{"order_id":"ORD-NOTOTAL","created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`,
		`{"order_id":"ORD-NEGTOTAL","total_snapshot":-1,"created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`,
		`{"order_id":"ORD-NEGMDR","total_snapshot":12876,"mdr":-5,"created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`,
		`{"order_id":"ORD-PAID","total_snapshot":12876,"created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PAID"}`,
		`{"order_id":"ORD-BADTIME","total_snapshot":12876,"created_at":"bukan-waktu","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`,
	}
	for i, p := range badPayloads {
		status, body := doRequest(t, srv, http.MethodPost, "/inquiry", []byte(p), authHdr)
		if status != 400 {
			t.Fatalf("kasus invalid %d = %d %s, mau 400", i, status, body)
		}
	}

	// Opaque match: tanpa price/fee/mdr maupun dengan mdr di luar 199..1999 tetap lolos.
	opaqueBody := []byte(`{
		"order_id":"ORD-OPAQUE-99",
		"total_snapshot":12876,
		"mdr":99,
		"created_at":"2026-10-29T10:00:00Z",
		"expiry_at":"2026-10-29T11:00:00Z",
		"grace_end_at":"2026-10-29T11:15:00Z",
		"status":"PENDING"
	}`)
	status, bodyOpaque := doRequest(t, srv, http.MethodPost, "/inquiry", opaqueBody, authHdr)
	if status != 200 || !strings.Contains(string(bodyOpaque), `"matched":true`) {
		t.Fatalf("inquiry opaque = %d %s, mau 200 matched true", status, bodyOpaque)
	}

	// Match sukses memakai angka contoh PRD §5.
	status, body := doRequest(t, srv, http.MethodPost, "/inquiry", validBody, authHdr)
	if status != 200 {
		t.Fatalf("inquiry match = %d %s, mau 200", status, body)
	}
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp["matched"] != true || resp["transaction_id"] != "01a1867d-b620-7000-838c-b6c85363a165" || resp["amount"] != float64(12876) || resp["reason"] != "nominal-persis" || resp["checked_at"] == "" {
		t.Fatalf("inquiry match body = %+v", resp)
	}

	// Inquiry ulang order yang sama tetap idempotent (matched true).
	status, body2 := doRequest(t, srv, http.MethodPost, "/inquiry", validBody, authHdr)
	if status != 200 || !strings.Contains(string(body2), `"matched":true`) {
		t.Fatalf("inquiry ulang = %d %s, mau 200 matched true", status, body2)
	}

	// Order lain dengan total beda -> 200 matched false + reason.
	noMatchBody := []byte(`{
		"order_id":"ORD-BELUM-BAYAR",
		"total_snapshot":15876,
		"price":15000,
		"fee":0,
		"mdr":876,
		"created_at":"2099-01-01T10:00:00Z",
		"expiry_at":"2099-01-01T11:00:00Z",
		"grace_end_at":"2099-01-01T11:15:00Z",
		"status":"PENDING"
	}`)
	status, body3 := doRequest(t, srv, http.MethodPost, "/inquiry", noMatchBody, authHdr)
	if status != 200 {
		t.Fatalf("inquiry no match = %d %s, mau 200", status, body3)
	}
	var noMatch map[string]any
	_ = json.Unmarshal(body3, &noMatch)
	if noMatch["matched"] != false || noMatch["transaction_id"] != nil || noMatch["reason"] == "" {
		t.Fatalf("inquiry no match body = %+v", noMatch)
	}
}

func TestInquiryExpiredDalamMasaTenggang(t *testing.T) {
	srv := NewServer(testConfig(t, writeInquiryDummyData(t)), store.NewMemoryStore())
	authHdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-INTERNAL-TEST"}

	// Order EXPIRED dengan mutasi 10:05:00Z masih dalam masa tenggang (09:00..10:15) -> match.
	inGraceBody := []byte(`{
		"order_id":"ORD-EXP-IN-GRACE",
		"total_snapshot":12876,
		"created_at":"2026-10-29T09:00:00Z",
		"expiry_at":"2026-10-29T10:00:00Z",
		"grace_end_at":"2026-10-29T10:15:00Z",
		"status":"EXPIRED"
	}`)
	status, body := doRequest(t, srv, http.MethodPost, "/inquiry", inGraceBody, authHdr)
	if status != 200 {
		t.Fatalf("inquiry EXPIRED in grace = %d %s, mau 200", status, body)
	}
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp["matched"] != true || resp["transaction_id"] != "01a1867d-b620-7000-838c-b6c85363a165" || resp["amount"] != float64(12876) {
		t.Fatalf("inquiry EXPIRED in grace body = %+v", resp)
	}

	// Order EXPIRED dengan mutasi 10:05:00Z di luar masa tenggang (09:00..09:15) -> tidak match.
	outGraceBody := []byte(`{
		"order_id":"ORD-EXP-OUT-GRACE",
		"total_snapshot":12876,
		"created_at":"2026-10-29T09:00:00Z",
		"expiry_at":"2026-10-29T09:05:00Z",
		"grace_end_at":"2026-10-29T09:15:00Z",
		"status":"EXPIRED"
	}`)
	status, body = doRequest(t, srv, http.MethodPost, "/inquiry", outGraceBody, authHdr)
	if status != 200 {
		t.Fatalf("inquiry EXPIRED out grace = %d %s, mau 200", status, body)
	}
	var outResp map[string]any
	if err := json.Unmarshal(body, &outResp); err != nil {
		t.Fatal(err)
	}
	if outResp["matched"] != false || outResp["reason"] != string(types.ReasonOutOfWindow) {
		t.Fatalf("inquiry EXPIRED out grace body = %+v, mau matched=false reason=%s", outResp, types.ReasonOutOfWindow)
	}
	status, statusBody := doRequest(t, srv, http.MethodGet, "/status?order_id=ORD-EXP-OUT-GRACE", nil, map[string]string{"Authorization": "Bearer TOKEN-INTERNAL-TEST"})
	if status != 200 || !strings.Contains(string(statusBody), `"status":"EXPIRED"`) {
		t.Fatalf("GET /status ORD-EXP-OUT-GRACE = %d %s, mau 200 status EXPIRED", status, statusBody)
	}

	// Status selain PENDING/EXPIRED tetap ditolak 400.
	paidBody := []byte(`{
		"order_id":"ORD-PAID-BAD",
		"total_snapshot":12876,
		"created_at":"2026-10-29T09:00:00Z",
		"expiry_at":"2026-10-29T10:00:00Z",
		"grace_end_at":"2026-10-29T10:15:00Z",
		"status":"PAID"
	}`)
	status, body = doRequest(t, srv, http.MethodPost, "/inquiry", paidBody, authHdr)
	if status != 400 {
		t.Fatalf("inquiry status PAID = %d %s, mau 400", status, body)
	}
}

func TestInquiryGobizModeDanTanpaFallback(t *testing.T) {
	// Tanpa sesi GoBiz valid -> 500 sumber-gobiz-error, TIDAK jatuh ke mock.
	cfgNoSess := testConfig(t, writeInquiryDummyData(t))
	cfgNoSess.Source = "gobiz"
	srvNoSess := NewServer(cfgNoSess, store.NewMemoryStore())
	validBody := []byte(`{
		"order_id":"2tbTdtnnSv1d4ctV1pm4K",
		"total_snapshot":12876,
		"price":12000,
		"fee":0,
		"mdr":876,
		"created_at":"2026-10-29T10:00:00Z",
		"expiry_at":"2026-10-29T11:00:00Z",
		"grace_end_at":"2026-10-29T11:15:00Z",
		"status":"PENDING"
	}`)
	authHdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-INTERNAL-TEST"}
	status, body := doRequest(t, srvNoSess, http.MethodPost, "/inquiry", validBody, authHdr)
	if status != 500 || !strings.Contains(string(body), "sumber-gobiz-error") {
		t.Fatalf("inquiry gobiz tanpa sesi = %d %s, mau 500 sumber-gobiz-error", status, body)
	}

	// Mode gobiz dengan sesi terenkripsi + mock GoBiz (nominal minor 1287600 -> 12876).
	mockGobiz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"transaction_id":"01a1867d-b620-7000-838c-b6c85363a165","amount":1287600,"transacted_at":"2026-10-29T10:05:00Z"}]}`))
	}))
	defer mockGobiz.Close()

	sesiPath := filepath.Join(t.TempDir(), ".gobiz-session.json")
	if err := gobiz.SaveSessionWithKey(sesiPath, &gobiz.Session{
		AccessToken: "ACCESS-SECRET-TOKEN", RefreshToken: "REFRESH-SECRET-TOKEN",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-TEST",
	}, testSessionKeyBytes); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t, writeInquiryDummyData(t))
	cfg.Source = "gobiz"
	cfg.Gobiz.BaseURL = mockGobiz.URL
	cfg.Gobiz.SessionFile = sesiPath
	cfg.Gobiz.EnforceAllowlist = true
	srv := NewServer(cfg, store.NewMemoryStore())

	status, body = doRequest(t, srv, http.MethodPost, "/inquiry", validBody, authHdr)
	if status != 200 || !strings.Contains(string(body), `"matched":true`) || !strings.Contains(string(body), `"amount":12876`) {
		t.Fatalf("inquiry gobiz live mock = %d %s, mau 200 matched true amount 12876", status, body)
	}
}

func TestCheckStatus(t *testing.T) {
	srv := NewServer(testConfig(t, writeInquiryDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	seedViewer(t, srv)
	viewerCookie := loginCookie(t, srv, "viewer1", "password123")
	tokenHdr := map[string]string{"Authorization": "Bearer TOKEN-INTERNAL-TEST"}

	// Tanpa token dan tanpa sesi -> 401.
	status, _ := doRequest(t, srv, http.MethodGet, "/status?order_id=ORD-1", nil, nil)
	if status != 401 {
		t.Fatalf("status tanpa auth = %d, mau 401", status)
	}
	// Token salah -> 401.
	status, _ = doRequest(t, srv, http.MethodGet, "/status?order_id=ORD-1", nil, map[string]string{"Authorization": "Bearer SALAH"})
	if status != 401 {
		t.Fatalf("status token salah = %d, mau 401", status)
	}
	// order_id kosong -> 400.
	status, _ = doRequest(t, srv, http.MethodGet, "/status", nil, tokenHdr)
	if status != 400 {
		t.Fatalf("status tanpa order_id = %d, mau 400", status)
	}
	// Order tidak dikenal -> 404.
	status, _ = doRequest(t, srv, http.MethodGet, "/status?order_id=TIDAK-ADA", nil, tokenHdr)
	if status != 404 {
		t.Fatalf("status order tidak dikenal = %d, mau 404", status)
	}

	// Inquiry match -> status menjadi MATCHED (bisa dibaca pakai token mesin maupun sesi viewer).
	inquiryBody := []byte(`{
		"order_id":"2tbTdtnnSv1d4ctV1pm4K",
		"total_snapshot":12876,
		"price":12000,
		"fee":0,
		"mdr":876,
		"created_at":"2026-10-29T10:00:00Z",
		"expiry_at":"2026-10-29T11:00:00Z",
		"grace_end_at":"2026-10-29T11:15:00Z",
		"status":"PENDING"
	}`)
	status, _ = doRequest(t, srv, http.MethodPost, "/inquiry", inquiryBody, map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-INTERNAL-TEST"})
	if status != 200 {
		t.Fatalf("inquiry = %d, mau 200", status)
	}
	status, body := doRequest(t, srv, http.MethodGet, "/status?order_id=2tbTdtnnSv1d4ctV1pm4K", nil, tokenHdr)
	if status != 200 || !strings.Contains(string(body), `"status":"MATCHED"`) {
		t.Fatalf("status MATCHED via token = %d %s", status, body)
	}
	status, body = doRequest(t, srv, http.MethodGet, "/status?order_id=2tbTdtnnSv1d4ctV1pm4K&transaction_id=01a1867d-b620-7000-838c-b6c85363a165", nil, map[string]string{"Cookie": viewerCookie})
	if status != 200 || !strings.Contains(string(body), `"status":"MATCHED"`) {
		t.Fatalf("status MATCHED via viewer session = %d %s", status, body)
	}
	// Filter transaction_id salah -> 404.
	status, _ = doRequest(t, srv, http.MethodGet, "/status?order_id=2tbTdtnnSv1d4ctV1pm4K&transaction_id=LAIN", nil, tokenHdr)
	if status != 404 {
		t.Fatalf("status filter tx salah = %d, mau 404", status)
	}

	// Status PENDING -> EXPIRED bila grace_end_at sudah lewat.
	srv.RecordOrderStatus(OrderStatusRecord{
		OrderID:    "ORD-EXP",
		Status:     OrderStatusPending,
		GraceEndAt: "2020-01-01T00:00:00Z",
		UpdatedAt:  "2020-01-01T00:00:00Z",
	})
	status, body = doRequest(t, srv, http.MethodGet, "/status?order_id=ORD-EXP", nil, tokenHdr)
	if status != 200 || !strings.Contains(string(body), `"status":"EXPIRED"`) {
		t.Fatalf("status EXPIRED = %d %s", status, body)
	}

	// Status SETTLED & REJECTED terbaca apa adanya dan SETTLED tidak turun ke PENDING.
	srv.RecordOrderStatus(OrderStatusRecord{OrderID: "ORD-SETTLED", Status: OrderStatusSettled, TransactionID: types.StrPtr("TX-S"), UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	srv.RecordOrderStatus(OrderStatusRecord{OrderID: "ORD-SETTLED", Status: OrderStatusPending, UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	status, body = doRequest(t, srv, http.MethodGet, "/status?order_id=ORD-SETTLED", nil, tokenHdr)
	if status != 200 || !strings.Contains(string(body), `"status":"SETTLED"`) {
		t.Fatalf("status SETTLED = %d %s", status, body)
	}
	srv.RecordOrderStatus(OrderStatusRecord{OrderID: "ORD-REJ", Status: OrderStatusRejected, UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	status, body = doRequest(t, srv, http.MethodGet, "/status?order_id=ORD-REJ", nil, tokenHdr)
	if status != 200 || !strings.Contains(string(body), `"status":"REJECTED"`) {
		t.Fatalf("status REJECTED = %d %s", status, body)
	}
}

func TestAllowlistFailClosedStartupServer(t *testing.T) {
	cfg := testConfig(t, writeInquiryDummyData(t))
	cfg.Gobiz.TransactionsPath = "/di-luar-allowlist"
	if _, _, err := NewServerFromConfig(cfg); err == nil {
		t.Fatal("NewServerFromConfig harus menolak start bila path GoBiz di luar allowlist")
	}
}

func TestRotasiTokenMesinDanPasswordHTTP(t *testing.T) {
	// 1. Rotasi POLLER_INTERNAL_TOKEN: token lama ditolak 401, token baru diterima 200.
	cfg1 := testConfig(t, writeInquiryDummyData(t))
	cfg1.PollerInternalToken = "TOKEN-LAMA"
	srv1 := NewServer(cfg1, store.NewMemoryStore())
	if status, _ := doRequest(t, srv1, http.MethodGet, "/status?order_id=X", nil, map[string]string{"Authorization": "Bearer TOKEN-LAMA"}); status != 404 {
		t.Fatalf("sebelum rotasi dengan TOKEN-LAMA = %d, mau 404 (lolos auth)", status)
	}

	cfg2 := testConfig(t, writeInquiryDummyData(t))
	cfg2.PollerInternalToken = "TOKEN-BARU"
	srv2 := NewServer(cfg2, store.NewMemoryStore())
	if status, _ := doRequest(t, srv2, http.MethodGet, "/status?order_id=X", nil, map[string]string{"Authorization": "Bearer TOKEN-LAMA"}); status != 401 {
		t.Fatalf("setelah rotasi dengan TOKEN-LAMA = %d, mau 401", status)
	}
	if status, _ := doRequest(t, srv2, http.MethodPost, "/inquiry", []byte(`{"order_id":"O1","total_snapshot":12876,"created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`), map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-LAMA"}); status != 401 {
		t.Fatalf("inquiry TOKEN-LAMA setelah rotasi = %d, mau 401", status)
	}
	if status, _ := doRequest(t, srv2, http.MethodPost, "/inquiry", []byte(`{"order_id":"O1","total_snapshot":12876,"created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`), map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-BARU"}); status != 200 {
		t.Fatalf("inquiry TOKEN-BARU setelah rotasi = %d, mau 200", status)
	}

	// 2. Rotasi NOTIFY_PUSH_TOKEN: token lama ditolak 401, token baru 200.
	cfg2.NotifyPushToken = "PUSH-BARU"
	srv3 := NewServer(cfg2, store.NewMemoryStore())
	push := []byte(`{"order_id":"ORDER-ROT","total":12876,"price":12000,"mdr":876,"fee":0}`)
	if status, _ := doRequest(t, srv3, http.MethodPost, "/notify-order", push, map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-PUSH-TEST"}); status != 401 {
		t.Fatalf("notify token lama setelah rotasi = %d, mau 401", status)
	}
	if status, _ := doRequest(t, srv3, http.MethodPost, "/notify-order", push, map[string]string{"Content-Type": "application/json", "Authorization": "Bearer PUSH-BARU"}); status != 200 {
		t.Fatalf("notify token baru setelah rotasi = %d, mau 200", status)
	}

	// 3. Ganti password via HTTP POST /auth/password: cabut sesi + rate limit.
	seedAdmin(t, srv3)
	cookie := loginCookie(t, srv3, "admin", "password123")
	status, body := doRequest(t, srv3, http.MethodPost, "/auth/password",
		[]byte(`{"old_password":"password123","new_password":"passwordBaru123"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie})
	if status != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("POST /auth/password = %d %s, mau 200 ok", status, body)
	}
	// Sesi lama ditolak 401.
	if status, _ := doRequest(t, srv3, http.MethodGet, "/auth/me", nil, map[string]string{"Cookie": cookie}); status != 401 {
		t.Fatalf("sesi lama setelah ganti password = %d, mau 401", status)
	}
	// Password lama ditolak 401, password baru diterima 200.
	if status, _ := doRequest(t, srv3, http.MethodPost, "/auth/login", []byte(`{"username":"admin","password":"password123"}`), map[string]string{"Content-Type": "application/json"}); status != 401 {
		t.Fatalf("login password lama = %d, mau 401", status)
	}
	cookieNew := loginCookie(t, srv3, "admin", "passwordBaru123")
	// Rate limit di /auth/password: 5 gagal -> ke-6 429.
	for i := 0; i < 5; i++ {
		st, _ := doRequest(t, srv3, http.MethodPost, "/auth/password",
			[]byte(`{"old_password":"salah","new_password":"passwordBaru999"}`),
			map[string]string{"Content-Type": "application/json", "Cookie": cookieNew})
		if st != 401 {
			t.Fatalf("ganti password salah ke-%d = %d, mau 401", i+1, st)
		}
	}
	if st, _ := doRequest(t, srv3, http.MethodPost, "/auth/password",
		[]byte(`{"old_password":"passwordBaru123","new_password":"passwordBaru999"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookieNew}); st != 429 {
		t.Fatalf("ganti password ke-6 = %d, mau 429", st)
	}
}

func TestAntiBocorTokenDanSesiDiResponseDanLog(t *testing.T) {
	mockGobiz := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mockGobiz.Close()

	sesiPath := filepath.Join(t.TempDir(), ".gobiz-session.json")
	if err := gobiz.SaveSessionWithKey(sesiPath, &gobiz.Session{
		AccessToken: "ACCESS-SECRET-TOKEN", RefreshToken: "REFRESH-SECRET-TOKEN",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-RAHASIA-TEST",
	}, testSessionKeyBytes); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(t, writeInquiryDummyData(t))
	cfg.Source = "gobiz"
	cfg.Gobiz.BaseURL = mockGobiz.URL
	cfg.Gobiz.SessionFile = sesiPath
	cfg.Gobiz.EnforceAllowlist = true
	srv := NewServer(cfg, store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")

	var logBuf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(oldOut)

	var allBodies strings.Builder
	paths := []struct {
		method string
		path   string
		body   []byte
		hdr    map[string]string
	}{
		{http.MethodGet, "/health", nil, nil},
		{http.MethodGet, "/mutations", nil, nil},
		{http.MethodGet, "/ui/config", nil, map[string]string{"Cookie": cookie}},
		{http.MethodGet, "/proposals", nil, map[string]string{"Cookie": cookie}},
		{http.MethodGet, "/audit", nil, map[string]string{"Cookie": cookie}},
		{http.MethodPost, "/inquiry", []byte(`{"order_id":"O1","total_snapshot":12876,"price":12000,"fee":0,"mdr":876,"created_at":"2026-10-29T10:00:00Z","expiry_at":"2026-10-29T11:00:00Z","grace_end_at":"2026-10-29T11:15:00Z","status":"PENDING"}`), map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOKEN-INTERNAL-TEST"}},
		{http.MethodGet, "/.gobiz-session.json", nil, map[string]string{"Cookie": cookie}},
	}
	for _, tc := range paths {
		_, b := doRequest(t, srv, tc.method, tc.path, tc.body, tc.hdr)
		allBodies.Write(b)
		allBodies.WriteByte('\n')
	}

	combined := allBodies.String() + "\n" + logBuf.String()
	for _, secret := range []string{
		"ACCESS-SECRET-TOKEN",
		"REFRESH-SECRET-TOKEN",
		"TOKEN-INTERNAL-TEST",
		"TOKEN-PUSH-TEST",
		"tdt_RAHASIA_TEST",
		string(testSessionKeyBytes),
	} {
		if strings.Contains(combined, secret) {
			t.Fatalf("secret %q bocor ke response atau log!", secret)
		}
	}
}

func TestRuntimeConfigPOSTTanpaRestart(t *testing.T) {
	srv := NewServer(testConfig(t, writeInquiryDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")

	// URL tidak valid -> 400.
	status, _ := doRequest(t, srv, http.MethodPost, "/ui/config",
		[]byte(`{"push_base_url":"ftp://salah"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 400 {
		t.Fatalf("POST /ui/config URL salah = %d, mau 400", status)
	}

	// Update runtime config -> 200 tanpa token bocor di response.
	status, body := doRequest(t, srv, http.MethodPost, "/ui/config",
		[]byte(`{"push_enabled":true,"push_base_url":"http://127.0.0.1:9090","push_device_token":"tdt_BARU_LIVE","push_interval_ms":4500,"push_max_skew_seconds":600}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 200 {
		t.Fatalf("POST /ui/config valid = %d %s", status, body)
	}
	if strings.Contains(string(body), "tdt_BARU_LIVE") {
		t.Fatalf("POST /ui/config membocorkan device token: %s", body)
	}
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	if parsed["push_enabled"] != true || parsed["push_base_url"] != "http://127.0.0.1:9090" || parsed["push_interval_ms"] != float64(4500) || parsed["push_max_skew_seconds"] != float64(600) || parsed["push_token_configured"] != true {
		t.Fatalf("config baru tidak tercermin: %+v", parsed)
	}
}

func TestHealthObservabilitasDanGobizExpired(t *testing.T) {
	gobizSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer gobizSrv.Close()

	sesiPath := filepath.Join(t.TempDir(), ".gobiz-session.json")
	if err := gobiz.SaveSessionWithKey(sesiPath, &gobiz.Session{
		AccessToken: "ACCESS-SECRET-TOKEN", RefreshToken: "REFRESH-SECRET-TOKEN",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-1",
	}, testSessionKeyBytes); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(t, writeInquiryDummyData(t))
	cfg.Source = "gobiz"
	cfg.Gobiz.BaseURL = gobizSrv.URL
	cfg.Gobiz.SessionFile = sesiPath
	cfg.Gobiz.EnforceAllowlist = true
	cfg.PushEnabled = true
	srv := NewServer(cfg, store.NewMemoryStore())

	srv.PushWorker().RunCycle(t.Context())
	status, body := doRequest(t, srv, http.MethodGet, "/health", nil, nil)
	if status != 200 {
		t.Fatalf("health = %d %s", status, body)
	}
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	if parsed["healthy"] != false || parsed["status"] != "error" || parsed["push_status"] != "gobiz_session_error" {
		t.Fatalf("health gobiz expired = %+v, mau healthy=false status=error push_status=gobiz_session_error", parsed)
	}
	for _, key := range []string{"last_poll_success_at", "last_push_success_at", "pending_queue_count", "manual_backlog_count", "listing_lag_seconds"} {
		if _, exists := parsed[key]; !exists {
			t.Fatalf("field observabilitas %q hilang dari /health", key)
		}
	}
}

func TestMutationsAuthMesinOpsionalB8(t *testing.T) {
	cfg := testConfig(t, writeInquiryDummyData(t))
	cfg.MutationsRequireAuth = true
	srv := NewServer(cfg, store.NewMemoryStore())

	// Tanpa auth -> 401.
	if status, _ := doRequest(t, srv, http.MethodGet, "/mutations", nil, nil); status != 401 {
		t.Fatalf("mutations tanpa auth (B8 aktif) = %d, mau 401", status)
	}
	// Token mesin salah -> 401.
	if status, _ := doRequest(t, srv, http.MethodGet, "/mutations", nil, map[string]string{"Authorization": "Bearer SALAH"}); status != 401 {
		t.Fatalf("mutations token salah = %d, mau 401", status)
	}
	// Token mesin benar -> 200.
	if status, _ := doRequest(t, srv, http.MethodGet, "/mutations", nil, map[string]string{"Authorization": "Bearer TOKEN-INTERNAL-TEST"}); status != 200 {
		t.Fatalf("mutations token benar = %d, mau 200", status)
	}
	// Sesi login -> 200.
	seedViewer(t, srv)
	cookie := loginCookie(t, srv, "viewer1", "password123")
	if status, _ := doRequest(t, srv, http.MethodGet, "/mutations", nil, map[string]string{"Cookie": cookie}); status != 200 {
		t.Fatalf("mutations sesi viewer = %d, mau 200", status)
	}
}
