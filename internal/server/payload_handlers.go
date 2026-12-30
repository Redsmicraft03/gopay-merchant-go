package server

import (
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"gopay-merchant-go/internal/auth"
	"gopay-merchant-go/internal/gobiz"
	"gopay-merchant-go/internal/match"
	"gopay-merchant-go/internal/mock"
	"gopay-merchant-go/internal/types"
)

// Enum status order untuk GET /status (PRD-kontrak-payload.md §5.2).
// ASUMSI (P2, belum dikunci lead): status lifecycle yang dilacak poller.
const (
	OrderStatusPending  = "PENDING"
	OrderStatusMatched  = "MATCHED"
	OrderStatusSettled  = "SETTLED"
	OrderStatusRejected = "REJECTED"
	OrderStatusExpired  = "EXPIRED"
)

// OrderStatusRecord adalah state status order yang dilacak poller.
// ASUMSI (P2, belum dikunci lead): updated_at adalah field usulan.
type OrderStatusRecord struct {
	OrderID       string  `json:"order_id"`
	Status        string  `json:"status"`
	TransactionID *string `json:"transaction_id"`
	Amount        *int64  `json:"amount"`
	TransactedAt  *string `json:"transacted_at"`
	MDRCocok      *bool   `json:"mdr_cocok"`
	Reason        *string `json:"reason"`
	UpdatedAt     string  `json:"updated_at"`
	GraceEndAt    string  `json:"-"`
}

// RecordOrderStatus menyimpan atau memperbarui status order di memori
// server. Status SETTLED tidak diturunkan kembali ke PENDING/EXPIRED/MATCHED.
func (s *Server) RecordOrderStatus(rec OrderStatusRecord) {
	if strings.TrimSpace(rec.OrderID) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.orderStatuses == nil {
		s.orderStatuses = make(map[string]OrderStatusRecord)
	}
	if existing, ok := s.orderStatuses[rec.OrderID]; ok {
		if existing.Status == OrderStatusSettled && rec.Status != OrderStatusSettled {
			return
		}
		if rec.GraceEndAt == "" {
			rec.GraceEndAt = existing.GraceEndAt
		}
	}
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	s.orderStatuses[rec.OrderID] = rec
}

func (s *Server) recordNotifiedPending(o NotifiedOrder) {
	s.mu.Lock()
	_, exists := s.orderStatuses[o.OrderID]
	s.mu.Unlock()
	if exists {
		return
	}
	reason := string(types.ReasonNoMatch)
	s.RecordOrderStatus(OrderStatusRecord{
		OrderID:   o.OrderID,
		Status:    OrderStatusPending,
		Reason:    &reason,
		UpdatedAt: o.ReceivedAt,
	})
}

func (s *Server) recordProposals(proposals []types.Proposal, decisions []types.AuditLogEntry) {
	for _, p := range proposals {
		mdrCocok := findMDRCocokForProposal(decisions, p.OrderID, p.TransactionID)
		updatedAt := p.MatchedAt
		if updatedAt == "" {
			updatedAt = time.Now().UTC().Format(time.RFC3339)
		}
		s.RecordOrderStatus(OrderStatusRecord{
			OrderID:       p.OrderID,
			Status:        OrderStatusMatched,
			TransactionID: types.StrPtr(p.TransactionID),
			Amount:        types.IntPtr(p.Amount),
			TransactedAt:  types.StrPtr(p.TransactedAt),
			MDRCocok:      mdrCocok,
			Reason:        types.StrPtr(string(types.ReasonExactAmount)),
			UpdatedAt:     updatedAt,
		})
	}
}

func findMDRCocokForProposal(decisions []types.AuditLogEntry, orderID, txID string) *bool {
	for _, d := range decisions {
		if d.OrderID != nil && *d.OrderID == orderID &&
			d.TransactionID != nil && *d.TransactionID == txID &&
			d.Decision == types.DecisionProposed {
			return d.MDRCocok
		}
	}
	return nil
}

type inquiryBody struct {
	OrderID       string `json:"order_id"`
	TotalSnapshot *int64 `json:"total_snapshot"`
	Price         *int64 `json:"price"`
	Fee           *int64 `json:"fee"`
	MDR           *int64 `json:"mdr"`
	CreatedAt     string `json:"created_at"`
	ExpiryAt      string `json:"expiry_at"`
	GraceEndAt    string `json:"grace_end_at"`
	Status        string `json:"status"`
}

