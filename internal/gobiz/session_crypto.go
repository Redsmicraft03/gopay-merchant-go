// Package gobiz — enkripsi sesi GoBiz at rest (desain §12, handoff BA §5).
//
// Kontrak terkunci:
//   - Algoritma AES-256-GCM; kunci dari env GOBIZ_SESSION_KEY
//     (base64 dari 32 byte acak). Kunci hanya dari env, tidak pernah
//     di-log, tidak pernah dikirim ke mana pun.
//   - File sesi tetap bernama .gobiz-session.json, tapi isinya
//     envelope JSON {"nonce":"<base64>","data":"<base64>"}.
//   - Tanpa kunci yang benar, sesi tidak bisa dipakai (wajib login
//     ulang OTP). Kunci hilang = sesi hilang — disengaja, bukan bug.
//   - Sesi GoBiz tidak pernah keluar dari server: tidak ke
//     browser/cookie/response/log.
//
// Migrasi sesi plaintext lama: lihat LoadSessionWithKey.
// Q14 (cara revoke sesi GoBiz bila bocor) MASIH TERBUKA tanpa nilai —
// file ini TIDAK mengarang cara revoke; yang berlaku hanya
// pencegahan (enkripsi + tidak keluar server + jejak log di do()).
package gobiz

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// sessionEnvelope adalah isi file .gobiz-session.json setelah
// enkripsi: ciphertext dari JSON sesi lama + nonce GCM.
type sessionEnvelope struct {
	Nonce string `json:"nonce"`
	Data  string `json:"data"`
}

// SessionKeyFromBase64 men-decode kunci sesi dari base64.
// Kunci harus tepat 32 byte (AES-256). Nilai kunci TIDAK PERNAH
// dimasukkan ke pesan error / log.
func SessionKeyFromBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("GOBIZ_SESSION_KEY kosong")
	}
	key, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, errors.New("GOBIZ_SESSION_KEY bukan base64 yang valid")
	}
	if len(key) != 32 {
		return nil, errors.New("GOBIZ_SESSION_KEY harus base64 dari 32 byte")
	}
	return key, nil
}

// SessionKeyFromEnv membaca kunci sesi dari env GOBIZ_SESSION_KEY.
// Env kosong -> (nil, nil): kunci belum dikonfigurasi.
// Env terisi tapi tidak valid -> error (konfigurasi harus diperbaiki,
// bukan ditebak diam-diam).
func SessionKeyFromEnv() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv("GOBIZ_SESSION_KEY"))
	if raw == "" {
		return nil, nil
	}
	return SessionKeyFromBase64(raw)
}

// EncryptSession mengenkripsi sesi menjadi envelope JSON.
// Kunci harus 32 byte; kunci kosong/salah panjang -> error.
func EncryptSession(key []byte, session *Session) ([]byte, error) {
	if len(key) != 32 {
		return nil, gobizErr(CodeConfigInvalid, "Kunci sesi GoBiz belum di-set atau tidak valid; isi GOBIZ_SESSION_KEY (base64 32 byte) lalu login ulang OTP.")
	}
	if session == nil {
		return nil, gobizErr(CodeGobizError, "Sesi GoBiz kosong; tidak ada yang disimpan.")
	}
	plain, err := json.Marshal(session)
	if err != nil {
		return nil, gobizErr(CodeGobizError, "Gagal mengenkripsi sesi GoBiz.")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, gobizErr(CodeGobizError, "Gagal mengenkripsi sesi GoBiz.")
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, gobizErr(CodeGobizError, "Gagal mengenkripsi sesi GoBiz.")
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, gobizErr(CodeGobizError, "Gagal mengenkripsi sesi GoBiz.")
	}
	sealed := gcm.Seal(nil, nonce, plain, nil)
	env := sessionEnvelope{
		Nonce: base64.StdEncoding.EncodeToString(nonce),
		Data:  base64.StdEncoding.EncodeToString(sealed),
	}
	return json.Marshal(env)
}

