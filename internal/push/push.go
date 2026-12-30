// Package push mengimplementasikan sensor GoBiz + pengirim mutasi QRIS
// push-only ke endpoint POST /api/payment/notification milik backend
// (docs/contracts/payment-notification.md).
//
// Aturan kontrak yang dijaga:
//   - Hanya QRIS pemasukan (CAPTURE / SETTLEMENT), dedupe durable per
//     transaction_id, memakai waktu CAPTURE bila muncul ganda (A4).
//   - Nominal diperlakukan opaque — tidak menurunkan/memvalidasi ulang (A3).
//   - Hanya push transaksi baru dalam batas max skew (default 300s);
//     backlog > max skew dicatat manual_backlog tanpa retry loop (A5).
//   - 200 -> selesai (jangan kirim ulang); 401 -> berhenti push & status
//     unauthorized (B10); 429 -> retry dengan backoff; 422 dan 4xx lain
//     -> rejected tanpa retry; 5xx/jaringan -> retry dengan backoff (A1).
//   - Redaksi log: tidak pernah mencatat device token, cookie/token GoBiz,
//     atau payload mentah penuh (B11).
package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"gopay-merchant-go/internal/gobiz"
	"gopay-merchant-go/internal/mock"
	"gopay-merchant-go/internal/store"
	"gopay-merchant-go/internal/types"
)

// Status transaksi di store dedupe.
const (
	TxStatusPending       = "pending"
	TxStatusPushed        = "pushed"
	TxStatusManualBacklog = "manual_backlog"
	TxStatusRejected      = "rejected"
)

// Status kesehatan worker push untuk /health.
const (
	WorkerStatusDisabled          = "disabled"
	WorkerStatusIdle              = "idle"
	WorkerStatusOK                = "ok"
	WorkerStatusUnauthorized      = "unauthorized"
	WorkerStatusGobizSessionError = "gobiz_session_error"
	WorkerStatusError             = "error"
)

const (
	CheckpointKey         = "gobiz_qris"
	DefaultInterval       = 3 * time.Second
	DefaultMaxSkewSeconds = int64(300)
	MinIntervalMs         = int64(1000)
	MinMaxSkewSeconds     = int64(30)
	NotificationPath      = "/api/payment/notification"
)

// BackoffSchedule adalah jadwal jeda retry untuk 429/5xx/jaringan.
// ASUMSI (payment-notification §11.4, belum dikunci lead): backoff eksponensial terbatas.
var BackoffSchedule = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	16 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

// BackoffForAttempt mengembalikan durasi backoff untuk kegagalan ke-attempt (1-based).
func BackoffForAttempt(attempt int) time.Duration {
	if attempt <= 0 {
		return BackoffSchedule[0]
	}
	idx := attempt - 1
	if idx >= len(BackoffSchedule) {
		idx = len(BackoffSchedule) - 1
	}
	return BackoffSchedule[idx]
}

// RuntimeConfig adalah konfigurasi worker push yang bisa diubah saat runtime
// tanpa restart server (A2).
// ASUMSI (payment-notification §11.1, belum dikunci lead): struktur config runtime.
type RuntimeConfig struct {
	Enabled        bool
	BaseURL        string
	DeviceToken    string // Tidak pernah dikirim ke response/log.
	Interval       time.Duration
	MaxSkewSeconds int64
}

// RuntimeConfigUpdate adalah payload pembaruan konfigurasi runtime via POST /ui/config.
type RuntimeConfigUpdate struct {
	Enabled        *bool   `json:"push_enabled"`
	BaseURL        *string `json:"push_base_url"`
	DeviceToken    *string `json:"push_device_token"`
	IntervalMs     *int64  `json:"push_interval_ms"`
	MaxSkewSeconds *int64  `json:"push_max_skew_seconds"`
}

