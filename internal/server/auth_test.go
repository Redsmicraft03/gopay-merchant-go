package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopay-merchant-go/internal/store"
)

// Helper auth untuk tes HTTP server (paket yang sama, akses srv.auth
// langsung untuk seed user — tidak lewat HTTP, karena user pertama
// dibuat admin/CLI).

// testSessionKeyBytes adalah kunci enkripsi sesi GoBiz untuk tes
// (32 byte tetap — BUKAN secret produksi).
var testSessionKeyBytes = []byte("0123456789abcdef0123456789abcdef")

func seedAdmin(t *testing.T, srv *Server) {
	t.Helper()
	if _, err := srv.auth.CreateUser("admin", "password123", "admin"); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
}

func seedViewer(t *testing.T, srv *Server) {
	t.Helper()
	if _, err := srv.auth.CreateUser("viewer1", "password123", "viewer"); err != nil {
		t.Fatalf("seed viewer: %v", err)
	}
}

// loginCookie login lewat HTTP dan mengembalikan nilai header Cookie
// ("gopay_session=...") untuk request berikutnya.
func loginCookie(t *testing.T, srv *Server, username, password string) string {
	t.Helper()
	status, body, headers := doRequestHeaders(t, srv, http.MethodPost, "/auth/login",
		[]byte(`{"username":"`+username+`","password":"`+password+`"}`),
		map[string]string{"Content-Type": "application/json"})
	if status != 200 {
		t.Fatalf("login %s = %d %s, mau 200", username, status, body)
	}
	setCookie := headers.Get("Set-Cookie")
	if !strings.Contains(setCookie, "gopay_session=") {
		t.Fatalf("login %s tidak memasang cookie sesi: %q", username, setCookie)
	}
	cookie := strings.SplitN(setCookie, ";", 2)[0]
	if !strings.Contains(string(body), `"username":"`+username+`"`) {
		t.Fatalf("login %s body = %s, mau berisi username", username, body)
	}
	return cookie
}

