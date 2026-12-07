// Package auth adalah service user system gopay-merchant-go
// (desain §2–§11, handoff BA §3–§4).
//
// Aturan yang dikunci:
//   - Password hanya sebagai hash bcrypt; tidak ada password default.
//   - Token sesi 32 byte crypto/rand; yang disimpan di store adalah
//     hash SHA-256-nya, yang ke browser adalah token aslinya lewat
//     cookie HttpOnly SameSite=Lax Path=/.
//   - Pesan gagal login selalu generik ("username atau password
//     salah") — tidak membocorkan apakah username ada, password
//     salah, atau user di-disable.
//   - Rate limit login: 5 gagal / 15 menit per (username + IP)
//     (ASUMSI Q8, belum dikunci lead) -> 429.
//   - Masa sesi: 12 jam sliding, maks 7 hari (ASUMSI Q2, belum
//     dikunci lead).
//   - Step-up: token 10 menit terikat sesi itu saja (ASUMSI Q12,
//     belum dikunci lead).
//   - Bila DATABASE_URL kosong (MemoryStore), user + sesi hilang
//     saat restart — sama seperti klaim.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"gopay-merchant-go/internal/store"
)

// Pesan / error yang dikunci kontrak (dipakai handler HTTP).
const (
	// GenericLoginError adalah SATU-SATUNYA pesan gagal login/konfirmasi.
	GenericLoginError = "username atau password salah"
	// RateLimitError adalah pesan 429 rate limit login/konfirmasi.
	RateLimitError = "terlalu banyak percobaan, coba lagi nanti"
	// StepUpRequiredError adalah pesan 401 bila action butuh step-up.
	StepUpRequiredError = "konfirmasi password diperlukan"
)

// CookieName adalah nama cookie sesi login.
const CookieName = "gopay_session"

var (
	// ErrInvalidCredentials berarti login/konfirmasi gagal (generik).
	ErrInvalidCredentials = errors.New(GenericLoginError)
	// ErrRateLimited berarti rate limit tercapai.
	ErrRateLimited = errors.New(RateLimitError)
	// ErrUserExists berarti username sudah dipakai.
	ErrUserExists = errors.New("username sudah ada")
	// ErrUserNotFound berarti user tidak ada.
	ErrUserNotFound = errors.New("user tidak ditemukan")
	// ErrValidation berarti input tidak valid (detail di pesan).
	ErrValidation = errors.New("input tidak valid")
	// ErrCannotDisableSelf berarti admin mencoba menonaktifkan diri sendiri.
	ErrCannotDisableSelf = errors.New("tidak bisa menonaktifkan diri sendiri")
	// ErrCannotDisableLastAdmin berarti target adalah admin terakhir yang aktif.
	ErrCannotDisableLastAdmin = errors.New("tidak bisa menonaktifkan admin terakhir")
	// ErrSessionInvalid berarti sesi tidak ada / kedaluwarsa.
	ErrSessionInvalid = errors.New("unauthorized")
)

// Nilai default (ASUMSI — belum dikunci lead, lihat Q2/Q8/Q12).
const (
	// ASUMSI (Q2, belum dikunci lead): sesi 12 jam, sliding.
	DefaultSessionTTL = 12 * time.Hour
	// ASUMSI (Q2, belum dikunci lead): umur sesi maks 7 hari sejak dibuat.
	DefaultSessionMaxAge = 7 * 24 * time.Hour
	// ASUMSI (Q8, belum dikunci lead): 5 gagal per 15 menit.
	DefaultRateLimitMax    = 5
	DefaultRateLimitWindow = 15 * time.Minute
	// ASUMSI (Q12, belum dikunci lead): token step-up 10 menit.
	DefaultStepUpTTL = 10 * time.Minute
)

// Config adalah konfigurasi service auth.
type Config struct {
	SessionTTL      time.Duration // 0 -> DefaultSessionTTL (ASUMSI Q2).
	SessionMaxAge   time.Duration // 0 -> DefaultSessionMaxAge (ASUMSI Q2).
	CookieSecure    bool          // Secure cookie; default false (HTTP localhost).
	AppURL          string        // Origin dashboard (ASUMSI Q11); "" -> default.
	StepUpTTL       time.Duration // 0 -> DefaultStepUpTTL (ASUMSI Q12).
	RateLimitMax    int           // 0 -> DefaultRateLimitMax (ASUMSI Q8).
	RateLimitWindow time.Duration // 0 -> DefaultRateLimitWindow (ASUMSI Q8).
}

