package gobiz

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testSessionKey membuat kunci tes 32 byte acak + bentuk base64-nya.
func testSessionKey(t *testing.T) ([]byte, string) {
	t.Helper()
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	return raw[:], base64.StdEncoding.EncodeToString(raw[:])
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key, _ := testSessionKey(t)
	session := &Session{
		AccessToken: "ACCESS-TEST", RefreshToken: "REFRESH-TEST",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-TEST-001", OutletName: "Toko Tes",
	}
	sealed, err := EncryptSession(key, session)
	if err != nil {
		t.Fatalf("EncryptSession: %v", err)
	}
	// Ciphertext di disk: tidak mengandung token plaintext.
	for _, forbidden := range []string{"ACCESS-TEST", "REFRESH-TEST", "accessToken"} {
		if strings.Contains(string(sealed), forbidden) {
			t.Fatalf("envelope mengandung %q, harus ciphertext", forbidden)
		}
	}
	got, err := DecryptSession(key, sealed)
	if err != nil || got == nil {
		t.Fatalf("DecryptSession: %v %+v", err, got)
	}
	if got.AccessToken != "ACCESS-TEST" || got.MerchantID != "MERCHANT-TEST-001" || got.OutletName != "Toko Tes" {
		t.Fatalf("decrypt = %+v", got)
	}
}

func TestDecryptKunciSalahGagal(t *testing.T) {
	key, _ := testSessionKey(t)
	wrong, _ := testSessionKey(t)
	session := &Session{AccessToken: "ACCESS-TEST", RefreshToken: "REFRESH-TEST", ExpiresAt: "2099-01-01T00:00:00Z"}
	sealed, err := EncryptSession(key, session)
	if err != nil {
		t.Fatalf("EncryptSession: %v", err)
	}
	if got, err := DecryptSession(wrong, sealed); err == nil || got != nil {
		t.Fatalf("kunci salah harus gagal, dapat %+v err %v", got, err)
	}
	// Envelope rusak (satu byte diubah) juga harus gagal.
	sealed[10] ^= 0xFF
	if got, err := DecryptSession(key, sealed); err == nil || got != nil {
		t.Fatalf("envelope rusak harus gagal, dapat %+v err %v", got, err)
	}
}

func TestSaveLoadTerenkripsi(t *testing.T) {
	key, keyB64 := testSessionKey(t)
	t.Setenv("GOBIZ_SESSION_KEY", keyB64)
	dir := t.TempDir()
	path := filepath.Join(dir, ".gobiz-session.json")
	session := &Session{
		AccessToken: "ACCESS-TEST", RefreshToken: "REFRESH-TEST",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-TEST-001", OutletName: "Toko Tes",
	}
	if err := SaveSession(path, session); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	content, _ := os.ReadFile(path)
	for _, forbidden := range []string{"ACCESS-TEST", "REFRESH-TEST", "accessToken", "phone", "otp", "0812"} {
		if strings.Contains(string(content), forbidden) {
			t.Fatalf("file sesi mengandung %q, harus ciphertext", forbidden)
		}
	}
	if !isEncryptedEnvelope(content) {
		t.Fatalf("file sesi bukan envelope {nonce,data}: %s", content)
	}
	loaded, err := LoadSession(path)
	if err != nil || loaded == nil {
		t.Fatalf("LoadSession: %v %+v", err, loaded)
	}
	if loaded.MerchantID != "MERCHANT-TEST-001" || loaded.OutletName != "Toko Tes" {
		t.Fatalf("loaded = %+v", loaded)
	}
	// Tanpa kunci yang benar, sesi tidak bisa dipakai.
	t.Setenv("GOBIZ_SESSION_KEY", "")
	if _, err := LoadSession(path); err == nil {
		t.Fatal("tanpa kunci, LoadSession harus gagal")
	}
	otherB64 := func() string {
		_, b64 := testSessionKey(t)
		return b64
	}()
	t.Setenv("GOBIZ_SESSION_KEY", otherB64)
	if got, err := LoadSession(path); err == nil || got != nil {
		t.Fatalf("kunci lain harus gagal, dapat %+v err %v", got, err)
	}
	_ = key
}