func doRequestHeaders(t *testing.T, srv *Server, method, path string, body []byte, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := srv.App().Test(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, res.Header
}

func TestAuthLoginSuksesDanGagal(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	// Sukses: 200 + Set-Cookie + user tanpa hash.
	status, body, headers := doRequestHeaders(t, srv, http.MethodPost, "/auth/login",
		[]byte(`{"username":"admin","password":"password123"}`),
		map[string]string{"Content-Type": "application/json"})
	if status != 200 {
		t.Fatalf("login sukses = %d %s, mau 200", status, body)
	}
	if !strings.Contains(headers.Get("Set-Cookie"), "gopay_session=") || !strings.Contains(headers.Get("Set-Cookie"), "HttpOnly") {
		t.Fatalf("Set-Cookie = %q, mau gopay_session HttpOnly", headers.Get("Set-Cookie"))
	}
	if strings.Contains(string(body), "password123") || strings.Contains(string(body), "$2") {
		t.Fatalf("response login mengandung password/hash: %s", body)
	}
	// User di-disable -> 401 generik yang sama.
	adminUser, err := srv.store.GetUserByUsername("admin")
	if err != nil || adminUser == nil {
		t.Fatalf("ambil admin: %v", err)
	}
	disabledUser, err := srv.auth.CreateUser("disabled1", "password123", "viewer")
	if err != nil {
		t.Fatalf("buat disabled1: %v", err)
	}
	if _, err := srv.auth.DisableUser(adminUser.ID, disabledUser.ID); err != nil {
		t.Fatalf("disable disabled1: %v", err)
	}
	// Gagal: 401 generik, sama untuk password salah, user tidak ada, dan user di-disable.
	for _, payload := range []string{
		`{"username":"admin","password":"salah123"}`,
		`{"username":"tidak-ada","password":"password123"}`,
		`{"username":"disabled1","password":"password123"}`,
	} {
		status, body := doRequest(t, srv, http.MethodPost, "/auth/login", []byte(payload), map[string]string{"Content-Type": "application/json"})
		if status != 401 || !strings.Contains(string(body), "username atau password salah") {
			t.Fatalf("login gagal = %d %s, mau 401 generik", status, body)
		}
	}
	// Field kosong -> 400.
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/login", []byte(`{"username":"","password":""}`), map[string]string{"Content-Type": "application/json"})
	if status != 400 {
		t.Fatalf("login kosong = %d, mau 400", status)
	}
}

func TestRouteLindungTanpaCookie401(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	for _, path := range []string{"/", "/proposals", "/audit", "/ui/config", "/notified-orders", "/auth/me"} {
		status, body := doRequest(t, srv, http.MethodGet, path, nil, nil)
		if status != 401 || !strings.Contains(string(body), "unauthorized") {
			t.Fatalf("GET %s tanpa cookie = %d %s, mau 401 unauthorized", path, status, body)
		}
	}
	// Dengan cookie valid, route lindung terbuka.
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	for _, path := range []string{"/", "/proposals", "/audit", "/ui/config", "/notified-orders", "/auth/me"} {
		status, _ := doRequest(t, srv, http.MethodGet, path, nil, map[string]string{"Cookie": cookie})
		if status != 200 {
			t.Fatalf("GET %s dengan cookie = %d, mau 200", path, status)
		}
	}
}

func TestCookieKedaluwarsa401(t *testing.T) {
	cfg := testConfig(t, writeDummyData(t))
	cfg.SessionTTL = 50 * time.Millisecond
	srv := NewServer(cfg, store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	time.Sleep(120 * time.Millisecond)
	status, _ := doRequest(t, srv, http.MethodGet, "/auth/me", nil, map[string]string{"Cookie": cookie})
	if status != 401 {
		t.Fatalf("cookie kedaluwarsa = %d, mau 401", status)
	}
}

func TestLogout(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	// Logout tanpa sesi tetap 200.
	status, body := doRequest(t, srv, http.MethodPost, "/auth/logout", nil, nil)
	if status != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("logout tanpa sesi = %d %s, mau 200 ok", status, body)
	}
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/logout", nil, map[string]string{"Cookie": cookie})
	if status != 200 {
		t.Fatalf("logout = %d, mau 200", status)
	}
	// Cookie lama tidak bisa dipakai lagi.
	status, _ = doRequest(t, srv, http.MethodGet, "/auth/me", nil, map[string]string{"Cookie": cookie})
	if status != 401 {
		t.Fatalf("cookie setelah logout = %d, mau 401", status)
	}
}

func TestViewer403DiRouteAdmin(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	seedViewer(t, srv)
	cookie := loginCookie(t, srv, "viewer1", "password123")
	// Viewer boleh baca dashboard.
	status, _ := doRequest(t, srv, http.MethodGet, "/proposals", nil, map[string]string{"Cookie": cookie})
	if status != 200 {
		t.Fatalf("viewer GET /proposals = %d, mau 200", status)
	}
	// Viewer tidak boleh: kelola user, action reserve.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/auth/users"},
		{http.MethodPost, "/auth/users"},
		{http.MethodPost, "/auth/users/id-dummy/disable"},
		{http.MethodPost, "/ui/reserve"},
	} {
		status, body := doRequest(t, srv, tc.method, tc.path, []byte(`{"order_id":"O","price":1000}`), map[string]string{"Content-Type": "application/json", "Cookie": cookie})
		if status != 403 || !strings.Contains(string(body), "forbidden") {
			t.Fatalf("%s %s viewer = %d %s, mau 403 forbidden", tc.method, tc.path, status, body)
		}
	}
}

func TestRateLimitLoginHTTP(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	for i := 0; i < 5; i++ {
		status, _ := doRequest(t, srv, http.MethodPost, "/auth/login", []byte(`{"username":"admin","password":"salah123"}`), map[string]string{"Content-Type": "application/json"})
		if status != 401 {
			t.Fatalf("gagal ke-%d = %d, mau 401", i+1, status)
		}
	}
	status, body := doRequest(t, srv, http.MethodPost, "/auth/login", []byte(`{"username":"admin","password":"password123"}`), map[string]string{"Content-Type": "application/json"})
	if status != 429 || !strings.Contains(string(body), "terlalu banyak percobaan") {
		t.Fatalf("percobaan ke-6 (password benar) = %d %s, mau 429", status, body)
	}
}

func TestHealthDanMutationsTetapTerbuka(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	status, _ := doRequest(t, srv, http.MethodGet, "/health", nil, nil)
	if status != 200 {
		t.Fatalf("health tanpa login = %d, mau 200", status)
	}
	status, _ = doRequest(t, srv, http.MethodGet, "/mutations", nil, nil)
	if status != 200 {
		t.Fatalf("mutations tanpa login = %d, mau 200", status)
	}
}