// stepUpEntry adalah token step-up yang masih berlaku (hanya hash
// yang disimpan, tidak pernah token plaintext).
type stepUpEntry struct {
	UserID    string
	TokenHash string
	ExpiresAt time.Time
}

// Service adalah service auth: user, sesi, rate limit, step-up.
type Service struct {
	store store.Store
	cfg   Config

	mu       sync.Mutex
	failures map[string][]time.Time // kunci "username|ip" -> waktu gagal.
	stepUps  map[string]stepUpEntry // kunci id sesi (SHA-256 token) -> step-up.
}

// NewService membuat Service. Nilai nol di Config diganti default.
func NewService(st store.Store, cfg Config) *Service {
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultSessionTTL
	}
	if cfg.SessionMaxAge <= 0 {
		cfg.SessionMaxAge = DefaultSessionMaxAge
	}
	if cfg.StepUpTTL <= 0 {
		cfg.StepUpTTL = DefaultStepUpTTL
	}
	if cfg.RateLimitMax <= 0 {
		cfg.RateLimitMax = DefaultRateLimitMax
	}
	if cfg.RateLimitWindow <= 0 {
		cfg.RateLimitWindow = DefaultRateLimitWindow
	}
	if strings.TrimSpace(cfg.AppURL) == "" {
		// ASUMSI (Q11, belum dikunci lead): origin dashboard default.
		cfg.AppURL = "http://127.0.0.1:3101"
	}
	return &Service{store: st, cfg: cfg, failures: make(map[string][]time.Time), stepUps: make(map[string]stepUpEntry)}
}

// Config mengembalikan konfigurasi efektif service (untuk handler).
func (s *Service) Config() Config { return s.cfg }

// HashPassword membuat hash bcrypt dari password (cost default Go).
func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// checkPassword membandingkan password dengan hash bcrypt.
func checkPassword(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// newUUIDv4 membuat UUID v4 acak (untuk id user).
func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return string([]byte{
		hexDigit(b[0] >> 4), hexDigit(b[0] & 0x0f), hexDigit(b[1] >> 4), hexDigit(b[1] & 0x0f),
		hexDigit(b[2] >> 4), hexDigit(b[2] & 0x0f), hexDigit(b[3] >> 4), hexDigit(b[3] & 0x0f),
		'-',
		hexDigit(b[4] >> 4), hexDigit(b[4] & 0x0f), hexDigit(b[5] >> 4), hexDigit(b[5] & 0x0f),
		'-',
		hexDigit(b[6] >> 4), hexDigit(b[6] & 0x0f), hexDigit(b[7] >> 4), hexDigit(b[7] & 0x0f),
		'-',
		hexDigit(b[8] >> 4), hexDigit(b[8] & 0x0f), hexDigit(b[9] >> 4), hexDigit(b[9] & 0x0f),
		'-',
		hexDigit(b[10] >> 4), hexDigit(b[10] & 0x0f), hexDigit(b[11] >> 4), hexDigit(b[11] & 0x0f),
		hexDigit(b[12] >> 4), hexDigit(b[12] & 0x0f), hexDigit(b[13] >> 4), hexDigit(b[13] & 0x0f),
		hexDigit(b[14] >> 4), hexDigit(b[14] & 0x0f), hexDigit(b[15] >> 4), hexDigit(b[15] & 0x0f),
	})
}

func hexDigit(v byte) byte {
	if v < 10 {
		return '0' + v
	}
	return 'a' + v - 10
}

// newSessionToken membuat token sesi acak (32 byte) + id-nya
// (SHA-256 hex dari token; yang disimpan di store hanya id ini).
func newSessionToken() (token, id string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b[:])
	sum := sha256.Sum256([]byte(token))
	id = hex.EncodeToString(sum[:])
	return token, id, nil
}

// sessionIDFromToken menghitung id sesi dari token cookie.
func sessionIDFromToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// normalizeUsername: lowercase + trim (username disimpan lowercase).
func normalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

// validRole memeriksa role admin/viewer.
func validRole(role string) bool {
	return role == "admin" || role == "viewer"
}

