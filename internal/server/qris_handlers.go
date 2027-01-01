package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"gopay-merchant-go/internal/qris"
	"gopay-merchant-go/internal/store"
)

// Status lifecycle record QRIS dinamis (docs/contracts/qris-dynamic.md).
const (
	DynamicQRStatusActive    = "ACTIVE"
	DynamicQRStatusExpired   = "EXPIRED"
	DynamicQRStatusCancelled = "CANCELLED"

	maxOrderIDLen = 128
)

type createDynamicQRRequest struct {
	OrderID   string `json:"order_id"`
	Amount    *int64 `json:"amount"`
	ExpiresAt string `json:"expires_at"`
}

type dynamicQRStatusResponse struct {
	Reference   string  `json:"reference"`
	OrderID     string  `json:"order_id"`
	Amount      int64   `json:"amount"`
	Status      string  `json:"status"`
	ExpiresAt   string  `json:"expires_at"`
	CreatedAt   string  `json:"created_at"`
	CancelledAt *string `json:"cancelled_at,omitempty"`
}

func qrisError(c fiber.Ctx, httpStatus int, errSlug, code, message string) error {
	return c.Status(httpStatus).JSON(fiber.Map{
		"error":   errSlug,
		"code":    code,
		"message": message,
	})
}

func (s *Server) nowUTC() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) requireQRISAuth(c fiber.Ctx) (bool, error) {
	token := strings.TrimSpace(s.cfg.QRISDynamicToken)
	if token == "" {
		return false, qrisError(c, fiber.StatusInternalServerError, "konfigurasi-tidak-valid", "QRIS_NOT_CONFIGURED", "QRIS_DYNAMIC_TOKEN belum di-set di server.")
	}
	expected := "Bearer " + token
	got := c.Get("Authorization")
	if len(got) != len(expected) || subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
		return false, qrisError(c, fiber.StatusUnauthorized, "unauthorized", "UNAUTHORIZED", "Token QRIS dinamis tidak valid.")
	}
	return true, nil
}

func newQRISReference() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "qris_" + hex.EncodeToString(b[:]), nil
}

func toDynamicQRStatusResponse(qr *store.DynamicQR) dynamicQRStatusResponse {
	resp := dynamicQRStatusResponse{
		Reference: qr.Reference,
		OrderID:   qr.OrderID,
		Amount:    qr.Amount,
		Status:    qr.Status,
		ExpiresAt: qr.ExpiresAt.UTC().Format(time.RFC3339),
		CreatedAt: qr.CreatedAt.UTC().Format(time.RFC3339),
	}
	if qr.CancelledAt != nil {
		ts := qr.CancelledAt.UTC().Format(time.RFC3339)
		resp.CancelledAt = &ts
	}
	return resp
}