func TestStepUpAction(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	reserve := []byte(`{"order_id":"ORDER-STEP-001","price":1000}`)
	ct := map[string]string{"Content-Type": "application/json", "Cookie": cookie}
	// Dari origin lain tanpa token step-up -> 401 konfirmasi.
	status, body := doRequest(t, srv, http.MethodPost, "/ui/reserve", reserve,
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://jahat.example"})
	if status != 401 || !strings.Contains(string(body), "konfirmasi password diperlukan") {
		t.Fatalf("action origin lain tanpa step-up = %d %s, mau 401 konfirmasi", status, body)
	}
	// Tanpa Origin sama sekali juga wajib step-up.
	status, _ = doRequest(t, srv, http.MethodPost, "/ui/reserve", reserve, ct)
	if status != 401 {
		t.Fatalf("action tanpa Origin tanpa step-up = %d, mau 401", status)
	}
	// Minta token step-up (password salah -> 401 generik).
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/confirm", []byte(`{"password":"salah123"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie})
	if status != 401 {
		t.Fatalf("confirm password salah = %d, mau 401", status)
	}
	// Token step-up benar -> action dari origin lain jalan.
	status, body = doRequest(t, srv, http.MethodPost, "/auth/confirm", []byte(`{"password":"password123"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie})
	if status != 200 {
		t.Fatalf("confirm = %d %s, mau 200", status, body)
	}
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	stepToken, _ := parsed["step_up_token"].(string)
	if stepToken == "" {
		t.Fatalf("confirm tidak mengembalikan step_up_token: %s", body)
	}
	status, _ = doRequest(t, srv, http.MethodPost, "/ui/reserve", reserve,
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://jahat.example", "X-Step-Up-Token": stepToken})
	if status != 200 {
		t.Fatalf("action dengan step-up = %d, mau 200", status)
	}
	// Dari origin dashboard + sesi valid -> jalan tanpa step-up.
	status, _ = doRequest(t, srv, http.MethodPost, "/ui/reserve", []byte(`{"order_id":"ORDER-STEP-002","price":1000}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 200 {
		t.Fatalf("action dari origin dashboard = %d, mau 200", status)
	}
	// Token step-up salah -> 401.
	status, _ = doRequest(t, srv, http.MethodPost, "/ui/reserve", []byte(`{"order_id":"ORDER-STEP-003","price":1000}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://jahat.example", "X-Step-Up-Token": "salah"})
	if status != 401 {
		t.Fatalf("action step-up salah = %d, mau 401", status)
	}
}

func TestStepUpTerikatSesi(t *testing.T) {
	// Token step-up terikat sesi itu saja: token dari sesi admin
	// tidak berlaku untuk sesi admin2. (Kedawarsa waktu diuji di
	// level service: TestStepUp di internal/auth.)
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	// Token dibuat lewat service dengan TTL default 10 menit — untuk
	// menguji kedaluwarsa, token untuk sesi lain tidak berlaku
	// (terikat sesi itu saja) + token salah ditolak.
	// (Kedawarsa waktu diuji di level service: TestStepUp.)
	status, body := doRequest(t, srv, http.MethodPost, "/auth/confirm", []byte(`{"password":"password123"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie})
	if status != 200 {
		t.Fatalf("confirm = %d %s, mau 200", status, body)
	}
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	stepToken, _ := parsed["step_up_token"].(string)
	// Logout -> sesi (dan step-up-nya) mati; token step-up lama tidak berlaku.
	if _, err := srv.auth.CreateUser("admin2", "password123", "admin"); err != nil {
		t.Fatal(err)
	}
	cookie2 := loginCookie(t, srv, "admin2", "password123")
	status, _ = doRequest(t, srv, http.MethodPost, "/ui/reserve", []byte(`{"order_id":"ORDER-STEP-004","price":1000}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie2, "Origin": "http://jahat.example", "X-Step-Up-Token": stepToken})
	if status != 401 {
		t.Fatalf("step-up sesi lain = %d, mau 401", status)
	}
}

func TestNotifyOrderTokenPush(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	push := []byte(`{"order_id":"ORDER-PUSH-TOKEN","total":12876,"price":12000,"mdr":876,"fee":0}`)
	ct := "application/json"
	// Tanpa token -> 401.
	status, _ := doRequest(t, srv, http.MethodPost, "/notify-order", push, map[string]string{"Content-Type": ct})
	if status != 401 {
		t.Fatalf("notify tanpa token = %d, mau 401", status)
	}
	// Token salah -> 401.
	status, _ = doRequest(t, srv, http.MethodPost, "/notify-order", push, map[string]string{"Content-Type": ct, "Authorization": "Bearer SALAH"})
	if status != 401 {
		t.Fatalf("notify token salah = %d, mau 401", status)
	}
	// Token benar -> 200 seperti sebelumnya.
	status, body := doRequest(t, srv, http.MethodPost, "/notify-order", push, map[string]string{"Content-Type": ct, "Authorization": "Bearer TOKEN-PUSH-TEST"})
	if status != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("notify token benar = %d %s, mau 200 ok", status, body)
	}
	// Token kosong di server -> endpoint mati 500.
	cfg := testConfig(t, writeDummyData(t))
	cfg.NotifyPushToken = ""
	srv2 := NewServer(cfg, store.NewMemoryStore())
	status, body = doRequest(t, srv2, http.MethodPost, "/notify-order", push, map[string]string{"Content-Type": ct, "Authorization": "Bearer TOKEN-PUSH-TEST"})
	if status != 500 || !strings.Contains(string(body), "konfigurasi-tidak-valid") {
		t.Fatalf("notify token server kosong = %d %s, mau 500 konfigurasi-tidak-valid", status, body)
	}
}

func TestManajemenUserAdmin(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	// Buat user: dari origin dashboard (tanpa step-up) -> 201.
	status, body := doRequest(t, srv, http.MethodPost, "/auth/users",
		[]byte(`{"username":"viewer2","password":"password123","role":"viewer"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 201 {
		t.Fatalf("buat user = %d %s, mau 201", status, body)
	}
	if strings.Contains(string(body), "$2") {
		t.Fatalf("response buat user mengandung hash: %s", body)
	}
	var created map[string]any
	_ = json.Unmarshal(body, &created)
	createdUser, _ := created["user"].(map[string]any)
	viewerID, _ := createdUser["id"].(string)
	// Duplikat -> 409.
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/users",
		[]byte(`{"username":"viewer2","password":"password123","role":"viewer"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 409 {
		t.Fatalf("buat user duplikat = %d, mau 409", status)
	}
	// Password < 8 -> 400.
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/users",
		[]byte(`{"username":"x","password":"pendek","role":"viewer"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 400 {
		t.Fatalf("buat user password pendek = %d, mau 400", status)
	}
	// Role tidak valid -> 400.
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/users",
		[]byte(`{"username":"x","password":"password123","role":"super"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 400 {
		t.Fatalf("buat user role salah = %d, mau 400", status)
	}
	// Daftar user: tanpa hash.
	status, body = doRequest(t, srv, http.MethodGet, "/auth/users", nil, map[string]string{"Cookie": cookie})
	if status != 200 || strings.Contains(string(body), "$2") {
		t.Fatalf("daftar user = %d %s, mau 200 tanpa hash", status, body)
	}
	// Disable viewer -> 200, disabled true.
	status, body = doRequest(t, srv, http.MethodPost, "/auth/users/"+viewerID+"/disable", nil,
		map[string]string{"Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 200 || !strings.Contains(string(body), `"disabled":true`) {
		t.Fatalf("disable viewer = %d %s, mau 200 disabled true", status, body)
	}
	// Disable user tidak ada -> 404.
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/users/id-tidak-ada/disable", nil,
		map[string]string{"Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 404 {
		t.Fatalf("disable tidak ada = %d, mau 404", status)
	}
	// Disable diri sendiri -> 400.
	me, err := srv.auth.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	var adminID string
	for _, u := range me {
		if u.Username == "admin" {
			adminID = u.ID
		}
	}
	status, _ = doRequest(t, srv, http.MethodPost, "/auth/users/"+adminID+"/disable", nil,
		map[string]string{"Cookie": cookie, "Origin": "http://127.0.0.1:3101"})
	if status != 400 {
		t.Fatalf("disable diri sendiri = %d, mau 400", status)
	}
}

func TestLoginPage(t *testing.T) {
	// Dulu bernama TestLoginPageBelumAda dan mengharapkan 404 karena
	// web/login.html belum dibuat Frontend. Kini file itu ada (desain
	// §5.1 + §8), jadi handler yang benar mengembalikan 200 + HTML
	// login bila file ada, dan 404 JSON bila file tidak ada. Tes ini
	// menguji kedua cabang itu.
	t.Run("file ada", func(t *testing.T) {
		srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
		status, body := doRequest(t, srv, http.MethodGet, "/login", nil, nil)
		if status != 200 {
			t.Fatalf("GET /login = %d, mau 200", status)
		}
		if !strings.Contains(string(body), `id="login-form"`) ||
			!strings.Contains(string(body), `/auth/login`) {
			t.Fatalf("GET /login body tidak berisi form login: %.200s", body)
		}
	})

	t.Run("file tidak ada", func(t *testing.T) {
		// UIPath menunjuk direktori tanpa login.html -> 404 JSON,
		// bukan crash.
		cfg := testConfig(t, writeDummyData(t))
		cfg.UIPath = filepath.Join(t.TempDir(), "ui.html")
		srv := NewServer(cfg, store.NewMemoryStore())
		status, body := doRequest(t, srv, http.MethodGet, "/login", nil, nil)
		if status != 404 || !strings.Contains(string(body), "not-found") {
			t.Fatalf("GET /login tanpa file = %d %s, mau 404 not-found", status, body)
		}
	})
}

func TestRateLimitConfirmHTTP(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	headers := map[string]string{"Content-Type": "application/json", "Cookie": cookie}
	for i := 0; i < 5; i++ {
		status, _ := doRequest(t, srv, http.MethodPost, "/auth/confirm", []byte(`{"password":"salah123"}`), headers)
		if status != 401 {
			t.Fatalf("confirm gagal ke-%d = %d, mau 401", i+1, status)
		}
	}
	status, body := doRequest(t, srv, http.MethodPost, "/auth/confirm", []byte(`{"password":"password123"}`), headers)
	if status != 429 || !strings.Contains(string(body), "terlalu banyak percobaan") {
		t.Fatalf("confirm ke-6 (password benar) = %d %s, mau 429", status, body)
	}
}

func TestStepUpUserManagement(t *testing.T) {
	srv := NewServer(testConfig(t, writeDummyData(t)), store.NewMemoryStore())
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	createPayload := []byte(`{"username":"viewer_stepup","password":"password123","role":"viewer"}`)

	// POST /auth/users dari origin lain tanpa step-up -> 401 konfirmasi.
	status, body := doRequest(t, srv, http.MethodPost, "/auth/users", createPayload,
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://jahat.example"})
	if status != 401 || !strings.Contains(string(body), "konfirmasi password diperlukan") {
		t.Fatalf("POST /auth/users tanpa step-up = %d %s, mau 401 konfirmasi", status, body)
	}

	// Ambil token step-up.
	status, body = doRequest(t, srv, http.MethodPost, "/auth/confirm", []byte(`{"password":"password123"}`),
		map[string]string{"Content-Type": "application/json", "Cookie": cookie})
	if status != 200 {
		t.Fatalf("confirm = %d %s, mau 200", status, body)
	}
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	stepToken, _ := parsed["step_up_token"].(string)
	if stepToken == "" {
		t.Fatalf("confirm tidak mengembalikan step_up_token: %s", body)
	}

	// POST /auth/users dengan step-up -> 201.
	status, body = doRequest(t, srv, http.MethodPost, "/auth/users", createPayload,
		map[string]string{"Content-Type": "application/json", "Cookie": cookie, "Origin": "http://jahat.example", "X-Step-Up-Token": stepToken})
	if status != 201 {
		t.Fatalf("POST /auth/users dengan step-up = %d %s, mau 201", status, body)
	}
	var created map[string]any
	_ = json.Unmarshal(body, &created)
	createdUser, _ := created["user"].(map[string]any)
	targetID, _ := createdUser["id"].(string)
	if targetID == "" {
		t.Fatalf("user baru tidak mengembalikan id: %s", body)
	}

	// POST /auth/users/:id/disable dari origin lain tanpa step-up -> 401.
	status, body = doRequest(t, srv, http.MethodPost, "/auth/users/"+targetID+"/disable", nil,
		map[string]string{"Cookie": cookie, "Origin": "http://jahat.example"})
	if status != 401 || !strings.Contains(string(body), "konfirmasi password diperlukan") {
		t.Fatalf("disable tanpa step-up = %d %s, mau 401 konfirmasi", status, body)
	}

	// POST /auth/users/:id/disable dengan step-up yang sama (tidak sekali pakai) -> 200.
	status, body = doRequest(t, srv, http.MethodPost, "/auth/users/"+targetID+"/disable", nil,
		map[string]string{"Cookie": cookie, "Origin": "http://jahat.example", "X-Step-Up-Token": stepToken})
	if status != 200 || !strings.Contains(string(body), `"disabled":true`) {
		t.Fatalf("disable dengan step-up = %d %s, mau 200 disabled true", status, body)
	}
}