// CreateUser membuat user baru. Username disimpan lowercase.
// Password min 8 karakter. Role harus admin/viewer.
func (s *Service) CreateUser(username, password, role string) (*store.User, error) {
	username = normalizeUsername(username)
	if username == "" {
		return nil, errors.New("username tidak boleh kosong")
	}
	if len(password) < 8 {
		return nil, errors.New("password minimal 8 karakter")
	}
	if !validRole(role) {
		return nil, errors.New("role harus admin atau viewer")
	}
	existing, err := s.store.GetUserByUsername(username)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, ErrUserExists
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	user := &store.User{
		ID:           newUUIDv4(),
		Username:     username,
		PasswordHash: hash,
		Role:         role,
		Disabled:     false,
		CreatedAt:    now,
	}
	if err := s.store.CreateUser(user); err != nil {
		if errors.Is(err, store.ErrUserExists) {
			return nil, ErrUserExists
		}
		return nil, err
	}
	return user, nil
}

// ListUsers mengembalikan semua user (termasuk hash — handler yang
// membuang hash sebelum dikirim ke client).
func (s *Service) ListUsers() ([]*store.User, error) {
	return s.store.ListUsers()
}

// rateLimitKey adalah kunci rate limit: username + IP.
func rateLimitKey(username, ip string) string {
	return normalizeUsername(username) + "|" + strings.TrimSpace(ip)
}

// isLimited memeriksa apakah kunci sudah mencapai batas gagal.
// Entri kedaluwarsa (> window) dibuang.
func (s *Service) isLimited(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-s.cfg.RateLimitWindow)
	kept := s.failures[key][:0]
	for _, t := range s.failures[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(s.failures, key)
		return false
	}
	s.failures[key] = kept
	return len(kept) >= s.cfg.RateLimitMax
}

// recordFailure mencatat satu percobaan gagal.
func (s *Service) recordFailure(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[key] = append(s.failures[key], time.Now())
}

// resetFailures menghapus catatan gagal untuk kunci itu (login sukses).
func (s *Service) resetFailures(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failures, key)
}

// Login memeriksa username + password, membuat sesi baru.
// Gagal (username salah / password salah / user tidak ada / user
// di-disable) selalu mengembalikan ErrInvalidCredentials yang sama.
// Rate limit tercapai -> ErrRateLimited (dicek dulu, sebelum password).
func (s *Service) Login(username, password, userAgent, ip string) (*store.User, string, error) {
	username = normalizeUsername(username)
	key := rateLimitKey(username, ip)
	if s.isLimited(key) {
		log.Printf("[auth] login dibatasi (rate limit) username=%q ip=%s", username, strings.TrimSpace(ip))
		return nil, "", ErrRateLimited
	}
	fail := func() (*store.User, string, error) {
		log.Printf("[auth] login gagal username=%q ip=%s", username, strings.TrimSpace(ip))
		s.recordFailure(key)
		return nil, "", ErrInvalidCredentials
	}
	if username == "" || password == "" {
		return fail()
	}
	user, err := s.store.GetUserByUsername(username)
	if err != nil {
		return nil, "", err
	}
	if user == nil || user.Disabled || !checkPassword(user.PasswordHash, password) {
		return fail()
	}
	s.resetFailures(key)
	token, id, err := newSessionToken()
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC()
	sess := &store.Session{
		ID:         id,
		UserID:     user.ID,
		ExpiresAt:  now.Add(s.cfg.SessionTTL),
		CreatedAt:  now,
		LastSeenAt: now,
		UserAgent:  userAgent,
	}
	if err := s.store.CreateSession(sess); err != nil {
		return nil, "", err
	}
	user.LastLoginAt = &now
	_ = s.store.UpdateUser(user)
	return user, token, nil
}