func TestMigrasiPlaintextSekali(t *testing.T) {
	_, keyB64 := testSessionKey(t)
	t.Setenv("GOBIZ_SESSION_KEY", keyB64)
	dir := t.TempDir()
	path := filepath.Join(dir, ".gobiz-session.json")
	// File plaintext lama (format sebelum enkripsi).
	plain := `{"accessToken":"ACCESS-LAMA","refreshToken":"REFRESH-LAMA","expiresAt":"2099-01-01T00:00:00Z","merchantId":"MERCHANT-LAMA"}`
	if err := os.WriteFile(path, []byte(plain), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSession(path)
	if err != nil || loaded == nil {
		t.Fatalf("LoadSession migrasi: %v %+v", err, loaded)
	}
	if loaded.AccessToken != "ACCESS-LAMA" || loaded.MerchantID != "MERCHANT-LAMA" {
		t.Fatalf("migrasi = %+v", loaded)
	}
	// Setelah migrasi, file sudah envelope terenkripsi (sekali saja).
	content, _ := os.ReadFile(path)
	if strings.Contains(string(content), "ACCESS-LAMA") {
		t.Fatal("setelah migrasi, file masih mengandung token plaintext")
	}
	if !isEncryptedEnvelope(content) {
		t.Fatalf("setelah migrasi, file bukan envelope: %s", content)
	}
	// Load kedua tetap berhasil dari format terenkripsi.
	loaded2, err := LoadSession(path)
	if err != nil || loaded2 == nil || loaded2.AccessToken != "ACCESS-LAMA" {
		t.Fatalf("LoadSession kedua: %v %+v", err, loaded2)
	}
}

func TestTanpaKunciSesiTidakBisaDisimpan(t *testing.T) {
	t.Setenv("GOBIZ_SESSION_KEY", "")
	path := filepath.Join(t.TempDir(), ".gobiz-session.json")
	session := &Session{AccessToken: "A", RefreshToken: "R", ExpiresAt: "2099-01-01T00:00:00Z"}
	if err := SaveSession(path, session); err == nil {
		t.Fatal("tanpa kunci, SaveSession harus gagal (tidak ada lagi tulis plaintext)")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("tanpa kunci, file sesi tidak boleh dibuat")
	}
}

func TestSessionKeyFromBase64(t *testing.T) {
	if _, err := SessionKeyFromBase64(""); err == nil {
		t.Fatal("kunci kosong harus error")
	}
	if _, err := SessionKeyFromBase64("bukan-base64!!!"); err == nil {
		t.Fatal("bukan base64 harus error")
	}
	short := base64.StdEncoding.EncodeToString([]byte("terlalu-pendek"))
	if _, err := SessionKeyFromBase64(short); err == nil {
		t.Fatal("kunci bukan 32 byte harus error")
	}
	key, b64 := testSessionKey(t)
	got, err := SessionKeyFromBase64(b64)
	if err != nil || len(got) != 32 || got[0] != key[0] {
		t.Fatalf("kunci valid: %v len %d", err, len(got))
	}
}

func TestValidateAllowlist(t *testing.T) {
	cfg := Config{
		TransactionsPath:   DefaultTransactionsPath,
		OtpPath:            DefaultOtpPath,
		VerifyPath:         DefaultVerifyPath,
		RefreshPath:        DefaultRefreshPath,
		MerchantConfigPath: DefaultMerchantConfigPath,
	}
	if err := cfg.ValidateAllowlist(); err != nil {
		t.Fatalf("allowlist default harus lolos: %v", err)
	}
	cfg.TransactionsPath = "/jalan-lain/transactions"
	if err := cfg.ValidateAllowlist(); err == nil {
		t.Fatal("path di luar allowlist harus ditolak")
	}
}

func TestDoLogTanpaTokenDanAllowlistWarning(t *testing.T) {
	srv := mockGobizServer(t)
	defer srv.Close()
	cfg := testConfig(srv.URL)
	session := &Session{
		AccessToken: "ACCESS-TEST", RefreshToken: "REFRESH-TEST",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-TEST-001",
	}

	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOut)

	if _, _, err := cfg.FetchTransactionsDetailed(context.Background(), FetchOptions{Session: session}); err != nil {
		t.Fatalf("FetchTransactionsDetailed: %v", err)
	}
	logged := buf.String()
	if !strings.Contains(logged, "[gobiz] GET /merchant-analytics/v2/merchants/transactions") {
		t.Fatalf("log harus mencatat panggilan GoBiz, dapat:\n%s", logged)
	}
	if strings.Contains(logged, "ACCESS-TEST") || strings.Contains(logged, "REFRESH-TEST") {
		t.Fatalf("log TIDAK BOLEH mengandung token sesi GoBiz, dapat:\n%s", logged)
	}

	buf.Reset()
	t.Setenv("GOBIZ_TRANSACTIONS_PATH", "/custom/override")
	_ = ConfigFromEnv()
	if !strings.Contains(buf.String(), "PERINGATAN allowlist") {
		t.Fatalf("ConfigFromEnv dengan path override harus mencatat peringatan allowlist, dapat:\n%s", buf.String())
	}
}

