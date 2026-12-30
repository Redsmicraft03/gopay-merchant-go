package push

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopay-merchant-go/internal/gobiz"
	"gopay-merchant-go/internal/store"
	"gopay-merchant-go/internal/types"
)

func TestFilterAndDedupeQRIS(t *testing.T) {
	muts := []types.Mutasi{
		// Non-QRIS harus ditolak.
		{TransactionID: "TX-GOPAY", Amount: 15000, TransactedAt: "2026-12-08T10:00:00+07:00", PaymentType: "GOPAY", Status: "settlement"},
		// Refund/void/reversal harus ditolak.
		{TransactionID: "TX-REFUND", Amount: 15000, TransactedAt: "2026-12-08T10:01:00+07:00", PaymentType: "QRIS", Status: "refund"},
		{TransactionID: "TX-VOID", Amount: 15000, TransactedAt: "2026-12-08T10:02:00+07:00", PaymentType: "QRIS", Status: "void"},
		{TransactionID: "TX-REV", Amount: 15000, TransactedAt: "2026-12-08T10:03:00+07:00", PaymentType: "QRIS", Status: "reversal"},
		// Muncul dua kali: SETTLEMENT dan CAPTURE -> wajib pakai waktu CAPTURE.
		{TransactionID: "TX-DUP", Amount: 12876, TransactedAt: "2026-12-08T10:05:30+07:00", PaymentType: "QRIS", Status: "settlement"},
		{TransactionID: "TX-DUP", Amount: 12876, TransactedAt: "2026-12-08T10:05:00+07:00", PaymentType: "QRIS", Status: "capture"},
		// QRIS valid lain (lebih awal).
		{TransactionID: "TX-AWAL", Amount: 20000, TransactedAt: "2026-12-08T10:04:00+07:00", PaymentType: "qris", Status: "settlement"},
	}

	got := FilterAndDedupeQRIS(muts)
	if len(got) != 2 {
		t.Fatalf("filtered = %d (%+v), mau 2", len(got), got)
	}
	if got[0].TransactionID != "TX-AWAL" || got[1].TransactionID != "TX-DUP" {
		t.Fatalf("urutan salah: %+v", got)
	}
	if got[1].TransactedAt != "2026-12-08T10:05:00+07:00" {
		t.Fatalf("TX-DUP harus memakai waktu CAPTURE, dapat %q", got[1].TransactedAt)
	}
}

func writeMockMutationsFile(t *testing.T, mutationsJSON string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "orders.dummy.json"), []byte(`[]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mutations.dummy.json"), []byte(mutationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAcceptanceNominalPersisDanDuplikat(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 5, 10, 0, time.UTC)
	txTime := now.Add(-10 * time.Second).Format(time.RFC3339)
	dir := writeMockMutationsFile(t, `[{"transaction_id":"TX-E1","amount":12876,"transacted_at":"`+txTime+`","source":"mock","status":"capture","payment_type":"QRIS"}]`)

	var calls int
	var gotAuth string
	var gotBody map[string]any
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			_, _ = w.Write([]byte(`{"settled":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"created":false,"settled":false}`))
	}))
	defer backend.Close()

	st := store.NewMemoryStore()
	w := NewWorker(st, "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test_secret",
		Interval: 3 * time.Second, MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return now }

	w.RunCycle(context.Background())
	// Siklus kedua dengan mutasi yang sama -> dedupe durable mencegah pengiriman ulang!
	w.RunCycle(context.Background())

	if calls != 1 {
		t.Fatalf("backend dipanggil %d kali, mau tepat 1 (dedupe durable)", calls)
	}
	if gotAuth != "Bearer tdt_test_secret" {
		t.Fatalf("Authorization = %q, mau Bearer tdt_test_secret", gotAuth)
	}
	if gotBody["providerReference"] != "TX-E1" || gotBody["amount"] != float64(12876) || gotBody["mutatedAt"] != txTime {
		t.Fatalf("body push = %+v", gotBody)
	}
	txRecord, _ := st.GetPushedTransaction("TX-E1")
	if txRecord == nil || txRecord.Status != TxStatusPushed {
		t.Fatalf("store txRecord = %+v, mau status pushed", txRecord)
	}
	// Simulasi respon duplikat 200 created:false di store baru tetap dianggap selesai (pushed).
	st2 := store.NewMemoryStore()
	w2 := NewWorker(st2, "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test_secret",
		Interval: 3 * time.Second, MaxSkewSeconds: 300,
	})
	w2.nowFn = func() time.Time { return now }
	w2.RunCycle(context.Background())
	tx2, _ := st2.GetPushedTransaction("TX-E1")
	if tx2 == nil || tx2.Status != TxStatusPushed {
		t.Fatalf("respon 200 created:false harus dianggap selesai (pushed), dapat %+v", tx2)
	}
}

func TestAcceptanceNominalBedaUnresolved(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 5, 10, 0, time.UTC)
	txTime := now.Add(-10 * time.Second).Format(time.RFC3339)
	dir := writeMockMutationsFile(t, `[{"transaction_id":"TX-E3","amount":12877,"transacted_at":"`+txTime+`","source":"mock","status":"settlement","payment_type":"QRIS"}]`)

	var calls int
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"settled":false}`))
	}))
	defer backend.Close()

	st := store.NewMemoryStore()
	w := NewWorker(st, "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test_secret", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return now }
	w.RunCycle(context.Background())
	w.RunCycle(context.Background())

	if calls != 1 {
		t.Fatalf("200 settled:false tidak boleh dikirim ulang, calls=%d", calls)
	}
	rec, _ := st.GetPushedTransaction("TX-E3")
	if rec == nil || rec.Status != TxStatusPushed {
		t.Fatalf("record = %+v, mau status pushed", rec)
	}
}