// ValidateSession memeriksa token cookie: sesi ada, belum kedaluwarsa,
// user ada dan tidak di-disable. Sukses -> sesi diperpanjang (sliding:
// now + TTL, maks CreatedAt + MaxAge) dan LastSeenAt diperbarui.
func (s *Service) ValidateSession(token string) (*store.User, *store.Session, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil, ErrSessionInvalid
	}
	id := sessionIDFromToken(token)
	sess, err := s.store.GetSessionByID(id)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	if sess == nil || !sess.ExpiresAt.After(now) {
		if sess != nil {
			_ = s.store.DeleteSession(id)
		}
		return nil, nil, ErrSessionInvalid
	}
	user, err := s.store.GetUserByID(sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	if user == nil || user.Disabled {
		_ = s.store.DeleteSession(id)
		return nil, nil, ErrSessionInvalid
	}
	// Sliding: perpanjang sampai min(now+TTL, created+MaxAge).
	maxExp := sess.CreatedAt.Add(s.cfg.SessionMaxAge)
	newExp := now.Add(s.cfg.SessionTTL)
	if newExp.After(maxExp) {
		newExp = maxExp
	}
	if !newExp.After(now) {
		_ = s.store.DeleteSession(id)
		return nil, nil, ErrSessionInvalid
	}
	sess.ExpiresAt = newExp
	sess.LastSeenAt = now
	_ = s.store.UpdateSession(sess)
	return user, sess, nil
}

// Logout menghapus sesi (bila ada) + token step-up yang terikat padanya.
// Token tidak ada pun tidak error (logout idempotent).
func (s *Service) Logout(token string) error {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	id := sessionIDFromToken(token)
	s.mu.Lock()
	delete(s.stepUps, id)
	s.mu.Unlock()
	return s.store.DeleteSession(id)
}

// RevokeUserSessions mencabut SEMUA sesi milik user (dipakai saat
// user di-disable) + token step-up-nya.
func (s *Service) RevokeUserSessions(userID string) error {
	s.mu.Lock()
	for sessID, entry := range s.stepUps {
		if entry.UserID == userID {
			delete(s.stepUps, sessID)
		}
	}
	s.mu.Unlock()
	return s.store.DeleteSessionsByUser(userID)
}

// DisableUser menonaktifkan user + mencabut semua sesinya.
// 400: mencoba menonaktifkan diri sendiri / admin terakhir yang aktif.
// 404: user tidak ada (ErrUserNotFound).
func (s *Service) DisableUser(actorID, targetID string) (*store.User, error) {
	if actorID == targetID {
		return nil, ErrCannotDisableSelf
	}
	target, err := s.store.GetUserByID(targetID)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, ErrUserNotFound
	}
	if target.Disabled {
		return target, nil
	}
	if target.Role == "admin" {
		n, err := s.store.CountEnabledAdmins()
		if err != nil {
			return nil, err
		}
		if n <= 1 {
			return nil, ErrCannotDisableLastAdmin
		}
	}
	target.Disabled = true
	if err := s.store.UpdateUser(target); err != nil {
		return nil, err
	}
	_ = s.RevokeUserSessions(target.ID)
	return target, nil
}

// ChangePassword mengganti password user sendiri setelah memverifikasi
// password lama, lalu mencabut SEMUA sesi user itu (termasuk token
// step-up). Rate limit sama dengan login.
// ASUMSI (P6, belum dikunci lead): endpoint ganti password + cabut semua sesi.
func (s *Service) ChangePassword(userID, oldPassword, newPassword, ip string) error {
	user, err := s.store.GetUserByID(userID)
	if err != nil {
		return err
	}
	if user == nil || user.Disabled {
		return ErrInvalidCredentials
	}
	key := rateLimitKey(user.Username, ip)
	if s.isLimited(key) {
		log.Printf("[auth] ganti password dibatasi (rate limit) username=%q ip=%s", user.Username, strings.TrimSpace(ip))
		return ErrRateLimited
	}
	if !checkPassword(user.PasswordHash, oldPassword) {
		log.Printf("[auth] ganti password gagal username=%q ip=%s", user.Username, strings.TrimSpace(ip))
		s.recordFailure(key)
		return ErrInvalidCredentials
	}
	if len(newPassword) < 8 {
		return errors.New("password minimal 8 karakter")
	}
	s.resetFailures(key)
	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	user.PasswordHash = hash
	if err := s.store.UpdateUser(user); err != nil {
		return err
	}
	return s.RevokeUserSessions(user.ID)
}

