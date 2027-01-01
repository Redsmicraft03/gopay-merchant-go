// Package store adalah store persisten poller dengan GORM + Postgres,
// plus MemoryStore untuk tes dan mode demo.
//
// Alasan memakai Postgres (bukan SQLite TS lama): proyek ini dimigrasi
// ke gaya backend umum (Go + Fiber + GORM + Postgres), dan store
// harus bisa dipakai lebih dari satu instance bila nanti diperlukan.
// Redis tetap bisa jadi pengganti nanti, tapi itu di luar tugas ini.
//
// Isi store di sini hanya ID order/transaksi dan nominal — TIDAK ADA
// HP/OTP/token/QRIS/secret.
//
// Tabel (nama default GORM):
//   - reservations: satu baris per order yang di-reserve (total unik).
//     status selalu "reserved"; keaktifan dinilai dari expires_at vs
//     waktu evaluasi (bukan dari status), supaya reservasi kedaluwarsa
//     otomatis tidak aktif tanpa perlu job pembersih.
//   - claims: satu baris per transaction_id yang sudah diusulkan.
//     PRIMARY KEY transaction_id menjamin klaim sekali, bahkan bila
//     proses restart dan siklus diulang.
//
// PERBEDAAN SADAR dari store SQLite TS: penyimpanan reservasi di Go
// memakai UPSERT (GORM Save / map overwrite di memori). Di TS,
// INSERT biasa akan gagal bila order yang sama pernah di-reserve
// lalu kedaluwarsa dan di-reserve ulang — itu bug TS, bukan perilaku
// yang dipertahankan. Di Go, reservasi ulang setelah kedaluwarsa
// menggantikan baris lama order itu (bukan membuat duplikat).
//
// PERINGATAN: tes di sandbox TIDAK memakai Postgres live (tidak ada
// server Postgres di sini). AutoMigrate + store Postgres nyata BELUM
// teruji live dan HARUS dijalankan di laptop setelah transfer, dengan
// DATABASE_URL laptop sendiri. Lihat README.
package store