func TestAcceptanceBacklogLebih5Menit(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 10, 0, 0, time.UTC)
	oldTime := now.Add(-6 * time.Minute).Format(time.RFC3339)
	dir := writeMockMutationsFile(t, `[{"transaction_id":"TX-OLD","amount":12876,"transacted_at":"`+oldTime+`","source":"mock","status":"settlement","payment_type":"QRIS"}]`)

	var calls int
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	st := store.NewMemoryStore()
	w := NewWorker(st, "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test_secret", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return now }
	w.RunCycle(context.Background())
	w.RunCycle(context.Background())

	if calls != 0 {
		t.Fatalf("backlog > 5 menit tidak boleh dikirim ke backend, calls=%d", calls)
	}
	rec, _ := st.GetPushedTransaction("TX-OLD")
	if rec == nil || rec.Status != TxStatusManualBacklog {
		t.Fatalf("record = %+v, mau manual_backlog", rec)
	}
	h := w.Health()
	if h.ManualBacklogCount != 1 || h.PendingQueueCount != 0 {
		t.Fatalf("health counts = %+v, mau manual_backlog 1 pending 0", h)
	}
}

func TestAcceptanceSessionGobizKedaluwarsaHealthMerah(t *testing.T) {
	gobizSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer gobizSrv.Close()

	key := []byte("0123456789abcdef0123456789abcdef")
	sesiPath := filepath.Join(t.TempDir(), ".gobiz-session.json")
	if err := gobiz.SaveSessionWithKey(sesiPath, &gobiz.Session{
		AccessToken: "ACCESS-SECRET", RefreshToken: "REFRESH-SECRET",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-1",
	}, key); err != nil {
		t.Fatal(err)
	}

	w := NewWorker(store.NewMemoryStore(), "gobiz", t.TempDir(), gobiz.Config{
		BaseURL:          gobizSrv.URL,
		AuthBaseURL:      gobizSrv.URL,
		SessionFile:      sesiPath,
		SessionKey:       key,
		TransactionsPath: gobiz.DefaultTransactionsPath,
		EnforceAllowlist: true,
	}, RuntimeConfig{
		Enabled: true, BaseURL: "http://127.0.0.1:9", DeviceToken: "tdt_test", MaxSkewSeconds: 300,
	})

	w.RunCycle(context.Background())
	h := w.Health()
	if h.Healthy || h.PushStatus != WorkerStatusGobizSessionError {
		t.Fatalf("health = %+v, mau healthy=false status=%s", h, WorkerStatusGobizSessionError)
	}
}