// PublicConfig adalah tampilan konfigurasi runtime yang aman dikirim ke UI.
// TIDAK PERNAH berisi device token plaintext.
type PublicConfig struct {
	Enabled            bool   `json:"push_enabled"`
	BaseURL            string `json:"push_base_url"`
	DeviceTokenPresent bool   `json:"push_token_configured"`
	IntervalMs         int64  `json:"push_interval_ms"`
	MaxSkewSeconds     int64  `json:"push_max_skew_seconds"`
}

// HealthSnapshot adalah metrik observabilitas minimum worker untuk /health (A7).
// ASUMSI (payment-notification §11.3, belum dikunci lead): nama field JSON /health.
type HealthSnapshot struct {
	Healthy            bool    `json:"healthy"`
	PushEnabled        bool    `json:"push_enabled"`
	PushStatus         string  `json:"push_status"`
	LastPollSuccessAt  *string `json:"last_poll_success_at"`
	LastPushSuccessAt  *string `json:"last_push_success_at"`
	PendingQueueCount  int64   `json:"pending_queue_count"`
	ManualBacklogCount int64   `json:"manual_backlog_count"`
	ListingLagSeconds  *int64  `json:"listing_lag_seconds"`
	LastErrorCode      string  `json:"last_error_code,omitempty"`
}

// NotificationPayload adalah kontrak JSON ke POST /api/payment/notification (§2).
type NotificationPayload struct {
	// ASUMSI (payment-notification §11.7, belum dikunci lead):
	// providerReference diisi transaction_id GoBiz.
	ProviderReference string         `json:"providerReference"`
	Amount            int64          `json:"amount"`
	MutatedAt         string         `json:"mutatedAt"`
	RawPayload        map[string]any `json:"rawPayload,omitempty"`
}

// Worker menjalankan loop sensor GoBiz + push notification ke backend.
type Worker struct {
	store      store.Store
	source     string
	dataDir    string
	gobizCfg   gobiz.Config
	httpClient *http.Client
	nowFn      func() time.Time

	mu                  sync.RWMutex
	cfg                 RuntimeConfig
	status              string
	lastPollSuccessAt   *time.Time
	lastPushSuccessAt   *time.Time
	listingLagSeconds   *int64
	lastErrorCode       string
	consecutiveFailures int
	nextRetryAt         time.Time
	wakeCh              chan struct{}
}

// NewWorker membuat Worker push dengan konfigurasi awal dari env/ServerConfig.
func NewWorker(st store.Store, source, dataDir string, gobizCfg gobiz.Config, cfg RuntimeConfig) *Worker {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.MaxSkewSeconds <= 0 {
		cfg.MaxSkewSeconds = DefaultMaxSkewSeconds
	}
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.DeviceToken = strings.TrimSpace(cfg.DeviceToken)
	initialStatus := WorkerStatusIdle
	if !cfg.Enabled {
		initialStatus = WorkerStatusDisabled
	}
	return &Worker{
		store:      st,
		source:     source,
		dataDir:    dataDir,
		gobizCfg:   gobizCfg,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		nowFn:      func() time.Time { return time.Now().UTC() },
		cfg:        cfg,
		status:     initialStatus,
		wakeCh:     make(chan struct{}, 1),
	}
}

func (w *Worker) now() time.Time {
	if w.nowFn != nil {
		return w.nowFn().UTC()
	}
	return time.Now().UTC()
}