import (
	"errors"
	"strings"
	"sync"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Reservation adalah satu reservasi total bayar.
type Reservation struct {
	OrderID       string `gorm:"primaryKey" json:"order_id"`
	Price         int64  `json:"price"`
	Fee           int64  `json:"fee"`
	UniqueCode    int64  `json:"unique_code"`
	TotalReserved int64  `json:"total_reserved"`
	Status        string `json:"status"`
	ExpiresAt     string `json:"expires_at"`
	CreatedAt     string `json:"created_at"`
}

// Claim adalah satu klaim transaksi yang sudah diusulkan.
type Claim struct {
	TransactionID string `gorm:"primaryKey" json:"transaction_id"`
	OrderID       string `json:"order_id"`
	ClaimedAt     string `json:"claimed_at"`
}

// --- User system (desain §6, handoff BA §4) ---
//
// User adalah akun dashboard (dibuat admin / CLI, tanpa registrasi
// publik). Password HANYA sebagai hash bcrypt — tidak ada password
// plaintext, tidak ada password default.
//
// Session adalah sesi login: id-nya SHA-256 dari token acak
// (BUKAN token plaintext); token aslinya hanya ada di cookie
// browser. Bila DATABASE_URL kosong (MemoryStore), sesi hilang saat
// restart.

// User adalah satu akun dashboard.
type User struct {
	ID           string     `gorm:"primaryKey" json:"id"`
	Username     string     `gorm:"uniqueIndex;not null" json:"username"`
	PasswordHash string     `gorm:"not null" json:"-"`
	Role         string     `gorm:"not null" json:"role"`
	Disabled     bool       `gorm:"not null;default:false" json:"disabled"`
	CreatedAt    time.Time  `gorm:"not null" json:"created_at"`
	LastLoginAt  *time.Time `json:"last_login_at"`
}

// Session adalah satu sesi login user.
type Session struct {
	ID         string    `gorm:"primaryKey" json:"id"`
	UserID     string    `gorm:"not null;index" json:"user_id"`
	ExpiresAt  time.Time `gorm:"not null" json:"expires_at"`
	CreatedAt  time.Time `gorm:"not null" json:"created_at"`
	LastSeenAt time.Time `gorm:"not null" json:"last_seen_at"`
	UserAgent  string    `json:"user_agent"`
}

// --- Push notification dedupe + checkpoint (docs/contracts/payment-notification.md A1) ---

// PushedTransaction menyimpan status pengiriman mutasi QRIS ke backend
// (dedupe durable dengan primary key transaction_id).
// ASUMSI (payment-notification §11.5, belum dikunci lead): skema tabel dedupe.
type PushedTransaction struct {
	TransactionID string     `gorm:"primaryKey" json:"transaction_id"`
	Amount        int64      `gorm:"not null" json:"amount"`
	MutatedAt     string     `gorm:"not null" json:"mutated_at"`
	Status        string     `gorm:"not null;index" json:"status"`
	HTTPStatus    int        `gorm:"not null;default:0" json:"http_status"`
	Attempts      int        `gorm:"not null;default:0" json:"attempts"`
	LastError     string     `json:"last_error"`
	FirstSeenAt   time.Time  `gorm:"not null" json:"first_seen_at"`
	PushedAt      *time.Time `json:"pushed_at"`
	UpdatedAt     time.Time  `gorm:"not null" json:"updated_at"`
}

// PushCheckpoint menyimpan posisi polling terakhir supaya restart
// tidak mengirim ulang semua transaksi.
// ASUMSI (payment-notification §11.5, belum dikunci lead): skema checkpoint.
type PushCheckpoint struct {
	Key              string    `gorm:"primaryKey" json:"key"`
	LastPolledAt     time.Time `gorm:"not null" json:"last_polled_at"`
	LastTransactedAt string    `json:"last_transacted_at"`
	UpdatedAt        time.Time `gorm:"not null" json:"updated_at"`
}

// --- QRIS Dinamis EMVCo static-to-dynamic (docs/contracts/qris-dynamic.md) ---

// DynamicQR menyimpan record payload QRIS dinamis per order_id untuk
// idempotensi, cek status, dan cancel.
type DynamicQR struct {
	OrderID     string     `gorm:"primaryKey" json:"order_id"`
	Reference   string     `gorm:"uniqueIndex;not null" json:"reference"`
	Amount      int64      `gorm:"not null" json:"amount"`
	Payload     string     `gorm:"not null" json:"payload"`
	Status      string     `gorm:"not null;index" json:"status"`
	ExpiresAt   time.Time  `gorm:"not null" json:"expires_at"`
	CreatedAt   time.Time  `gorm:"not null" json:"created_at"`
	UpdatedAt   time.Time  `gorm:"not null" json:"updated_at"`
	CancelledAt *time.Time `json:"cancelled_at,omitempty"`
}

// Store adalah antarmuka store yang dipakai reserve dan server.
// Implementasinya: MemoryStore (tes/demo) atau PostgresStore (produksi).
type Store interface {
	InsertReservation(r *Reservation) error
	GetReservationByOrder(orderID string) (*Reservation, error)
	// GetActiveReservationByTotal mengembalikan reservasi aktif
	// (status reserved DAN expires_at > now) untuk total itu, atau
	// nil bila tidak ada.
	GetActiveReservationByTotal(total int64, now time.Time) (*Reservation, error)
	ListReservations() ([]*Reservation, error)
	InsertClaim(transactionID, orderID, claimedAt string) error
	IsClaimed(transactionID string) (bool, error)
	ListClaimed() ([]string, error)
	ListClaims() ([]*Claim, error)
	// --- User system (desain §6) ---
	CreateUser(u *User) error
	GetUserByUsername(username string) (*User, error)
	GetUserByID(id string) (*User, error)
	ListUsers() ([]*User, error)
	UpdateUser(u *User) error
	CountEnabledAdmins() (int64, error)
	CreateSession(s *Session) error
	GetSessionByID(id string) (*Session, error)
	UpdateSession(s *Session) error
	DeleteSession(id string) error
	DeleteSessionsByUser(userID string) error
	// --- Push notification dedupe + checkpoint (A1) ---
	GetPushedTransaction(txID string) (*PushedTransaction, error)
	UpsertPushedTransaction(tx *PushedTransaction) error
	ListPushedTransactionsByStatus(status string) ([]*PushedTransaction, error)
	CountPushedTransactionsByStatus(status string) (int64, error)
	GetPushCheckpoint(key string) (*PushCheckpoint, error)
	SavePushCheckpoint(cp *PushCheckpoint) error
	// --- QRIS Dinamis ---
	GetDynamicQRByOrderID(orderID string) (*DynamicQR, error)
	GetDynamicQRByReference(reference string) (*DynamicQR, error)
	UpsertDynamicQR(qr *DynamicQR) error
	Close() error
}

// ---------- MemoryStore ----------

// MemoryStore adalah store in-memory (mutex), untuk tes dan untuk
// server bila DATABASE_URL kosong dalam mode demo. Klaim/reservasi
// HILANG saat proses restart — jangan pakai ini di produksi.
type MemoryStore struct {
	mu               sync.Mutex
	reservations     map[string]*Reservation
	claims           map[string]*Claim
	usersByID        map[string]*User
	usersByName      map[string]*User
	sessions         map[string]*Session
	pushedTxs        map[string]*PushedTransaction
	checkpoints      map[string]*PushCheckpoint
	dynamicQRByOrder map[string]*DynamicQR
	dynamicQRByRef   map[string]*DynamicQR
}

// NewMemoryStore membuat MemoryStore kosong.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		reservations:     make(map[string]*Reservation),
		claims:           make(map[string]*Claim),
		usersByID:        make(map[string]*User),
		usersByName:      make(map[string]*User),
		sessions:         make(map[string]*Session),
		pushedTxs:        make(map[string]*PushedTransaction),
		checkpoints:      make(map[string]*PushCheckpoint),
		dynamicQRByOrder: make(map[string]*DynamicQR),
		dynamicQRByRef:   make(map[string]*DynamicQR),
	}
}