func TestAllowlistHanyaEmpatRoute(t *testing.T) {
	want := map[string]bool{
		DefaultTransactionsPath:   true,
		DefaultOtpPath:            true,
		DefaultVerifyPath:         true,
		DefaultMerchantConfigPath: true,
	}
	if len(AllowedGobizPaths) != len(want) {
		t.Fatalf("jumlah route allowlist = %d, mau %d", len(AllowedGobizPaths), len(want))
	}
	for p := range want {
		if !AllowedGobizPaths[p] {
			t.Fatalf("route %q hilang dari allowlist", p)
		}
	}
}

func TestAllowlistFailClosedRuntime(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()

	t.Setenv("GOBIZ_TRANSACTIONS_PATH", "/jalur-liar/transfer")
	cfg := ConfigFromEnv()
	cfg.BaseURL = srv.URL
	cfg.AuthBaseURL = srv.URL
	session := &Session{
		AccessToken: "ACCESS-TEST", RefreshToken: "REFRESH-TEST",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-TEST-001",
	}

	_, _, err := cfg.FetchTransactionsDetailed(context.Background(), FetchOptions{Session: session})
	if err == nil {
		t.Fatal("panggilan di luar allowlist harus ditolak (fail-closed)")
	}
	var ge *Error
	if !asGobizError(err, &ge) || ge.Code != CodeConfigInvalid {
		t.Fatalf("err = %v, mau CodeConfigInvalid", err)
	}
	if hits != 0 {
		t.Fatalf("server tujuan terpanggil %d kali, mau 0 (diblokir sebelum kirim HTTP)", hits)
	}
}

func TestRotasiGobizSessionKeyMematikanSesiLama(t *testing.T) {
	key1, _ := testSessionKey(t)
	key2, _ := testSessionKey(t)
	path := filepath.Join(t.TempDir(), ".gobiz-session.json")
	sess1 := &Session{
		AccessToken: "ACCESS-LAMA", RefreshToken: "REFRESH-LAMA",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-001",
	}
	if err := SaveSessionWithKey(path, sess1, key1); err != nil {
		t.Fatalf("SaveSessionWithKey key1: %v", err)
	}
	// Setelah rotasi ke key2, file sesi lama gagal didekripsi.
	if got, err := LoadSessionWithKey(path, key2); err == nil || got != nil {
		t.Fatalf("sesi lama dengan key2 harus gagal, dapat %+v err=%v", got, err)
	}
	// Login ulang OTP dengan key2 menghasilkan sesi baru yang bisa dipakai.
	sess2 := &Session{
		AccessToken: "ACCESS-BARU", RefreshToken: "REFRESH-BARU",
		ExpiresAt: "2099-01-01T00:00:00Z", MerchantID: "MERCHANT-001",
	}
	if err := SaveSessionWithKey(path, sess2, key2); err != nil {
		t.Fatalf("SaveSessionWithKey key2: %v", err)
	}
	loaded, err := LoadSessionWithKey(path, key2)
	if err != nil || loaded == nil || loaded.AccessToken != "ACCESS-BARU" {
		t.Fatalf("LoadSessionWithKey key2 = %+v err=%v", loaded, err)
	}
}