// Wake membangunkan loop worker agar segera menjalankan siklus berikutnya.
func (w *Worker) Wake() {
	if w.wakeCh == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

// GetPublicConfig mengembalikan konfigurasi push tanpa token rahasia.
func (w *Worker) GetPublicConfig() PublicConfig {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return PublicConfig{
		Enabled:            w.cfg.Enabled,
		BaseURL:            w.cfg.BaseURL,
		DeviceTokenPresent: w.cfg.DeviceToken != "",
		IntervalMs:         w.cfg.Interval.Milliseconds(),
		MaxSkewSeconds:     w.cfg.MaxSkewSeconds,
	}
}

// UpdateConfig mengubah konfigurasi push saat runtime tanpa restart server (A2).
func (w *Worker) UpdateConfig(upd RuntimeConfigUpdate) (PublicConfig, error) {
	w.mu.Lock()
	next := w.cfg
	if upd.BaseURL != nil {
		raw := strings.TrimSpace(*upd.BaseURL)
		if raw != "" {
			u, err := url.Parse(raw)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				w.mu.Unlock()
				return PublicConfig{}, errors.New("push_base_url harus URL http/https yang valid")
			}
			next.BaseURL = strings.TrimRight(raw, "/")
		} else {
			next.BaseURL = ""
		}
	}
	if upd.IntervalMs != nil {
		if *upd.IntervalMs < MinIntervalMs {
			w.mu.Unlock()
			return PublicConfig{}, fmt.Errorf("push_interval_ms minimal %d ms", MinIntervalMs)
		}
		next.Interval = time.Duration(*upd.IntervalMs) * time.Millisecond
	}
	if upd.MaxSkewSeconds != nil {
		if *upd.MaxSkewSeconds < MinMaxSkewSeconds {
			w.mu.Unlock()
			return PublicConfig{}, fmt.Errorf("push_max_skew_seconds minimal %d detik", MinMaxSkewSeconds)
		}
		next.MaxSkewSeconds = *upd.MaxSkewSeconds
	}
	tokenChanged := false
	if upd.DeviceToken != nil {
		tok := strings.TrimSpace(*upd.DeviceToken)
		if tok != "" {
			next.DeviceToken = tok
			tokenChanged = true
		}
	}
	if upd.Enabled != nil {
		next.Enabled = *upd.Enabled
	}

	w.cfg = next
	if !next.Enabled {
		w.status = WorkerStatusDisabled
		w.consecutiveFailures = 0
		w.nextRetryAt = time.Time{}
	} else {
		if tokenChanged || w.status == WorkerStatusDisabled || w.status == WorkerStatusError {
			if w.status == WorkerStatusUnauthorized && !tokenChanged {
				// Tetap unauthorized sampai token baru diberikan (B10).
			} else {
				w.status = WorkerStatusIdle
				w.lastErrorCode = ""
				w.consecutiveFailures = 0
				w.nextRetryAt = time.Time{}
			}
		}
	}
	pub := PublicConfig{
		Enabled:            w.cfg.Enabled,
		BaseURL:            w.cfg.BaseURL,
		DeviceTokenPresent: w.cfg.DeviceToken != "",
		IntervalMs:         w.cfg.Interval.Milliseconds(),
		MaxSkewSeconds:     w.cfg.MaxSkewSeconds,
	}
	w.mu.Unlock()
	w.Wake()
	return pub, nil
}

// Health mengembalikan snapshot observabilitas worker untuk GET /health (A7).
func (w *Worker) Health() HealthSnapshot {
	w.mu.RLock()
	enabled := w.cfg.Enabled
	status := w.status
	lastPoll := w.lastPollSuccessAt
	lastPush := w.lastPushSuccessAt
	lag := w.listingLagSeconds
	errCode := w.lastErrorCode
	w.mu.RUnlock()

	var pendingCount, backlogCount int64
	if w.store != nil {
		if n, err := w.store.CountPushedTransactionsByStatus(TxStatusPending); err == nil {
			pendingCount = n
		}
		if n, err := w.store.CountPushedTransactionsByStatus(TxStatusManualBacklog); err == nil {
			backlogCount = n
		}
	}

	healthy := true
	if enabled {
		switch status {
		case WorkerStatusGobizSessionError, WorkerStatusUnauthorized, WorkerStatusError:
			healthy = false
		}
	}

	var pollStr, pushStr *string
	if lastPoll != nil {
		s := lastPoll.UTC().Format(time.RFC3339)
		pollStr = &s
	}
	if lastPush != nil {
		s := lastPush.UTC().Format(time.RFC3339)
		pushStr = &s
	}
	var lagCopy *int64
	if lag != nil {
		v := *lag
		lagCopy = &v
	}

	return HealthSnapshot{
		Healthy:            healthy,
		PushEnabled:        enabled,
		PushStatus:         status,
		LastPollSuccessAt:  pollStr,
		LastPushSuccessAt:  pushStr,
		PendingQueueCount:  pendingCount,
		ManualBacklogCount: backlogCount,
		ListingLagSeconds:  lagCopy,
		LastErrorCode:      errCode,
	}
}

func parseMutatedTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func isAllowedIncomeStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	switch s {
	case "", "capture", "settlement":
		return true
	default:
		// Tolak refund, void, reversal, cancel, failed, expired, pending, deny, dll.
		return false
	}
}

// FilterAndDedupeQRIS menyaring mutasi agar hanya transaksi pemasukan QRIS
// yang valid, lalu melakukan dedupe per transaction_id (memakai waktu CAPTURE
// bila CAPTURE dan SETTLEMENT muncul ganda untuk satu transaksi — A4).
func FilterAndDedupeQRIS(mutations []types.Mutasi) []types.Mutasi {
	byID := make(map[string]types.Mutasi)
	parsedTime := make(map[string]time.Time)

	for _, m := range mutations {
		txID := strings.TrimSpace(m.TransactionID)
		if txID == "" || m.Amount <= 0 {
			continue
		}
		if strings.ToLower(strings.TrimSpace(m.PaymentType)) != "qris" {
			continue
		}
		if !isAllowedIncomeStatus(m.Status) {
			continue
		}
		t, err := parseMutatedTime(m.TransactedAt)
		if err != nil {
			continue
		}
		m.TransactionID = txID
		m.Status = strings.ToLower(strings.TrimSpace(m.Status))

		existing, exists := byID[txID]
		if !exists {
			byID[txID] = m
			parsedTime[txID] = t
			continue
		}
		// Bila muncul dua kali (CAPTURE lalu SETTLEMENT), utamakan waktu CAPTURE.
		if m.Status == "capture" && existing.Status != "capture" {
			byID[txID] = m
			parsedTime[txID] = t
		} else if existing.Status != "capture" && m.Status != "capture" && t.Before(parsedTime[txID]) {
			byID[txID] = m
			parsedTime[txID] = t
		}
	}

	out := make([]types.Mutasi, 0, len(byID))
	for _, m := range byID {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		ti := parsedTime[out[i].TransactionID]
		tj := parsedTime[out[j].TransactionID]
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return out[i].TransactionID < out[j].TransactionID
	})
	return out
}

func (w *Worker) resolveOutletMeta() (outletID, outletName string) {
	outletID = strings.TrimSpace(w.gobizCfg.MerchantID)
	if strings.TrimSpace(w.gobizCfg.SessionFile) == "" {
		return outletID, ""
	}
	key := w.gobizCfg.SessionKey
	if len(key) != 32 {
		key, _ = gobiz.SessionKeyFromEnv()
	}
	if len(key) != 32 {
		return outletID, ""
	}
	sess, err := gobiz.LoadSessionWithKey(w.gobizCfg.SessionFile, key)
	if err != nil || sess == nil {
		return outletID, ""
	}
	if strings.TrimSpace(sess.MerchantID) != "" {
		outletID = strings.TrimSpace(sess.MerchantID)
	}
	outletName = strings.TrimSpace(sess.OutletName)
	return outletID, outletName
}