func parseRFC3339Time(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func bestNoMatchDecision(decisions []types.AuditLogEntry) (types.Reason, *bool) {
	priority := []types.Reason{
		types.ReasonMDRMismatch,
		types.ReasonAlreadyClaimed,
		types.ReasonExpired,
		types.ReasonOutOfWindow,
		types.ReasonAmountMismatch,
	}
	for _, target := range priority {
		for _, d := range decisions {
			if d.Reason == target {
				return target, d.MDRCocok
			}
		}
	}
	return types.ReasonNoMatch, nil
}

// handleInquiry adalah endpoint POST /inquiry (sinkron):
// backend mengirim order dengan nominal opaque; poller mengecek mutasi
// dan menjawab hasil match langsung. Menerima status PENDING maupun
// EXPIRED (dalam masa tenggang created_at <= transacted_at <= grace_end_at).
// ASUMSI (P1 & P3, belum dikunci lead): method/path/auth.
func (s *Server) handleInquiry(c fiber.Ctx) error {
	token := s.cfg.PollerInternalToken
	if token == "" {
		return c.Status(500).JSON(fiber.Map{
			"error":  "konfigurasi-tidak-valid",
			"detail": "POLLER_INTERNAL_TOKEN belum di-set; endpoint inquiry tidak aktif.",
		})
	}
	if c.Get("Authorization") != "Bearer "+token {
		return c.Status(401).JSON(fiber.Map{
			"error":  "unauthorized",
			"detail": "Token internal tidak valid.",
		})
	}

	var body inquiryBody
	if err := c.Bind().JSON(&body); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "Body harus JSON."})
	}
	if strings.TrimSpace(body.OrderID) == "" {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "order_id wajib diisi."})
	}
	if body.TotalSnapshot == nil {
		return c.Status(400).JSON(fiber.Map{
			"error":  "input-tidak-valid",
			"detail": "total_snapshot wajib diisi.",
		})
	}
	if *body.TotalSnapshot < 0 {
		return c.Status(400).JSON(fiber.Map{
			"error":  "input-tidak-valid",
			"detail": "total_snapshot tidak boleh negatif.",
		})
	}
	// A3: nominal diperlakukan opaque; price/fee/mdr opsional dan tidak
	// divalidasi ulang terhadap rentang 199..1999 atau rumus turunan.
	if (body.Price != nil && *body.Price < 0) || (body.Fee != nil && *body.Fee < 0) || (body.MDR != nil && *body.MDR < 0) {
		return c.Status(400).JSON(fiber.Map{
			"error":  "input-tidak-valid",
			"detail": "price, fee, dan mdr (bila dikirim) tidak boleh negatif.",
		})
	}
	if body.Status != OrderStatusPending && body.Status != OrderStatusExpired {
		return c.Status(400).JSON(fiber.Map{
			"error":  "input-tidak-valid",
			"detail": "status harus PENDING atau EXPIRED.",
		})
	}
	createdAt, err := parseRFC3339Time(body.CreatedAt)
	if err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "created_at wajib RFC3339 valid."})
	}
	if _, err := parseRFC3339Time(body.ExpiryAt); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "expiry_at wajib RFC3339 valid."})
	}
	graceEnd, err := parseRFC3339Time(body.GraceEndAt)
	if err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "grace_end_at wajib RFC3339 valid."})
	}
	if graceEnd.Before(createdAt) {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "grace_end_at tidak boleh sebelum created_at."})
	}

	source, err := gobiz.ResolveSource(s.cfg.Source)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "konfigurasi-tidak-valid"})
	}

	var mutations []types.Mutasi
	if source == gobiz.SourceGobiz {
		muts, _, err := s.cfg.Gobiz.FetchTransactionsDetailed(c.Context(), gobiz.FetchOptions{
			StartTime: body.CreatedAt,
			EndTime:   body.GraceEndAt,
		})
		if err != nil {
			code := "sumber-gobiz-error"
			httpStatus := 0
			var ge *gobiz.Error
			if errors.As(err, &ge) {
				code = string(ge.Code)
				httpStatus = ge.HTTPStatus
			}
			return c.Status(500).JSON(fiber.Map{
				"error":             "sumber-gobiz-error",
				"gobiz_code":        code,
				"gobiz_http_status": httpStatus,
			})
		}
		mutations = muts
	} else {
		raw, err := mock.LoadMutationsRaw(s.cfg.DataDir)
		if err != nil {
			return c.Status(500).JSON(fiber.Map{"error": "sumber-mock-error"})
		}
		for _, r := range raw {
			if mu, ok := mutasiDariRaw(r); ok {
				mutations = append(mutations, mu)
			}
		}
	}

	// /inquiry sudah memvalidasi status PENDING/EXPIRED di atas; match.MatchOrders
	// hanya mengevaluasi order dengan Status PENDING, sehingga kita teruskan
	// sebagai PENDING agar evaluasi jendela created_at <= transacted_at <= grace_end_at
	// tetap berlaku untuk order EXPIRED dalam masa tenggang.
	order := types.OrderPending{
		OrderID:       body.OrderID,
		TotalSnapshot: *body.TotalSnapshot,
		CreatedAt:     body.CreatedAt,
		ExpiryAt:      body.ExpiryAt,
		GraceEndAt:    body.GraceEndAt,
		Status:        OrderStatusPending,
	}

	s.mu.Lock()
	claimedCopy := make(map[string]bool, len(s.claimed))
	for k, v := range s.claimed {
		claimedCopy[k] = v
	}
	s.mu.Unlock()

	result := match.MatchOrders([]types.OrderPending{order}, mutations, claimedCopy, match.MatchOptions{})
	s.pushAudit(result.Decisions)

	checkedAt := time.Now().UTC().Format(time.RFC3339)
	if len(result.Proposals) > 0 {
		p := result.Proposals[0]
		mdrCocok := findMDRCocokForProposal(result.Decisions, p.OrderID, p.TransactionID)
		if mdrCocok == nil {
			mdrCocok = types.BoolPtr(true)
		}
		s.RecordOrderStatus(OrderStatusRecord{
			OrderID:       p.OrderID,
			Status:        OrderStatusMatched,
			TransactionID: types.StrPtr(p.TransactionID),
			Amount:        types.IntPtr(p.Amount),
			TransactedAt:  types.StrPtr(p.TransactedAt),
			MDRCocok:      mdrCocok,
			Reason:        types.StrPtr(string(types.ReasonExactAmount)),
			UpdatedAt:     checkedAt,
			GraceEndAt:    body.GraceEndAt,
		})
		return c.JSON(fiber.Map{
			"order_id":       p.OrderID,
			"matched":        true,
			"transaction_id": p.TransactionID,
			"amount":         p.Amount,
			"transacted_at":  p.TransactedAt,
			"mdr_cocok":      mdrCocok,
			"reason":         string(types.ReasonExactAmount),
			"checked_at":     checkedAt,
		})
	}

	reason, mdrCocok := bestNoMatchDecision(result.Decisions)
	orderStatus := OrderStatusPending
	if body.Status == OrderStatusExpired || time.Now().UTC().After(graceEnd) {
		orderStatus = OrderStatusExpired
		if reason == types.ReasonNoMatch {
			reason = types.ReasonExpired
		}
	}
	s.RecordOrderStatus(OrderStatusRecord{
		OrderID:    body.OrderID,
		Status:     orderStatus,
		MDRCocok:   mdrCocok,
		Reason:     types.StrPtr(string(reason)),
		UpdatedAt:  checkedAt,
		GraceEndAt: body.GraceEndAt,
	})
	return c.JSON(fiber.Map{
		"order_id":       body.OrderID,
		"matched":        false,
		"transaction_id": nil,
		"amount":         nil,
		"transacted_at":  nil,
		"mdr_cocok":      mdrCocok,
		"reason":         string(reason),
		"checked_at":     checkedAt,
	})
}