func copyReservation(r *Reservation) *Reservation {
	if r == nil {
		return nil
	}
	c := *r
	return &c
}

func (s *MemoryStore) InsertReservation(r *Reservation) error {
	if r == nil || r.OrderID == "" {
		return errors.New("order_id tidak boleh kosong")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reservations[r.OrderID] = copyReservation(r)
	return nil
}

func (s *MemoryStore) GetReservationByOrder(orderID string) (*Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyReservation(s.reservations[orderID]), nil
}

func (s *MemoryStore) GetActiveReservationByTotal(total int64, now time.Time) (*Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.reservations {
		if r.TotalReserved != total || r.Status != "reserved" {
			continue
		}
		exp, err := time.Parse(time.RFC3339Nano, r.ExpiresAt)
		if err != nil {
			if exp2, err2 := time.Parse(time.RFC3339, r.ExpiresAt); err2 == nil {
				exp = exp2
			} else {
				continue
			}
		}
		if exp.After(now) {
			return copyReservation(r), nil
		}
	}
	return nil, nil
}

func (s *MemoryStore) ListReservations() ([]*Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Reservation, 0, len(s.reservations))
	for _, r := range s.reservations {
		out = append(out, copyReservation(r))
	}
	return out, nil
}

func (s *MemoryStore) InsertClaim(transactionID, orderID, claimedAt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.claims[transactionID]; !exists {
		s.claims[transactionID] = &Claim{TransactionID: transactionID, OrderID: orderID, ClaimedAt: claimedAt}
	}
	return nil
}

func (s *MemoryStore) IsClaimed(transactionID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.claims[transactionID]
	return ok, nil
}

func (s *MemoryStore) ListClaimed() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.claims))
	for id := range s.claims {
		out = append(out, id)
	}
	return out, nil
}

func (s *MemoryStore) ListClaims() ([]*Claim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Claim, 0, len(s.claims))
	for _, c := range s.claims {
		cc := *c
		out = append(out, &cc)
	}
	return out, nil
}

// Close tidak melakukan apa-apa untuk MemoryStore.
func (s *MemoryStore) Close() error { return nil }

// ---------- User system (MemoryStore) ----------

func copyUser(u *User) *User {
	if u == nil {
		return nil
	}
	c := *u
	return &c
}