// DecryptSession mendekripsi envelope JSON menjadi sesi.
// Kunci salah / envelope rusak / ciphertext diubah -> error
// sesi-tidak-valid (sesi dianggap tidak ada -> wajib login ulang OTP).
func DecryptSession(key []byte, envelope []byte) (*Session, error) {
	if len(key) != 32 {
		return nil, gobizErr(CodeConfigInvalid, "Kunci sesi GoBiz belum di-set atau tidak valid; isi GOBIZ_SESSION_KEY (base64 32 byte) lalu login ulang OTP.")
	}
	var env sessionEnvelope
	if err := json.Unmarshal(envelope, &env); err != nil {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz bukan envelope terenkripsi yang valid.")
	}
	nonce, err := base64.StdEncoding.DecodeString(env.Nonce)
	if err != nil || len(nonce) == 0 {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz bukan envelope terenkripsi yang valid.")
	}
	sealed, err := base64.StdEncoding.DecodeString(env.Data)
	if err != nil {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz bukan envelope terenkripsi yang valid.")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz tidak bisa didekripsi; login ulang OTP diperlukan.")
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz tidak bisa didekripsi; login ulang OTP diperlukan.")
	}
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz tidak bisa didekripsi (kunci salah / isi diubah); login ulang OTP diperlukan.")
	}
	var parsed any
	if err := json.Unmarshal(plain, &parsed); err != nil {
		return nil, gobizErr(CodeSessionInvalid, "Isi sesi GoBiz terdekripsi bukan JSON yang valid.")
	}
	s, ok := parseSession(parsed)
	if !ok {
		return nil, gobizErr(CodeSessionInvalid, "Isi sesi GoBiz terdekripsi tidak lengkap (butuh accessToken, refreshToken, expiresAt yang valid).")
	}
	return s, nil
}

// isEncryptedEnvelope mengembalikan true bila isi file terlihat
// seperti envelope {"nonce","data"} (bukan JSON sesi plaintext).
func isEncryptedEnvelope(raw []byte) bool {
	var env sessionEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	return env.Nonce != "" && env.Data != ""
}

// writeSessionFile menulis isi file sesi (0600), membuat folder bila perlu.
func writeSessionFile(sessionFile string, body []byte) error {
	if dir := filepath.Dir(sessionFile); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return gobizErr(CodeGobizError, "Gagal menyimpan file sesi GoBiz (%s).", sessionFile)
		}
	}
	if err := os.WriteFile(sessionFile, body, 0o600); err != nil {
		return gobizErr(CodeGobizError, "Gagal menyimpan file sesi GoBiz (%s).", sessionFile)
	}
	return nil
}

// LoadSessionWithKey memuat sesi dari file memakai kunci yang diberikan.
// File hilang -> (nil, nil). Kunci kosong -> error konfigurasi
// (tanpa kunci, sesi tidak bisa dipakai — wajib isi kunci lalu login
// ulang OTP).
//
// ASUMSI (Q9, belum dikunci lead): bila file masih plaintext lama
// dan kunci terisi, migrasi otomatis sekali — baca plaintext ->
// enkripsi -> timpa file dengan envelope. Bila migrasi gagal di
// tengah jalan (tulis envelope gagal), file plaintext DIHAPUS supaya
// tidak ada plaintext tertinggal, dan sesi dianggap hilang
// (login ulang OTP).
func LoadSessionWithKey(sessionFile string, key []byte) (*Session, error) {
	raw, err := os.ReadFile(sessionFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz tidak bisa dibaca (%s).", sessionFile)
	}
	if len(key) != 32 {
		return nil, gobizErr(CodeConfigInvalid, "GOBIZ_SESSION_KEY belum di-set atau tidak valid; sesi GoBiz tidak bisa dipakai. Isi kunci lalu login ulang OTP.")
	}
	if isEncryptedEnvelope(raw) {
		return DecryptSession(key, raw)
	}
	// File plaintext lama: migrasi sekali (ASUMSI Q9, belum dikunci lead).
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz bukan JSON yang valid (%s).", sessionFile)
	}
	s, ok := parseSession(parsed)
	if !ok {
		return nil, gobizErr(CodeSessionInvalid, "File sesi GoBiz tidak lengkap (butuh accessToken, refreshToken, expiresAt yang valid) (%s).", sessionFile)
	}
	sealed, err := EncryptSession(key, s)
	if err != nil {
		return nil, err
	}
	if err := writeSessionFile(sessionFile, sealed); err != nil {
		// Migrasi gagal: tidak ada plaintext yang dibiarkan tertinggal.
		_ = os.Remove(sessionFile)
		return nil, gobizErr(CodeSessionInvalid, "Migrasi sesi GoBiz gagal; sesi dianggap hilang, login ulang OTP diperlukan.")
	}
	return s, nil
}