func (w *Worker) fetchMutations(ctx context.Context, cfg RuntimeConfig, now time.Time) ([]types.Mutasi, error) {
	source, err := gobiz.ResolveSource(w.source)
	if err != nil {
		return nil, err
	}
	if source == gobiz.SourceMock {
		raw, err := mock.LoadMutationsRaw(w.dataDir)
		if err != nil {
			return nil, err
		}
		out := make([]types.Mutasi, 0, len(raw))
		for _, item := range raw {
			m, ok := rawMapToMutasi(item)
			if ok {
				out = append(out, m)
			}
		}
		return out, nil
	}

	skewWin := time.Duration(cfg.MaxSkewSeconds) * time.Second
	start := now.Add(-skewWin - 5*time.Minute)
	if w.store != nil {
		if cp, err := w.store.GetPushCheckpoint(CheckpointKey); err == nil && cp != nil && !cp.LastPolledAt.IsZero() {
			candidate := cp.LastPolledAt.UTC().Add(-60 * time.Second)
			if earliest := now.Add(-24 * time.Hour); candidate.Before(earliest) {
				candidate = earliest
			}
			start = candidate
		}
	}
	muts, _, err := w.gobizCfg.FetchTransactionsDetailed(ctx, gobiz.FetchOptions{
		StartTime:    start.UTC().Format(time.RFC3339),
		EndTime:      now.UTC().Format(time.RFC3339),
		PaymentTypes: "QRIS",
	})
	if err != nil {
		return nil, err
	}
	return muts, nil
}

func rawMapToMutasi(raw any) (types.Mutasi, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return types.Mutasi{}, false
	}
	txID, _ := m["transaction_id"].(string)
	if strings.TrimSpace(txID) == "" {
		return types.Mutasi{}, false
	}
	var amount int64
	switch v := m["amount"].(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return types.Mutasi{}, false
		}
		amount = n
	case float64:
		if v != float64(int64(v)) {
			return types.Mutasi{}, false
		}
		amount = int64(v)
	case int64:
		amount = v
	default:
		return types.Mutasi{}, false
	}
	transacted, _ := m["transacted_at"].(string)
	source, _ := m["source"].(string)
	status, _ := m["status"].(string)
	paymentType, _ := m["payment_type"].(string)
	return types.Mutasi{
		TransactionID: txID,
		Amount:        amount,
		TransactedAt:  transacted,
		Source:        source,
		Status:        status,
		PaymentType:   paymentType,
	}, true
}

// sendNotification mengirim satu mutasi ke POST /api/payment/notification.
// Mengembalikan status HTTP (0 bila error jaringan) dan error bila gagal jaringan.
func (w *Worker) sendNotification(ctx context.Context, cfg RuntimeConfig, payload NotificationPayload) (int, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + NotificationPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.DeviceToken)
	client := w.httpClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	return res.StatusCode, nil
}