// ResetPasswordByUsername mengganti password user oleh operator lewat
// CLI lokal tanpa password lama, lalu mencabut SEMUA sesi user itu.
// ASUMSI (P6, belum dikunci lead): CLI ganti password + cabut semua sesi.
func (s *Service) ResetPasswordByUsername(username, newPassword string) (*store.User, error) {
	username = normalizeUsername(username)
	if username == "" {
		return nil, errors.New("username tidak boleh kosong")
	}
	if len(newPassword) < 8 {
		return nil, errors.New("password minimal 8 karakter")
	}
	user, err := s.store.GetUserByUsername(username)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, ErrUserNotFound
	}
	hash, err := HashPassword(newPassword)
	if err != nil {
		return nil, err
	}
	user.PasswordHash = hash
	if err := s.store.UpdateUser(user); err != nil {
		return nil, err
	}
	_ = s.RevokeUserSessions(user.ID)
	return user, nil
}

// CreateStepUp memeriksa password user lalu menerbitkan token step-up
// (10 menit, terikat ke sesi itu saja — ASUMSI Q12, belum dikunci
// lead). Gagal -> ErrInvalidCredentials (generik, sama seperti login).
// Rate limit sama dengan login (ASUMSI Q8).
func (s *Service) CreateStepUp(user *store.User, sess *store.Session, password, ip string) (string, time.Time, error) {
	key := rateLimitKey(user.Username, ip)
	if s.isLimited(key) {
		log.Printf("[auth] confirm dibatasi (rate limit) username=%q ip=%s", user.Username, strings.TrimSpace(ip))
		return "", time.Time{}, ErrRateLimited
	}
	if !checkPassword(user.PasswordHash, password) {
		log.Printf("[auth] confirm gagal username=%q ip=%s", user.Username, strings.TrimSpace(ip))
		s.recordFailure(key)
		return "", time.Time{}, ErrInvalidCredentials
	}
	s.resetFailures(key)
	token, _, err := newSessionToken()
	if err != nil {
		return "", time.Time{}, err
	}
	sum := sha256.Sum256([]byte(token))
	expires := time.Now().UTC().Add(s.cfg.StepUpTTL)
	s.mu.Lock()
	s.stepUps[sess.ID] = stepUpEntry{
		UserID:    user.ID,
		TokenHash: hex.EncodeToString(sum[:]),
		ExpiresAt: expires,
	}
	s.mu.Unlock()
	return token, expires, nil
}

// ValidateStepUp memeriksa token step-up untuk sesi itu:
// hash cocok + belum kedaluwarsa. Token TIDAK sekali pakai —
// berlaku berulang selama 10 menit (ASUMSI Q12, belum dikunci lead).
func (s *Service) ValidateStepUp(sessionID, token string) bool {
	if strings.TrimSpace(token) == "" {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	want := hex.EncodeToString(sum[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.stepUps[sessionID]
	if !ok {
		return false
	}
	if time.Now().UTC().After(entry.ExpiresAt) {
		delete(s.stepUps, sessionID)
		return false
	}
	return subtle.ConstantTimeCompare([]byte(entry.TokenHash), []byte(want)) == 1
}

// OriginMatchesAppURL memeriksa apakah Origin/Referer cocok dengan
// origin dashboard (APP_URL). Dipakai pengecualian step-up: action
// dari dashboard sendiri tidak perlu input password lagi.
// Catatan jujur: header ini bisa dipalsukan client non-browser;
// pengecualian hanya bermakna digabung sesi login + cookie SameSite.
func (s *Service) OriginMatchesAppURL(origin, referer string) bool {
	appOrigin := appOriginOf(s.cfg.AppURL)
	if appOrigin == "" {
		return false
	}
	if strings.TrimSpace(origin) != "" {
		return appOriginOf(origin) == appOrigin
	}
	if referer != "" {
		return appOriginOf(referer) == appOrigin
	}
	return false
}

// appOriginOf mengambil "scheme://host" dari sebuah URL/origin.
func appOriginOf(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Origin header sudah berbentuk scheme://host.
	if !strings.Contains(raw, "://") {
		return ""
	}
	parts := strings.SplitN(raw, "://", 2)
	scheme := strings.ToLower(parts[0])
	rest := parts[1]
	if i := strings.Index(rest, "/"); i >= 0 {
		rest = rest[:i]
	}
	if scheme == "" || rest == "" {
		return ""
	}
	return scheme + "://" + strings.ToLower(rest)
}
