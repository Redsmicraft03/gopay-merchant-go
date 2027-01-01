// Package config membaca konfigurasi dari environment. File .env
// di folder kerja dimuat oleh masing-masing binary (cmd/server,
// cmd/wire, cmd/login) lewat godotenv sebelum config dibaca;
// env yang sudah di-set manual tetap menang.
//
// Nilai default dipertahankan dari versi TypeScript, kecuali:
//   - POLLER_DB_PATH (SQLite TS) DIHAPUS, diganti DATABASE_URL
//     (Postgres GORM). Lihat README bagian "Yang berubah dari TS".
//   - POLLER_INTERNAL_TOKEN tetap untuk POST /mdr/reserve.
//   - BRIDGE_INTERNAL_TOKEN tetap untuk wire (bukan di sini, dibaca
//     cmd/wire langsung dari env).
package config

import (
	"os"
	"strconv"
	"strings"
	"time"

	"gopay-merchant-go/internal/gobiz"
	"gopay-merchant-go/internal/mock"
)

// ServerConfig adalah konfigurasi server poller Fiber.
type ServerConfig struct {
	Port                int
	PollIntervalMs      int64
	DataDir             string
	PollEnabled         bool
	Source              string // Nilai mentah SOURCE (divalidasi di server).
	Gobiz               gobiz.Config
	PollerInternalToken string
	MDRDurationMs       int64
	DatabaseURL         string
	UIPath              string
	// --- User system (desain §2–§11, handoff BA §3–§4) ---
	// SessionTTL: masa sesi login. Default 12 jam (ASUMSI Q2, belum
	// dikunci lead: sliding, maks 7 hari — maks diatur auth.Service).
	SessionTTL time.Duration
	// SessionCookieSecure: cookie sesi Secure. Default false (HTTP
	// localhost); WAJIB true di production HTTPS.
	SessionCookieSecure bool
	// AppURL: origin dashboard sendiri (untuk pengecualian step-up).
	// Default http://127.0.0.1:3101 (ASUMSI Q11: nilai production
	// belum dikunci lead).
	AppURL string
	// NotifyPushToken: token server-ke-server untuk POST /notify-order.
	// Kosong -> endpoint mati 500 (pola yang sama dengan
	// POLLER_INTERNAL_TOKEN).
	NotifyPushToken string
	// --- Push notification (docs/contracts/payment-notification.md A2, B8) ---
	// ASUMSI (payment-notification §11.1, belum dikunci lead): nama env
	// runtime config untuk sensor push.
	PushEnabled          bool
	PushBackendBaseURL   string
	PushDeviceToken      string
	PushIntervalMs       int64
	PushMaxSkewSeconds   int64
	MutationsRequireAuth bool
	// --- QRIS Dinamis EMVCo static-to-dynamic (docs/contracts/qris-dynamic.md) ---
	QRISStaticPayload        string // Tidak pernah dikirim ke response/log.
	QRISDynamicToken         string // Token mesin Bearer khusus endpoint /qris/dynamic*.
	QRISDynamicMaxTTLSeconds int64
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int64) int64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// envDuration membaca durasi Go ("12h", "30m"). Kosong / tidak valid
// -> default.
func envDuration(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// LoadServerConfig membaca konfigurasi server dari env.
func LoadServerConfig() ServerConfig {
	return ServerConfig{
		Port:                int(envInt("PORT", 3101)),
		PollIntervalMs:      envInt("POLL_INTERVAL_MS", 60_000),
		DataDir:             mock.DataDir(),
		PollEnabled:         strings.TrimSpace(os.Getenv("POLL_ENABLED")) == "true",
		Source:              os.Getenv("SOURCE"),
		Gobiz:               gobiz.ConfigFromEnv(),
		PollerInternalToken: os.Getenv("POLLER_INTERNAL_TOKEN"),
		MDRDurationMs:       envInt("POLLER_MDR_DURATION_MS", 900_000),
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		UIPath:              envOr("UI_PATH", "web/ui.html"),
		// ASUMSI (Q2, belum dikunci lead): sesi 12 jam.
		SessionTTL:               envDuration("SESSION_TTL", 12*time.Hour),
		SessionCookieSecure:      strings.TrimSpace(os.Getenv("SESSION_COOKIE_SECURE")) == "true",
		AppURL:                   envOr("APP_URL", "http://127.0.0.1:3101"),
		NotifyPushToken:          os.Getenv("NOTIFY_PUSH_TOKEN"),
		PushEnabled:              strings.TrimSpace(os.Getenv("PUSH_ENABLED")) == "true",
		PushBackendBaseURL:       envOr("PUSH_BACKEND_BASE_URL", envOr("BACKEND_BASE_URL", "http://localhost:8080")),
		PushDeviceToken:          strings.TrimSpace(os.Getenv("PUSH_DEVICE_TOKEN")),
		PushIntervalMs:           envInt("PUSH_INTERVAL_MS", 3000),
		PushMaxSkewSeconds:       envInt("PUSH_MAX_SKEW_SECONDS", 300),
		MutationsRequireAuth:     strings.TrimSpace(os.Getenv("MUTATIONS_REQUIRE_AUTH")) == "true",
		QRISStaticPayload:        strings.TrimSpace(os.Getenv("QRIS_STATIC_PAYLOAD")),
		QRISDynamicToken:         strings.TrimSpace(os.Getenv("QRIS_DYNAMIC_TOKEN")),
		QRISDynamicMaxTTLSeconds: envInt("QRIS_DYNAMIC_MAX_TTL_SECONDS", 86400),
	}
}

// SessionFileExists mengembalikan true bila file sesi GoBiz ada.
func SessionFileExists(cfg gobiz.Config) bool {
	_, err := os.Stat(cfg.SessionFile)
	return err == nil
}