// RunCycle menjalankan satu siklus polling sensor GoBiz + pengiriman push.
func (w *Worker) RunCycle(ctx context.Context) {
	w.mu.Lock()
	cfg := w.cfg
	curStatus := w.status
	nextRetry := w.nextRetryAt
	w.mu.Unlock()

	if !cfg.Enabled {
		w.mu.Lock()
		w.status = WorkerStatusDisabled
		w.mu.Unlock()
		return
	}
	if curStatus == WorkerStatusUnauthorized {
		// B10: berhenti push sampai token diganti via UpdateConfig.
		return
	}
	if cfg.BaseURL == "" || cfg.DeviceToken == "" {
		w.mu.Lock()
		w.status = WorkerStatusError
		w.lastErrorCode = "konfigurasi-tidak-valid"
		w.mu.Unlock()
		return
	}

	now := w.now()
	if !nextRetry.IsZero() && now.Before(nextRetry) {
		return
	}

	mutations, err := w.fetchMutations(ctx, cfg, now)
	if err != nil {
		errStatus := WorkerStatusError
		errCode := "sumber-error"
		var ge *gobiz.Error
		if errors.As(err, &ge) {
			errCode = string(ge.Code)
			if ge.Code == gobiz.CodeSessionInvalid || ge.Code == gobiz.CodeConfigInvalid {
				errStatus = WorkerStatusGobizSessionError
			}
		}
		w.mu.Lock()
		w.status = errStatus
		w.lastErrorCode = errCode
		w.mu.Unlock()
		log.Printf("[push] poll gagal status=%s kode=%s", errStatus, errCode)
		return
	}

	w.mu.Lock()
	pollTime := now
	w.lastPollSuccessAt = &pollTime
	if w.status == WorkerStatusGobizSessionError {
		w.status = WorkerStatusIdle
		w.lastErrorCode = ""
	}
	w.mu.Unlock()

	filtered := FilterAndDedupeQRIS(mutations)
	metaByID := make(map[string]types.Mutasi, len(filtered))
	maxSkew := time.Duration(cfg.MaxSkewSeconds) * time.Second
	var latestTxAt string

	for _, tx := range filtered {
		metaByID[tx.TransactionID] = tx
		latestTxAt = tx.TransactedAt

		if w.store == nil {
			continue
		}
		existing, err := w.store.GetPushedTransaction(tx.TransactionID)
		if err != nil {
			continue
		}
		if existing != nil && existing.Status != TxStatusPending {
			continue
		}
		txTime, err := parseMutatedTime(tx.TransactedAt)
		if err != nil {
			continue
		}
		lag := int64(now.Sub(txTime).Seconds())
		if lag < 0 {
			lag = 0
		}
		skew := now.Sub(txTime)
		if skew < 0 {
			skew = -skew
		}

		if existing == nil {
			w.mu.Lock()
			lagCopy := lag
			w.listingLagSeconds = &lagCopy
			w.mu.Unlock()

			if skew > maxSkew {
				_ = w.store.UpsertPushedTransaction(&store.PushedTransaction{
					TransactionID: tx.TransactionID,
					Amount:        tx.Amount,
					MutatedAt:     tx.TransactedAt,
					Status:        TxStatusManualBacklog,
					LastError:     "melewati-batas-waktu",
					FirstSeenAt:   now,
					UpdatedAt:     now,
				})
				log.Printf("[push] tx=%s status=0 outcome=manual_backlog lag=%ds", tx.TransactionID, lag)
				continue
			}

			_ = w.store.UpsertPushedTransaction(&store.PushedTransaction{
				TransactionID: tx.TransactionID,
				Amount:        tx.Amount,
				MutatedAt:     tx.TransactedAt,
				Status:        TxStatusPending,
				FirstSeenAt:   now,
				UpdatedAt:     now,
			})
		}
	}

	if w.store != nil {
		_ = w.store.SavePushCheckpoint(&store.PushCheckpoint{
			Key:              CheckpointKey,
			LastPolledAt:     now,
			LastTransactedAt: latestTxAt,
			UpdatedAt:        now,
		})
	}

	if w.store == nil {
		return
	}
	pending, err := w.store.ListPushedTransactionsByStatus(TxStatusPending)
	if err != nil {
		return
	}
	sort.Slice(pending, func(i, j int) bool {
		return pending[i].MutatedAt < pending[j].MutatedAt
	})

	outletID, outletName := w.resolveOutletMeta()
	pushHadTransientErr := false
	unauthorizedHit := false

	for _, item := range pending {
		txTime, err := parseMutatedTime(item.MutatedAt)
		if err == nil {
			skew := now.Sub(txTime)
			if skew < 0 {
				skew = -skew
			}
			if skew > maxSkew {
				item.Status = TxStatusManualBacklog
				item.LastError = "melewati-batas-waktu"
				item.UpdatedAt = now
				_ = w.store.UpsertPushedTransaction(item)
				log.Printf("[push] tx=%s status=0 outcome=manual_backlog", item.TransactionID)
				continue
			}
		}

		// ASUMSI (payment-notification §11.6, belum dikunci lead): isi rawPayload aman (tanpa token/HP).
		rawPayload := map[string]any{
			"payment_type": "QRIS",
		}
		if outletID != "" {
			rawPayload["outlet_id"] = outletID
		}
		if outletName != "" {
			rawPayload["outlet_name"] = outletName
		}
		if meta, ok := metaByID[item.TransactionID]; ok {
			if meta.Status != "" {
				rawPayload["status"] = meta.Status
			}
			if meta.Source != "" {
				rawPayload["source"] = meta.Source
			}
		}

		httpStatus, sendErr := w.sendNotification(ctx, cfg, NotificationPayload{
			ProviderReference: item.TransactionID,
			Amount:            item.Amount,
			MutatedAt:         item.MutatedAt,
			RawPayload:        rawPayload,
		})

		item.Attempts++
		item.HTTPStatus = httpStatus
		item.UpdatedAt = now

		if sendErr == nil && httpStatus == http.StatusOK {
			pushedAt := now
			item.Status = TxStatusPushed
			item.LastError = ""
			item.PushedAt = &pushedAt
			_ = w.store.UpsertPushedTransaction(item)

			w.mu.Lock()
			pushTime := now
			w.lastPushSuccessAt = &pushTime
			w.consecutiveFailures = 0
			w.nextRetryAt = time.Time{}
			w.status = WorkerStatusOK
			w.lastErrorCode = ""
			w.mu.Unlock()
			log.Printf("[push] tx=%s status=200 outcome=pushed", item.TransactionID)
			continue
		}

		if sendErr == nil && httpStatus == http.StatusUnauthorized {
			item.LastError = "unauthorized"
			_ = w.store.UpsertPushedTransaction(item)
			w.mu.Lock()
			w.status = WorkerStatusUnauthorized
			w.lastErrorCode = "unauthorized"
			w.mu.Unlock()
			unauthorizedHit = true
			log.Printf("[push] tx=%s status=401 outcome=unauthorized_stop", item.TransactionID)
			break
		}

		if sendErr == nil && httpStatus >= 400 && httpStatus < 500 && httpStatus != http.StatusTooManyRequests {
			item.Status = TxStatusRejected
			item.LastError = fmt.Sprintf("ditolak-http-%d", httpStatus)
			_ = w.store.UpsertPushedTransaction(item)
			log.Printf("[push] tx=%s status=%d outcome=rejected", item.TransactionID, httpStatus)
			continue
		}

		// 429, 5xx, atau gangguan jaringan -> retry dengan backoff.
		errCode := "push-gagal-sementara"
		if sendErr == nil && httpStatus == http.StatusTooManyRequests {
			item.LastError = "rate-limit-429"
			errCode = "rate-limit"
		} else {
			item.LastError = "gagal-kirim-sementara"
		}
		_ = w.store.UpsertPushedTransaction(item)
		w.mu.Lock()
		w.consecutiveFailures++
		backoff := BackoffForAttempt(w.consecutiveFailures)
		w.nextRetryAt = now.Add(backoff)
		w.status = WorkerStatusError
		w.lastErrorCode = errCode
		w.mu.Unlock()
		pushHadTransientErr = true
		log.Printf("[push] tx=%s status=%d outcome=retry_backoff", item.TransactionID, httpStatus)
		break
	}

	if !unauthorizedHit && !pushHadTransientErr {
		w.mu.Lock()
		if w.lastPushSuccessAt != nil {
			w.status = WorkerStatusOK
		} else {
			w.status = WorkerStatusIdle
		}
		w.lastErrorCode = ""
		w.mu.Unlock()
	}
}

// Start menjalankan loop sensor push di goroutine sampai ctx dibatalkan.
// Tetap berjalan dalam mode standby walau awalnya disabled agar perubahan
// runtime lewat POST /ui/config aktif tanpa restart server (A2).
func (w *Worker) Start(ctx context.Context) {
	go func() {
		for {
			w.RunCycle(ctx)

			w.mu.RLock()
			interval := w.cfg.Interval
			if interval <= 0 {
				interval = DefaultInterval
			}
			w.mu.RUnlock()

			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-w.wakeCh:
				timer.Stop()
			case <-timer.C:
			}
		}
	}()
}