func TestRetryBackoff5xxDanStop422(t *testing.T) {
	baseNow := time.Date(2026, 12, 8, 10, 5, 10, 0, time.UTC)
	txTime := baseNow.Add(-5 * time.Second).Format(time.RFC3339)
	dir := writeMockMutationsFile(t, `[
		{"transaction_id":"TX-422","amount":10000,"transacted_at":"`+txTime+`","source":"mock","status":"settlement","payment_type":"QRIS"},
		{"transaction_id":"TX-500","amount":12876,"transacted_at":"`+baseNow.Add(-4*time.Second).Format(time.RFC3339)+`","source":"mock","status":"settlement","payment_type":"QRIS"}
	]`)

	var mu sync.Mutex
	counts := map[string]int{}
	fail500 := true
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		ref, _ := body["providerReference"].(string)
		mu.Lock()
		counts[ref]++
		shouldFail := fail500
		mu.Unlock()
		if ref == "TX-422" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		if shouldFail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"settled":true}`))
	}))
	defer backend.Close()

	st := store.NewMemoryStore()
	curNow := baseNow
	w := NewWorker(st, "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return curNow }

	// Siklus 1: TX-422 ditolak 422 (tidak retry), TX-500 kena 500 (masuk backoff).
	w.RunCycle(context.Background())
	// Siklus 2 sebelum backoff lewat (+1s): tidak boleh memanggil backend lagi.
	curNow = baseNow.Add(1 * time.Second)
	w.RunCycle(context.Background())
	if counts["TX-500"] != 1 {
		t.Fatalf("selama backoff TX-500 dipanggil %d kali, mau 1", counts["TX-500"])
	}

	// Setelah backoff lewat (+3s) dan backend pulih -> TX-500 terkirim 200; TX-422 tetap 1x.
	mu.Lock()
	fail500 = false
	mu.Unlock()
	curNow = baseNow.Add(3 * time.Second)
	w.RunCycle(context.Background())

	if counts["TX-422"] != 1 || counts["TX-500"] != 2 {
		t.Fatalf("counts = %+v, mau TX-422=1 dan TX-500=2", counts)
	}
	rec422, _ := st.GetPushedTransaction("TX-422")
	rec500, _ := st.GetPushedTransaction("TX-500")
	if rec422.Status != TxStatusRejected || rec500.Status != TxStatusPushed {
		t.Fatalf("statuses: 422=%s 500=%s", rec422.Status, rec500.Status)
	}
}

func TestTokenDicabut401BerhentiPushLaluPulihSaatRotasi(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 5, 10, 0, time.UTC)
	txTime := now.Add(-5 * time.Second).Format(time.RFC3339)
	dir := writeMockMutationsFile(t, `[{"transaction_id":"TX-401","amount":12876,"transacted_at":"`+txTime+`","source":"mock","status":"settlement","payment_type":"QRIS"}]`)

	var calls int
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer tdt_baru" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"settled":true}`))
	}))
	defer backend.Close()

	st := store.NewMemoryStore()
	w := NewWorker(st, "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_lama", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return now }

	w.RunCycle(context.Background())
	// Siklus berikut saat unauthorized -> berhenti push (tidak retry buta!).
	w.RunCycle(context.Background())
	if calls != 1 {
		t.Fatalf("saat 401 calls = %d, mau 1 (berhenti push)", calls)
	}
	if h := w.Health(); h.Healthy || h.PushStatus != WorkerStatusUnauthorized {
		t.Fatalf("health setelah 401 = %+v", h)
	}

	// Rotasi token runtime tanpa restart -> pulih dan push sukses.
	newTok := "tdt_baru"
	if _, err := w.UpdateConfig(RuntimeConfigUpdate{DeviceToken: &newTok}); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	w.RunCycle(context.Background())
	if calls != 2 {
		t.Fatalf("setelah rotasi token calls = %d, mau 2", calls)
	}
	if h := w.Health(); !h.Healthy || h.PushStatus != WorkerStatusOK {
		t.Fatalf("health setelah rotasi = %+v", h)
	}
}