func copySession(s *Session) *Session {
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

// ErrUserExists berarti username sudah dipakai.
var ErrUserExists = errors.New("username sudah ada")

func (s *MemoryStore) CreateUser(u *User) error {
	if u == nil || u.ID == "" || u.Username == "" {
		return errors.New("user tidak lengkap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.usersByName[u.Username]; exists {
		return ErrUserExists
	}
	if _, exists := s.usersByID[u.ID]; exists {
		return ErrUserExists
	}
	s.usersByID[u.ID] = copyUser(u)
	s.usersByName[u.Username] = copyUser(u)
	return nil
}

func (s *MemoryStore) GetUserByUsername(username string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyUser(s.usersByName[username]), nil
}

func (s *MemoryStore) GetUserByID(id string) (*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyUser(s.usersByID[id]), nil
}

func (s *MemoryStore) ListUsers() ([]*User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*User, 0, len(s.usersByID))
	for _, u := range s.usersByID {
		out = append(out, copyUser(u))
	}
	return out, nil
}

func (s *MemoryStore) UpdateUser(u *User) error {
	if u == nil || u.ID == "" {
		return errors.New("user tidak lengkap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.usersByID[u.ID]; !exists {
		return errors.New("user tidak ditemukan")
	}
	s.usersByID[u.ID] = copyUser(u)
	s.usersByName[u.Username] = copyUser(u)
	return nil
}

func (s *MemoryStore) CountEnabledAdmins() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, u := range s.usersByID {
		if u.Role == "admin" && !u.Disabled {
			n++
		}
	}
	return n, nil
}

func (s *MemoryStore) CreateSession(sess *Session) error {
	if sess == nil || sess.ID == "" || sess.UserID == "" {
		return errors.New("sesi tidak lengkap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.ID] = copySession(sess)
	return nil
}

func (s *MemoryStore) GetSessionByID(id string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copySession(s.sessions[id]), nil
}

func (s *MemoryStore) UpdateSession(sess *Session) error {
	if sess == nil || sess.ID == "" {
		return errors.New("sesi tidak lengkap")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.sessions[sess.ID]; !exists {
		return errors.New("sesi tidak ditemukan")
	}
	s.sessions[sess.ID] = copySession(sess)
	return nil
}

func (s *MemoryStore) DeleteSession(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
	return nil
}

func (s *MemoryStore) DeleteSessionsByUser(userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		if sess.UserID == userID {
			delete(s.sessions, id)
		}
	}
	return nil
}

// ---------- Push notification (MemoryStore) ----------

func copyPushedTransaction(tx *PushedTransaction) *PushedTransaction {
	if tx == nil {
		return nil
	}
	c := *tx
	if tx.PushedAt != nil {
		t := *tx.PushedAt
		c.PushedAt = &t
	}
	return &c
}

func copyPushCheckpoint(cp *PushCheckpoint) *PushCheckpoint {
	if cp == nil {
		return nil
	}
	c := *cp
	return &c
}

func (s *MemoryStore) GetPushedTransaction(txID string) (*PushedTransaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyPushedTransaction(s.pushedTxs[txID]), nil
}

func (s *MemoryStore) UpsertPushedTransaction(tx *PushedTransaction) error {
	if tx == nil || tx.TransactionID == "" {
		return errors.New("transaction_id tidak boleh kosong")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pushedTxs == nil {
		s.pushedTxs = make(map[string]*PushedTransaction)
	}
	s.pushedTxs[tx.TransactionID] = copyPushedTransaction(tx)
	return nil
}

func (s *MemoryStore) ListPushedTransactionsByStatus(status string) ([]*PushedTransaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*PushedTransaction
	for _, tx := range s.pushedTxs {
		if tx.Status == status {
			out = append(out, copyPushedTransaction(tx))
		}
	}
	return out, nil
}

func (s *MemoryStore) CountPushedTransactionsByStatus(status string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, tx := range s.pushedTxs {
		if tx.Status == status {
			n++
		}
	}
	return n, nil
}

func (s *MemoryStore) GetPushCheckpoint(key string) (*PushCheckpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyPushCheckpoint(s.checkpoints[key]), nil
}

func (s *MemoryStore) SavePushCheckpoint(cp *PushCheckpoint) error {
	if cp == nil || cp.Key == "" {
		return errors.New("checkpoint key tidak boleh kosong")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checkpoints == nil {
		s.checkpoints = make(map[string]*PushCheckpoint)
	}
	s.checkpoints[cp.Key] = copyPushCheckpoint(cp)
	return nil
}

// ---------- QRIS Dinamis (MemoryStore) ----------

func copyDynamicQR(qr *DynamicQR) *DynamicQR {
	if qr == nil {
		return nil
	}
	c := *qr
	if qr.CancelledAt != nil {
		t := *qr.CancelledAt
		c.CancelledAt = &t
	}
	return &c
}

func (s *MemoryStore) GetDynamicQRByOrderID(orderID string) (*DynamicQR, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyDynamicQR(s.dynamicQRByOrder[orderID]), nil
}

func (s *MemoryStore) GetDynamicQRByReference(reference string) (*DynamicQR, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyDynamicQR(s.dynamicQRByRef[reference]), nil
}

func (s *MemoryStore) UpsertDynamicQR(qr *DynamicQR) error {
	if qr == nil || qr.OrderID == "" || qr.Reference == "" {
		return errors.New("order_id dan reference tidak boleh kosong")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dynamicQRByOrder == nil {
		s.dynamicQRByOrder = make(map[string]*DynamicQR)
	}
	if s.dynamicQRByRef == nil {
		s.dynamicQRByRef = make(map[string]*DynamicQR)
	}
	if prev, ok := s.dynamicQRByOrder[qr.OrderID]; ok && prev.Reference != qr.Reference {
		delete(s.dynamicQRByRef, prev.Reference)
	}
	cp := copyDynamicQR(qr)
	s.dynamicQRByOrder[qr.OrderID] = cp
	s.dynamicQRByRef[qr.Reference] = cp
	return nil
}

// ---------- PostgresStore ----------

// PostgresStore adalah store GORM + Postgres. Buka dengan
// OpenPostgres; jangan panggil NewPostgresStore langsung dari luar
// tanpa AutoMigrate (OpenPostgres sudah melakukannya).
type PostgresStore struct {
	db *gorm.DB
}

// OpenPostgres membuka koneksi Postgres dari DSN (DATABASE_URL) dan
// menjalankan AutoMigrate untuk reservations, claims, users, dan
// sessions.
// BELUM teruji live di sandbox (tidak ada server Postgres di sini).
func OpenPostgres(dsn string) (*PostgresStore, error) {
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		return nil, err
	}
	if err := db.AutoMigrate(&Reservation{}, &Claim{}, &User{}, &Session{}, &PushedTransaction{}, &PushCheckpoint{}, &DynamicQR{}); err != nil {
		return nil, err
	}
	return &PostgresStore{db: db}, nil
}

// DB mengembalikan *gorm.DB yang dipakai store ini (untuk tes /
// operasi lanjutan yang disetujui pemanggil).
func (s *PostgresStore) DB() *gorm.DB { return s.db }

func (s *PostgresStore) InsertReservation(r *Reservation) error {
	if r == nil || r.OrderID == "" {
		return errors.New("order_id tidak boleh kosong")
	}
	// Save = upsert berdasarkan primary key (lihat catatan paket).
	return s.db.Save(r).Error
}

func (s *PostgresStore) GetReservationByOrder(orderID string) (*Reservation, error) {
	var r Reservation
	err := s.db.First(&r, "order_id = ?", orderID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *PostgresStore) GetActiveReservationByTotal(total int64, now time.Time) (*Reservation, error) {
	var rows []*Reservation
	if err := s.db.Where("total_reserved = ? AND status = ?", total, "reserved").Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		exp, err := time.Parse(time.RFC3339Nano, r.ExpiresAt)
		if err != nil {
			if exp2, err2 := time.Parse(time.RFC3339, r.ExpiresAt); err2 == nil {
				exp = exp2
			} else {
				continue
			}
		}
		if exp.After(now) {
			return r, nil
		}
	}
	return nil, nil
}

func (s *PostgresStore) ListReservations() ([]*Reservation, error) {
	var rows []*Reservation
	if err := s.db.Order("created_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *PostgresStore) InsertClaim(transactionID, orderID, claimedAt string) error {
	// INSERT ... ON CONFLICT DO NOTHING: klaim sekali per transaksi.
	return s.db.Exec(
		"INSERT INTO claims (transaction_id, order_id, claimed_at) VALUES (?, ?, ?) ON CONFLICT (transaction_id) DO NOTHING",
		transactionID, orderID, claimedAt,
	).Error
}

func (s *PostgresStore) IsClaimed(transactionID string) (bool, error) {
	var count int64
	if err := s.db.Model(&Claim{}).Where("transaction_id = ?", transactionID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *PostgresStore) ListClaimed() ([]string, error) {
	var ids []string
	if err := s.db.Model(&Claim{}).Pluck("transaction_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *PostgresStore) ListClaims() ([]*Claim, error) {
	var rows []*Claim
	if err := s.db.Order("claimed_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// Close menutup koneksi database di bawah GORM.
func (s *PostgresStore) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// ---------- User system (PostgresStore) ----------

func (s *PostgresStore) CreateUser(u *User) error {
	if u == nil || u.ID == "" || u.Username == "" {
		return errors.New("user tidak lengkap")
	}
	if err := s.db.Create(u).Error; err != nil {
		// Username unik di DB: pelanggaran unique -> username sudah ada.
		if strings.Contains(err.Error(), "duplicate key") {
			return ErrUserExists
		}
		return err
	}
	return nil
}

func (s *PostgresStore) GetUserByUsername(username string) (*User, error) {
	var u User
	err := s.db.First(&u, "username = ?", username).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *PostgresStore) GetUserByID(id string) (*User, error) {
	var u User
	err := s.db.First(&u, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *PostgresStore) ListUsers() ([]*User, error) {
	var rows []*User
	if err := s.db.Order("created_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *PostgresStore) UpdateUser(u *User) error {
	if u == nil || u.ID == "" {
		return errors.New("user tidak lengkap")
	}
	return s.db.Save(u).Error
}

func (s *PostgresStore) CountEnabledAdmins() (int64, error) {
	var n int64
	if err := s.db.Model(&User{}).Where("role = ? AND disabled = ?", "admin", false).Count(&n).Error; err != nil {
		return 0, err
	}
	return n, nil
}

func (s *PostgresStore) CreateSession(sess *Session) error {
	if sess == nil || sess.ID == "" || sess.UserID == "" {
		return errors.New("sesi tidak lengkap")
	}
	return s.db.Create(sess).Error
}

func (s *PostgresStore) GetSessionByID(id string) (*Session, error) {
	var sess Session
	err := s.db.First(&sess, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func (s *PostgresStore) UpdateSession(sess *Session) error {
	if sess == nil || sess.ID == "" {
		return errors.New("sesi tidak lengkap")
	}
	return s.db.Save(sess).Error
}

func (s *PostgresStore) DeleteSession(id string) error {
	return s.db.Delete(&Session{}, "id = ?", id).Error
}

func (s *PostgresStore) DeleteSessionsByUser(userID string) error {
	return s.db.Delete(&Session{}, "user_id = ?", userID).Error
}

// ---------- Push notification (PostgresStore) ----------

func (s *PostgresStore) GetPushedTransaction(txID string) (*PushedTransaction, error) {
	var tx PushedTransaction
	err := s.db.First(&tx, "transaction_id = ?", txID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &tx, nil
}

func (s *PostgresStore) UpsertPushedTransaction(tx *PushedTransaction) error {
	if tx == nil || tx.TransactionID == "" {
		return errors.New("transaction_id tidak boleh kosong")
	}
	return s.db.Save(tx).Error
}

func (s *PostgresStore) ListPushedTransactionsByStatus(status string) ([]*PushedTransaction, error) {
	var rows []*PushedTransaction
	if err := s.db.Where("status = ?", status).Order("first_seen_at asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *PostgresStore) CountPushedTransactionsByStatus(status string) (int64, error) {
	var n int64
	if err := s.db.Model(&PushedTransaction{}).Where("status = ?", status).Count(&n).Error; err != nil {
		return 0, err
	}
	return n, nil
}

func (s *PostgresStore) GetPushCheckpoint(key string) (*PushCheckpoint, error) {
	var cp PushCheckpoint
	err := s.db.First(&cp, "key = ?", key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

func (s *PostgresStore) SavePushCheckpoint(cp *PushCheckpoint) error {
	if cp == nil || cp.Key == "" {
		return errors.New("checkpoint key tidak boleh kosong")
	}
	return s.db.Save(cp).Error
}

// ---------- QRIS Dinamis (PostgresStore) ----------

func (s *PostgresStore) GetDynamicQRByOrderID(orderID string) (*DynamicQR, error) {
	var qr DynamicQR
	err := s.db.First(&qr, "order_id = ?", orderID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &qr, nil
}

func (s *PostgresStore) GetDynamicQRByReference(reference string) (*DynamicQR, error) {
	var qr DynamicQR
	err := s.db.First(&qr, "reference = ?", reference).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &qr, nil
}

func (s *PostgresStore) UpsertDynamicQR(qr *DynamicQR) error {
	if qr == nil || qr.OrderID == "" || qr.Reference == "" {
		return errors.New("order_id dan reference tidak boleh kosong")
	}
	return s.db.Save(qr).Error
}