// SaveSessionWithKey menyimpan sesi TERENKRIPSI ke file.
// Kunci kosong -> error konfigurasi (tidak ada lagi tulis plaintext).
func SaveSessionWithKey(sessionFile string, session *Session, key []byte) error {
	sealed, err := EncryptSession(key, session)
	if err != nil {
		return err
	}
	return writeSessionFile(sessionFile, sealed)
}

// LoadSession memuat sesi dari file memakai kunci dari env
// GOBIZ_SESSION_KEY. TIDAK ADA lagi baca file sesi langsung di luar
// fungsi ini — semua pemanggil lewat sini (atau LoadSessionWithKey).
func LoadSession(sessionFile string) (*Session, error) {
	key, err := SessionKeyFromEnv()
	if err != nil {
		return nil, gobizErr(CodeConfigInvalid, "GOBIZ_SESSION_KEY tidak valid; sesi GoBiz tidak bisa dipakai.")
	}
	return LoadSessionWithKey(sessionFile, key)
}

// SaveSession menyimpan sesi TERENKRIPSI ke file memakai kunci dari
// env GOBIZ_SESSION_KEY. TIDAK ADA lagi tulis file sesi langsung.
func SaveSession(sessionFile string, session *Session) error {
	key, err := SessionKeyFromEnv()
	if err != nil {
		return gobizErr(CodeConfigInvalid, "GOBIZ_SESSION_KEY tidak valid; sesi GoBiz tidak bisa disimpan.")
	}
	return SaveSessionWithKey(sessionFile, session, key)
}

// AllowedGobizPaths adalah allowlist route GoBiz (§13.1 desain,
// handoff BA §6): satu-satunya path yang boleh dipanggil aplikasi.
// Verify dan refresh berbagi satu path (/goid/token), jadi allowlist
// berisi 4 path unik. Path di sini adalah nilai DEFAULT; perubahan
// lewat env tanpa mengubah dokumen adalah celah terhadap kontrak
// (lihat ConfigFromEnv: override dicatat sebagai peringatan).
var AllowedGobizPaths = map[string]bool{
	DefaultTransactionsPath:   true,
	DefaultOtpPath:            true,
	DefaultVerifyPath:         true,
	DefaultMerchantConfigPath: true,
}

// ValidateAllowlist memeriksa apakah path GoBiz yang dikonfigurasi
// semuanya ada di allowlist. Path di luar allowlist -> error.
func (c Config) ValidateAllowlist() error {
	paths := map[string]string{
		"TransactionsPath":   c.TransactionsPath,
		"OtpPath":            c.OtpPath,
		"VerifyPath":         c.VerifyPath,
		"RefreshPath":        c.RefreshPath,
		"MerchantConfigPath": c.MerchantConfigPath,
	}
	for field, p := range paths {
		if !AllowedGobizPaths[p] {
			return gobizErr(CodeConfigInvalid, "Path GoBiz %s (%s) di luar allowlist §13.1; ubah dokumen kontrak dulu sebelum memakai route baru.", field, p)
		}
	}
	return nil
}