func TestRawPayloadOutletDanRedaksiLog(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 5, 10, 0, time.UTC)
	txTime := now.Add(-5 * time.Second).Format(time.RFC3339)

	gobizSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"transaction_id":"TX-LOG","amount":1287600,"transacted_at":"` + txTime + `","status":"SETTLEMENT","payment_type":"QRIS"}]}`))
	}))
	defer gobizSrv.Close()

	var gotPayload NotificationPayload
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotPayload)
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	key := []byte("0123456789abcdef0123456789abcdef")
	sesiPath := filepath.Join(t.TempDir(), ".gobiz-session.json")
	if err := gobiz.SaveSessionWithKey(sesiPath, &gobiz.Session{
		AccessToken: "GOBIZ-ACCESS-RAHASIA", RefreshToken: "GOBIZ-REFRESH-RAHASIA",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "OUTLET-MERCHANT-99", OutletName: "Kopi Test",
	}, key); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOut)

	w := NewWorker(store.NewMemoryStore(), "gobiz", t.TempDir(), gobiz.Config{
		BaseURL: gobizSrv.URL, AuthBaseURL: gobizSrv.URL,
		SessionFile: sesiPath, SessionKey: key,
		TransactionsPath: gobiz.DefaultTransactionsPath, EnforceAllowlist: true,
	}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_SUPER_SECRET_TOKEN", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return now }
	w.RunCycle(context.Background())

	if gotPayload.RawPayload["outlet_id"] != "OUTLET-MERCHANT-99" || gotPayload.RawPayload["outlet_name"] != "Kopi Test" {
		t.Fatalf("rawPayload harus membawa outlet_id/outlet_name, dapat %+v", gotPayload.RawPayload)
	}
	logged := buf.String()
	for _, secret := range []string{"tdt_SUPER_SECRET_TOKEN", "GOBIZ-ACCESS-RAHASIA", "GOBIZ-REFRESH-RAHASIA", "OUTLET-MERCHANT-99"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("log tidak boleh mengandung %q, dapat:\n%s", secret, logged)
		}
	}
}

func TestListingLagSecondsDiukur(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 5, 42, 0, time.UTC)
	txTime := now.Add(-42 * time.Second).Format(time.RFC3339)
	dir := writeMockMutationsFile(t, `[{"transaction_id":"TX-LAG","amount":12876,"transacted_at":"`+txTime+`","source":"mock","status":"settlement","payment_type":"QRIS"}]`)

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	w := NewWorker(store.NewMemoryStore(), "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return now }
	w.RunCycle(context.Background())

	h := w.Health()
	if h.ListingLagSeconds == nil || *h.ListingLagSeconds != 42 {
		t.Fatalf("listing_lag_seconds = %v, mau 42", h.ListingLagSeconds)
	}
	if h.LastPollSuccessAt == nil || h.LastPushSuccessAt == nil {
		t.Fatalf("last_poll_success_at dan last_push_success_at harus terisi: %+v", h)
	}
}

func TestAcceptanceBurst429RetryBackoff(t *testing.T) {
	baseNow := time.Date(2026, 12, 30, 10, 5, 40, 0, time.UTC)
	items := make([]map[string]any, 0, 32)
	for i := 1; i <= 32; i++ {
		items = append(items, map[string]any{
			"transaction_id": fmt.Sprintf("TX-BURST-%02d", i),
			"amount":         12876 + i,
			"transacted_at":  baseNow.Add(-time.Duration(35-i) * time.Second).Format(time.RFC3339),
			"source":         "mock",
			"status":         "settlement",
			"payment_type":   "QRIS",
		})
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	dir := writeMockMutationsFile(t, string(raw))

	var mu sync.Mutex
	calls := 0
	rateLimitActive := true
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		cur := calls
		limited := rateLimitActive
		mu.Unlock()
		if limited && cur > 30 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"settled":true}`))
	}))
	defer backend.Close()

	st := store.NewMemoryStore()
	curNow := baseNow
	w := NewWorker(st, "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return curNow }

	// Siklus 1: 30 pertama 200 (pushed), ke-31 kena 429 -> masuk backoff, ke-31 & ke-32 tetap pending.
	w.RunCycle(context.Background())
	if calls != 31 {
		t.Fatalf("siklus 1 calls = %d, mau 31 (30 sukses + 1 kena 429)", calls)
	}
	for i := 1; i <= 30; i++ {
		rec, _ := st.GetPushedTransaction(fmt.Sprintf("TX-BURST-%02d", i))
		if rec == nil || rec.Status != TxStatusPushed {
			t.Fatalf("TX-BURST-%02d = %+v, mau pushed", i, rec)
		}
	}
	for _, id := range []string{"TX-BURST-31", "TX-BURST-32"} {
		rec, _ := st.GetPushedTransaction(id)
		if rec == nil || rec.Status != TxStatusPending {
			t.Fatalf("%s = %+v, mau tetap pending (bukan rejected)", id, rec)
		}
	}
	if h := w.Health(); h.PendingQueueCount != 2 || h.Healthy || h.PushStatus != WorkerStatusError || h.LastErrorCode != "rate-limit" {
		t.Fatalf("health setelah 429 = %+v, mau pending=2 healthy=false status=error last_error_code=rate-limit", h)
	}

	// Siklus 2 sebelum backoff 2s habis (+1s): tidak boleh memanggil backend.
	curNow = baseNow.Add(1 * time.Second)
	w.RunCycle(context.Background())
	if calls != 31 {
		t.Fatalf("selama backoff 2s calls = %d, mau tetap 31", calls)
	}

	// Siklus 3 setelah backoff 2s (+3s), backend masih 429 -> backoff naik ke 4s.
	curNow = baseNow.Add(3 * time.Second)
	w.RunCycle(context.Background())
	if calls != 32 {
		t.Fatalf("siklus 3 calls = %d, mau 32", calls)
	}
	rec31, _ := st.GetPushedTransaction("TX-BURST-31")
	if rec31 == nil || rec31.Status != TxStatusPending {
		t.Fatalf("TX-BURST-31 setelah 429 kedua = %+v, mau tetap pending", rec31)
	}

	// Siklus 4 di +5s (masih dalam backoff 4s dari t=3s): tidak boleh memanggil backend.
	curNow = baseNow.Add(5 * time.Second)
	w.RunCycle(context.Background())
	if calls != 32 {
		t.Fatalf("selama backoff 4s calls = %d, mau tetap 32", calls)
	}

	// Siklus 5 setelah backoff 4s (+8s), backend pulih 200 -> sisa antrean terkirim.
	mu.Lock()
	rateLimitActive = false
	mu.Unlock()
	curNow = baseNow.Add(8 * time.Second)
	w.RunCycle(context.Background())
	if calls != 34 {
		t.Fatalf("siklus 5 calls = %d, mau 34", calls)
	}
	for _, id := range []string{"TX-BURST-31", "TX-BURST-32"} {
		rec, _ := st.GetPushedTransaction(id)
		if rec == nil || rec.Status != TxStatusPushed {
			t.Fatalf("%s setelah pulih = %+v, mau pushed", id, rec)
		}
	}
	if h := w.Health(); h.PendingQueueCount != 0 || !h.Healthy || h.PushStatus != WorkerStatusOK {
		t.Fatalf("health setelah pulih = %+v, mau pending=0 healthy=true status=ok", h)
	}
}

