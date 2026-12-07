package auth

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"gopay-merchant-go/internal/store"
)

func testService(t *testing.T) *Service {
	t.Helper()
	return NewService(store.NewMemoryStore(), Config{})
}

func TestCreateUserDanLogin(t *testing.T) {
	svc := testService(t)
	user, err := svc.CreateUser("Admin", "password123", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if user.Username != "admin" {
		t.Fatalf("username = %q, mau lowercase admin", user.Username)
	}
	if user.PasswordHash == "password123" || user.PasswordHash == "" {
		t.Fatal("password harus bcrypt hash, bukan plaintext/kosong")
	}
	logged, token, err := svc.Login("admin", "password123", "tes-agent", "127.0.0.1")
	if err != nil || logged == nil || token == "" {
		t.Fatalf("Login: %v %+v token=%q", err, logged, token)
	}
	if logged.LastLoginAt == nil {
		t.Fatal("last_login_at harus terisi setelah login sukses")
	}
	// Token yang disimpan hanya hash-nya.
	id := sessionIDFromToken(token)
	sess, err := svc.store.GetSessionByID(id)
	if err != nil || sess == nil {
		t.Fatalf("sesi tidak tersimpan: %v %+v", err, sess)
	}
	if sess.ID == token {
		t.Fatal("id sesi tidak boleh sama dengan token plaintext")
	}
	// Validasi sesi sukses.
	gotUser, gotSess, err := svc.ValidateSession(token)
	if err != nil || gotUser == nil || gotSess == nil {
		t.Fatalf("ValidateSession: %v", err)
	}
	if gotUser.Username != "admin" {
		t.Fatalf("ValidateSession user = %q", gotUser.Username)
	}
}

func TestLoginGagalGenerik(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateUser("admin", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	// Username salah, password salah, user tidak ada: pesan SAMA.
	for _, tc := range []struct{ user, pass string }{
		{"admin", "salah123"},
		{"tidak-ada", "password123"},
		{"admin", ""},
	} {
		if _, _, err := svc.Login(tc.user, tc.pass, "", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("Login(%q) err = %v, mau ErrInvalidCredentials", tc.user, err)
		}
	}
	// User di-disable: pesan tetap sama.
	admin, _ := svc.store.GetUserByUsername("admin")
	viewer, err := svc.CreateUser("viewer1", "password123", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DisableUser(admin.ID, viewer.ID); err != nil {
		t.Fatalf("DisableUser: %v", err)
	}
	if _, _, err := svc.Login("viewer1", "password123", "", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login user di-disable err = %v, mau generik", err)
	}
}

func TestCreateUserValidasi(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateUser("", "password123", "admin"); err == nil {
		t.Fatal("username kosong harus error")
	}
	if _, err := svc.CreateUser("a", "pendek", "admin"); err == nil {
		t.Fatal("password < 8 harus error")
	}
	if _, err := svc.CreateUser("a", "password123", "superadmin"); err == nil {
		t.Fatal("role bukan admin/viewer harus error")
	}
	if _, err := svc.CreateUser("duplikat", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser("DUPLIKAT", "password123", "admin"); !errors.Is(err, ErrUserExists) {
		t.Fatalf("username duplikat (case-insensitive) err = %v, mau ErrUserExists", err)
	}
}

func TestSesiKedaluwarsa(t *testing.T) {
	svc := NewService(store.NewMemoryStore(), Config{SessionTTL: 50 * time.Millisecond, SessionMaxAge: time.Hour})
	if _, err := svc.CreateUser("admin", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	_, token, err := svc.Login("admin", "password123", "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if _, _, err := svc.ValidateSession(token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("sesi kedaluwarsa err = %v, mau ErrSessionInvalid", err)
	}
}

func TestLogoutMembatalkanSesi(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateUser("admin", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	_, token, err := svc.Login("admin", "password123", "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Logout(token); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, _, err := svc.ValidateSession(token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("sesi setelah logout err = %v, mau ErrSessionInvalid", err)
	}
	// Logout tanpa token tidak error.
	if err := svc.Logout(""); err != nil {
		t.Fatalf("Logout kosong: %v", err)
	}
}

func TestRateLimitLogin(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateUser("admin", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	// 5 gagal.
	for i := 0; i < 5; i++ {
		if _, _, err := svc.Login("admin", "salah123", "", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("gagal ke-%d err = %v, mau ErrInvalidCredentials", i+1, err)
		}
	}
	// Ke-6, walau password benar, tetap 429.
	if _, _, err := svc.Login("admin", "password123", "", "127.0.0.1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("percobaan ke-6 err = %v, mau ErrRateLimited", err)
	}
	// IP lain tidak kena limit (kunci per username+IP).
	if _, _, err := svc.Login("admin", "password123", "", "127.0.0.2"); err != nil {
		t.Fatalf("IP lain harus bisa login: %v", err)
	}
}

func TestDisableUser(t *testing.T) {
	svc := testService(t)
	admin, err := svc.CreateUser("admin", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	admin2, err := svc.CreateUser("admin2", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := svc.CreateUser("viewer1", "password123", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	// Tidak bisa disable diri sendiri.
	if _, err := svc.DisableUser(admin.ID, admin.ID); !errors.Is(err, ErrCannotDisableSelf) {
		t.Fatalf("disable diri sendiri err = %v, mau ErrCannotDisableSelf", err)
	}
	// Tidak bisa disable user yang tidak ada.
	if _, err := svc.DisableUser(admin.ID, "id-tidak-ada"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("disable tidak ada err = %v, mau ErrUserNotFound", err)
	}
	// Disable viewer: sesi viewer ikut dicabut.
	_, viewerToken, err := svc.Login("viewer1", "password123", "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := svc.DisableUser(admin.ID, viewer.ID)
	if err != nil || !disabled.Disabled {
		t.Fatalf("DisableUser viewer: %v %+v", err, disabled)
	}
	if _, _, err := svc.ValidateSession(viewerToken); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("sesi viewer setelah disable err = %v, mau ErrSessionInvalid", err)
	}
	// Disable admin2 (masih ada admin lain) boleh; lalu admin terakhir
	// tidak boleh di-disable.
	if _, err := svc.DisableUser(admin.ID, admin2.ID); err != nil {
		t.Fatalf("disable admin2: %v", err)
	}
	if _, err := svc.DisableUser(admin2.ID, admin.ID); !errors.Is(err, ErrCannotDisableLastAdmin) {
		t.Fatalf("disable admin terakhir err = %v, mau ErrCannotDisableLastAdmin", err)
	}
}

func TestStepUp(t *testing.T) {
	svc := NewService(store.NewMemoryStore(), Config{StepUpTTL: 50 * time.Millisecond})
	user, err := svc.CreateUser("admin", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := svc.Login("admin", "password123", "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	_, sess, err := svc.ValidateSession(token)
	if err != nil {
		t.Fatal(err)
	}
	// Password salah -> generik.
	if _, _, err := svc.CreateStepUp(user, sess, "salah123", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("step-up password salah err = %v, mau ErrInvalidCredentials", err)
	}
	// Token benar -> valid untuk sesi itu.
	stepToken, _, err := svc.CreateStepUp(user, sess, "password123", "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateStepUp: %v", err)
	}
	if !svc.ValidateStepUp(sess.ID, stepToken) {
		t.Fatal("token step-up benar harus valid")
	}
	if svc.ValidateStepUp(sess.ID, "token-salah") {
		t.Fatal("token step-up salah harus tidak valid")
	}
	if svc.ValidateStepUp("sesi-lain", stepToken) {
		t.Fatal("token step-up terikat sesi itu saja")
	}
	// Kedaluwarsa -> tidak valid lagi.
	time.Sleep(80 * time.Millisecond)
	if svc.ValidateStepUp(sess.ID, stepToken) {
		t.Fatal("token step-up kedaluwarsa harus tidak valid")
	}
}

func TestOriginMatchesAppURL(t *testing.T) {
	svc := testService(t)
	if !svc.OriginMatchesAppURL("http://127.0.0.1:3101", "") {
		t.Fatal("Origin dashboard harus cocok")
	}
	if !svc.OriginMatchesAppURL("HTTP://127.0.0.1:3101", "") {
		t.Fatal("Origin dashboard uppercase scheme harus cocok")
	}
	if !svc.OriginMatchesAppURL("", "http://127.0.0.1:3101/") {
		t.Fatal("Referer dashboard harus cocok")
	}
	if !svc.OriginMatchesAppURL("   ", "http://127.0.0.1:3101/") {
		t.Fatal("Origin spasi saja harus jatuh ke Referer dashboard")
	}
	if svc.OriginMatchesAppURL("http://jahat.example", "") {
		t.Fatal("Origin lain tidak boleh cocok")
	}
	if svc.OriginMatchesAppURL("", "") {
		t.Fatal("tanpa Origin/Referer tidak boleh cocok")
	}
}

func TestLogPercobaanGagalTanpaPassword(t *testing.T) {
	svc := testService(t)
	const secretPass = "RahasiaSangatKuat123!"
	user, err := svc.CreateUser("admin", secretPass, "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := svc.Login("admin", secretPass, "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	_, sess, err := svc.ValidateSession(token)
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOut)

	const wrongPass = "TebakanRahasia999!"
	if _, _, err := svc.Login("admin", wrongPass, "", "10.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login gagal err = %v, mau ErrInvalidCredentials", err)
	}
	if _, _, err := svc.CreateStepUp(user, sess, wrongPass, "10.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("CreateStepUp gagal err = %v, mau ErrInvalidCredentials", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, "[auth] login gagal") || !strings.Contains(logged, "[auth] confirm gagal") {
		t.Fatalf("log harus mencatat login gagal dan confirm gagal, dapat:\n%s", logged)
	}
	if !strings.Contains(logged, `username="admin"`) || !strings.Contains(logged, "ip=10.0.0.1") {
		t.Fatalf("log harus mencatat username dan ip, dapat:\n%s", logged)
	}
	if strings.Contains(logged, wrongPass) || strings.Contains(logged, secretPass) {
		t.Fatalf("log TIDAK BOLEH mengandung password, dapat:\n%s", logged)
	}
}

func TestSlidingSessionMaxAge(t *testing.T) {
	svc := NewService(store.NewMemoryStore(), Config{
		SessionTTL:    40 * time.Millisecond,
		SessionMaxAge: 90 * time.Millisecond,
	})
	if _, err := svc.CreateUser("admin", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	_, token, err := svc.Login("admin", "password123", "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	_, sess, err := svc.ValidateSession(token)
	if err != nil {
		t.Fatalf("ValidateSession sebelum MaxAge harus lolos: %v", err)
	}
	maxExp := sess.CreatedAt.Add(90 * time.Millisecond)
	if sess.ExpiresAt.After(maxExp) {
		t.Fatalf("ExpiresAt (%v) tidak boleh melebihi CreatedAt + SessionMaxAge (%v)", sess.ExpiresAt, maxExp)
	}
	time.Sleep(80 * time.Millisecond)
	if _, _, err := svc.ValidateSession(token); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("ValidateSession setelah melewati SessionMaxAge err = %v, mau ErrSessionInvalid", err)
	}
}

func TestHashPasswordBcrypt(t *testing.T) {
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$2") {
		t.Fatalf("hash = %q, mau bcrypt ($2...)", hash)
	}
	if !checkPassword(hash, "password123") || checkPassword(hash, "lain12345") {
		t.Fatal("checkPassword salah")
	}
}

func TestChangePasswordCabutSemuaSesi(t *testing.T) {
	svc := testService(t)
	const oldPass = "PasswordLama123!"
	const newPass = "PasswordBaru456!"
	user, err := svc.CreateUser("admin", oldPass, "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, tok1, err := svc.Login("admin", oldPass, "ua-1", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	_, tok2, err := svc.Login("admin", oldPass, "ua-2", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(oldOut)

	const wrongOld = "SalahTebak999!"
	if err := svc.ChangePassword(user.ID, wrongOld, newPass, "10.0.0.2"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("ChangePassword old salah err = %v, mau ErrInvalidCredentials", err)
	}
	if strings.Contains(buf.String(), wrongOld) || strings.Contains(buf.String(), newPass) {
		t.Fatalf("log ganti password tidak boleh berisi password: %s", buf.String())
	}

	if err := svc.ChangePassword(user.ID, oldPass, newPass, "10.0.0.2"); err != nil {
		t.Fatalf("ChangePassword sukses: %v", err)
	}
	if _, _, err := svc.ValidateSession(tok1); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("sesi 1 setelah ganti password harus dicabut, err=%v", err)
	}
	if _, _, err := svc.ValidateSession(tok2); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("sesi 2 setelah ganti password harus dicabut, err=%v", err)
	}
	if _, _, err := svc.Login("admin", oldPass, "", "127.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login dengan password lama harus gagal, err=%v", err)
	}
	if _, _, err := svc.Login("admin", newPass, "", "127.0.0.1"); err != nil {
		t.Fatalf("login dengan password baru harus sukses: %v", err)
	}
}

func TestResetPasswordByUsernameCabutSemuaSesi(t *testing.T) {
	svc := testService(t)
	if _, err := svc.CreateUser("viewer1", "PasswordLama123!", "viewer"); err != nil {
		t.Fatal(err)
	}
	_, tok, err := svc.Login("viewer1", "PasswordLama123!", "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResetPasswordByUsername("viewer1", "PasswordBaru789!"); err != nil {
		t.Fatalf("ResetPasswordByUsername: %v", err)
	}
	if _, _, err := svc.ValidateSession(tok); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("sesi lama harus dicabut setelah reset CLI, err=%v", err)
	}
	if _, _, err := svc.Login("viewer1", "PasswordBaru789!", "", "127.0.0.1"); err != nil {
		t.Fatalf("login password baru setelah reset CLI: %v", err)
	}
}