// handleCreateDynamicQR adalah endpoint POST /qris/dynamic.
// Mengonversi QRIS_STATIC_PAYLOAD menjadi QRIS dinamis EMVCo dengan nominal
// opaque dari backend. Tidak memanggil route GoBiz tambahan.
func (s *Server) handleCreateDynamicQR(c fiber.Ctx) error {
	if ok, err := s.requireQRISAuth(c); !ok {
		return err
	}
	staticPayload := strings.TrimSpace(s.cfg.QRISStaticPayload)
	if staticPayload == "" {
		return qrisError(c, fiber.StatusServiceUnavailable, "qris-tidak-tersedia", "QRIS_NOT_CONFIGURED", "QRIS_STATIC_PAYLOAD belum di-set di server.")
	}
	if _, err := qris.ValidatePayload(staticPayload); err != nil {
		return qrisError(c, fiber.StatusServiceUnavailable, "qris-tidak-tersedia", "QRIS_NOT_CONFIGURED", "QRIS_STATIC_PAYLOAD tidak valid.")
	}

	var body createDynamicQRRequest
	if err := c.Bind().JSON(&body); err != nil {
		return qrisError(c, fiber.StatusBadRequest, "input-tidak-valid", "INVALID_REQUEST", "Body harus JSON yang valid.")
	}
	orderID := strings.TrimSpace(body.OrderID)
	if orderID == "" || len(orderID) > maxOrderIDLen {
		return qrisError(c, fiber.StatusBadRequest, "input-tidak-valid", "INVALID_ORDER_ID", "order_id wajib diisi dan maksimal 128 karakter.")
	}
	if body.Amount == nil || *body.Amount <= 0 || len(strconv.FormatInt(*body.Amount, 10)) > qris.MaxAmountDigits {
		return qrisError(c, fiber.StatusBadRequest, "input-tidak-valid", "INVALID_AMOUNT", "amount harus integer rupiah lebih dari 0 dan maksimal 13 digit.")
	}
	amount := *body.Amount

	expiresAtRaw := strings.TrimSpace(body.ExpiresAt)
	if expiresAtRaw == "" {
		return qrisError(c, fiber.StatusBadRequest, "input-tidak-valid", "INVALID_EXPIRES_AT", "expires_at wajib diisi dengan format RFC3339.")
	}
	expiresAt, err := parseRFC3339Time(expiresAtRaw)
	if err != nil {
		return qrisError(c, fiber.StatusBadRequest, "input-tidak-valid", "INVALID_EXPIRES_AT", "expires_at wajib timestamp RFC3339 yang valid.")
	}
	expiresAt = expiresAt.UTC()

	now := s.nowUTC()
	effectiveExpiresAt := expiresAt
	if s.cfg.QRISDynamicMaxTTLSeconds > 0 {
		maxExp := now.Add(time.Duration(s.cfg.QRISDynamicMaxTTLSeconds) * time.Second)
		if effectiveExpiresAt.After(maxExp) {
			effectiveExpiresAt = maxExp
		}
	}

	s.qrisMu.Lock()
	defer s.qrisMu.Unlock()

	var existing *store.DynamicQR
	if s.store != nil {
		existing, err = s.store.GetDynamicQRByOrderID(orderID)
		if err != nil {
			return qrisError(c, fiber.StatusInternalServerError, "store-error", "STORE_ERROR", "Gagal membaca data QRIS dinamis.")
		}
	}

	if existing != nil {
		if existing.Amount != amount {
			return qrisError(c, fiber.StatusConflict, "konflik-order", "ORDER_AMOUNT_CONFLICT", "order_id sudah tercatat dengan nominal berbeda.")
		}
		if existing.Status == DynamicQRStatusCancelled {
			return qrisError(c, fiber.StatusConflict, "order-dibatalkan", "QR_CANCELLED", "QR untuk order_id ini sudah dibatalkan.")
		}
		if existing.Status == DynamicQRStatusActive && existing.ExpiresAt.After(now) {
			return c.JSON(fiber.Map{
				"payload":    existing.Payload,
				"reference":  existing.Reference,
				"expires_at": existing.ExpiresAt.UTC().Format(time.RFC3339),
			})
		}
		// Record lama sudah kedaluwarsa.
		if !expiresAt.After(now) {
			if existing.Status != DynamicQRStatusExpired && s.store != nil {
				existing.Status = DynamicQRStatusExpired
				existing.UpdatedAt = now
				_ = s.store.UpsertDynamicQR(existing)
			}
			return qrisError(c, fiber.StatusGone, "qr-kedaluwarsa", "QR_EXPIRED", "QR untuk order_id ini sudah kedaluwarsa.")
		}
	} else if !expiresAt.After(now) {
		return qrisError(c, fiber.StatusBadRequest, "input-tidak-valid", "EXPIRES_AT_IN_PAST", "expires_at harus berada di masa depan.")
	}

	payload, err := qris.BuildDynamicPayload(staticPayload, amount)
	if err != nil {
		return qrisError(c, fiber.StatusServiceUnavailable, "qris-tidak-tersedia", "QRIS_NOT_CONFIGURED", "Gagal membentuk payload QRIS dinamis.")
	}
	reference, err := newQRISReference()
	if err != nil {
		return qrisError(c, fiber.StatusInternalServerError, "internal-error", "INTERNAL_ERROR", "Gagal membuat referensi QRIS dinamis.")
	}

	rec := &store.DynamicQR{
		OrderID:   orderID,
		Reference: reference,
		Amount:    amount,
		Payload:   payload,
		Status:    DynamicQRStatusActive,
		ExpiresAt: effectiveExpiresAt,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if s.store != nil {
		if err := s.store.UpsertDynamicQR(rec); err != nil {
			return qrisError(c, fiber.StatusInternalServerError, "store-error", "STORE_ERROR", "Gagal menyimpan data QRIS dinamis.")
		}
	}

	// Hanya log metadata — JANGAN pernah log payload QRIS atau token.
	log.Printf("[qris] created order_id=%s reference=%s amount=%d expires_at=%s", orderID, reference, amount, effectiveExpiresAt.UTC().Format(time.RFC3339))
	return c.JSON(fiber.Map{
		"payload":    payload,
		"reference":  reference,
		"expires_at": effectiveExpiresAt.UTC().Format(time.RFC3339),
	})
}

// handleGetDynamicQR adalah endpoint GET /qris/dynamic/:reference.
func (s *Server) handleGetDynamicQR(c fiber.Ctx) error {
	if ok, err := s.requireQRISAuth(c); !ok {
		return err
	}
	reference := strings.TrimSpace(c.Params("reference"))
	if reference == "" || s.store == nil {
		return qrisError(c, fiber.StatusNotFound, "not-found", "QR_NOT_FOUND", "Referensi QR tidak ditemukan.")
	}

	s.qrisMu.Lock()
	defer s.qrisMu.Unlock()

	qr, err := s.store.GetDynamicQRByReference(reference)
	if err != nil {
		return qrisError(c, fiber.StatusInternalServerError, "store-error", "STORE_ERROR", "Gagal membaca data QRIS dinamis.")
	}
	if qr == nil {
		return qrisError(c, fiber.StatusNotFound, "not-found", "QR_NOT_FOUND", "Referensi QR tidak ditemukan.")
	}
	now := s.nowUTC()
	if qr.Status == DynamicQRStatusActive && !qr.ExpiresAt.After(now) {
		qr.Status = DynamicQRStatusExpired
		qr.UpdatedAt = now
		_ = s.store.UpsertDynamicQR(qr)
	}
	return c.JSON(toDynamicQRStatusResponse(qr))
}

// handleCancelDynamicQR adalah endpoint POST /qris/dynamic/:reference/cancel.
func (s *Server) handleCancelDynamicQR(c fiber.Ctx) error {
	if ok, err := s.requireQRISAuth(c); !ok {
		return err
	}
	reference := strings.TrimSpace(c.Params("reference"))
	if reference == "" || s.store == nil {
		return qrisError(c, fiber.StatusNotFound, "not-found", "QR_NOT_FOUND", "Referensi QR tidak ditemukan.")
	}

	s.qrisMu.Lock()
	defer s.qrisMu.Unlock()

	qr, err := s.store.GetDynamicQRByReference(reference)
	if err != nil {
		return qrisError(c, fiber.StatusInternalServerError, "store-error", "STORE_ERROR", "Gagal membaca data QRIS dinamis.")
	}
	if qr == nil {
		return qrisError(c, fiber.StatusNotFound, "not-found", "QR_NOT_FOUND", "Referensi QR tidak ditemukan.")
	}
	if qr.Status == DynamicQRStatusCancelled {
		return c.JSON(toDynamicQRStatusResponse(qr))
	}
	now := s.nowUTC()
	if qr.Status == DynamicQRStatusExpired || !qr.ExpiresAt.After(now) {
		if qr.Status != DynamicQRStatusExpired {
			qr.Status = DynamicQRStatusExpired
			qr.UpdatedAt = now
			_ = s.store.UpsertDynamicQR(qr)
		}
		return qrisError(c, fiber.StatusConflict, "qr-kedaluwarsa", "QR_EXPIRED", "QR sudah kedaluwarsa dan tidak bisa dibatalkan.")
	}
	qr.Status = DynamicQRStatusCancelled
	qr.CancelledAt = &now
	qr.UpdatedAt = now
	if err := s.store.UpsertDynamicQR(qr); err != nil {
		return qrisError(c, fiber.StatusInternalServerError, "store-error", "STORE_ERROR", "Gagal membatalkan QRIS dinamis.")
	}
	log.Printf("[qris] cancelled reference=%s order_id=%s", qr.Reference, qr.OrderID)
	return c.JSON(toDynamicQRStatusResponse(qr))
}