func TestMutatedAtWajibOffsetTimezone(t *testing.T) {
	muts := []types.Mutasi{
		{TransactionID: "TX-NO-TZ", Amount: 10000, TransactedAt: "2026-12-30T10:05:00", PaymentType: "QRIS", Status: "settlement"},
		{TransactionID: "TX-OFFSET", Amount: 11000, TransactedAt: "2026-12-30T10:05:10+07:00", PaymentType: "QRIS", Status: "capture"},
		{TransactionID: "TX-UTC", Amount: 12000, TransactedAt: "2026-12-30T03:05:20Z", PaymentType: "QRIS", Status: "settlement"},
	}

	got := FilterAndDedupeQRIS(muts)
	if len(got) != 2 {
		t.Fatalf("filtered = %d (%+v), mau 2 (tanpa offset ditolak)", len(got), got)
	}
	if got[0].TransactionID != "TX-OFFSET" || got[0].TransactedAt != "2026-12-30T10:05:10+07:00" {
		t.Fatalf("got[0] = %+v, mau TX-OFFSET dengan +07:00", got[0])
	}
	if got[1].TransactionID != "TX-UTC" || got[1].TransactedAt != "2026-12-30T03:05:20Z" {
		t.Fatalf("got[1] = %+v, mau TX-UTC dengan Z", got[1])
	}

	now := time.Date(2026, 12, 30, 3, 5, 30, 0, time.UTC)
	dir := writeMockMutationsFile(t, `[
		{"transaction_id":"TX-NO-TZ","amount":10000,"transacted_at":"2026-12-30T10:05:00","source":"mock","status":"settlement","payment_type":"QRIS"},
		{"transaction_id":"TX-OFFSET","amount":11000,"transacted_at":"2026-12-30T10:05:10+07:00","source":"mock","status":"capture","payment_type":"QRIS"}
	]`)
	var sent []NotificationPayload
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p NotificationPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		sent = append(sent, p)
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	w := NewWorker(store.NewMemoryStore(), "mock", dir, gobiz.Config{}, RuntimeConfig{
		Enabled: true, BaseURL: backend.URL, DeviceToken: "tdt_test", MaxSkewSeconds: 300,
	})
	w.nowFn = func() time.Time { return now }
	w.RunCycle(context.Background())

	if len(sent) != 1 || sent[0].ProviderReference != "TX-OFFSET" || sent[0].MutatedAt != "2026-12-30T10:05:10+07:00" {
		t.Fatalf("payload terkirim = %+v, mau hanya TX-OFFSET dengan offset +07:00", sent)
	}
}