// handleStatus adalah endpoint GET /status?order_id=<id>:
// memeriksa status kecocokan order dari poller (BUKAN status kredit saldo).
// Auth: Bearer POLLER_INTERNAL_TOKEN (mesin) atau sesi login (dashboard).
// ASUMSI (P2, belum dikunci lead): endpoint check status milik poller.
func (s *Server) handleStatus(c fiber.Ctx) error {
	if authHeader := strings.TrimSpace(c.Get("Authorization")); authHeader != "" {
		token := s.cfg.PollerInternalToken
		if token == "" || authHeader != "Bearer "+token {
			return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
		}
	} else {
		if _, _, err := s.auth.ValidateSession(c.Cookies(auth.CookieName)); err != nil {
			return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
		}
	}

	orderID := strings.TrimSpace(c.Query("order_id"))
	if orderID == "" {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "order_id wajib diisi."})
	}
	txFilter := strings.TrimSpace(c.Query("transaction_id"))

	s.mu.Lock()
	rec, found := s.orderStatuses[orderID]
	s.mu.Unlock()

	if !found && s.store != nil {
		if claims, err := s.store.ListClaims(); err == nil {
			for _, cl := range claims {
				if cl.OrderID == orderID {
					rec = OrderStatusRecord{
						OrderID:       orderID,
						Status:        OrderStatusMatched,
						TransactionID: types.StrPtr(cl.TransactionID),
						Reason:        types.StrPtr(string(types.ReasonExactAmount)),
						UpdatedAt:     cl.ClaimedAt,
					}
					found = true
					break
				}
			}
		}
	}

	if !found {
		return c.Status(404).JSON(fiber.Map{"error": "not-found", "detail": "Order tidak ditemukan."})
	}
	if txFilter != "" && (rec.TransactionID == nil || *rec.TransactionID != txFilter) {
		return c.Status(404).JSON(fiber.Map{"error": "not-found", "detail": "Order tidak ditemukan."})
	}

	if rec.Status == OrderStatusPending && rec.GraceEndAt != "" {
		if graceEnd, err := parseRFC3339Time(rec.GraceEndAt); err == nil && time.Now().UTC().After(graceEnd) {
			rec.Status = OrderStatusExpired
			rec.Reason = types.StrPtr(string(types.ReasonExpired))
		}
	}

	return c.JSON(rec)
}
