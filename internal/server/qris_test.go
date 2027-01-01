package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"gopay-merchant-go/internal/gobiz"
	"gopay-merchant-go/internal/qris"
	"gopay-merchant-go/internal/store"
)

func buildDummyStaticQRIS() string {
	fields := []qris.TLV{
		{Tag: "00", Value: "01"},
		{Tag: "01", Value: "11"},
		{Tag: "26", Value: "0014ID.CO.GOPAY.WW0118ID10200000000000010303UMI"},
		{Tag: "52", Value: "5411"},
		{Tag: "53", Value: "360"},
		{Tag: "58", Value: "ID"},
		{Tag: "59", Value: "TOKO DUMMY"},
		{Tag: "60", Value: "JAKARTA"},
		{Tag: "61", Value: "12345"},
	}
	var b strings.Builder
	for _, f := range fields {
		b.WriteString(f.Tag)
		fmt.Fprintf(&b, "%02d", len(f.Value))
		b.WriteString(f.Value)
	}
	b.WriteString("6304")
	fmt.Fprintf(&b, "%04X", qris.CRC16CCITT([]byte(b.String())))
	return b.String()
}

func qrisTestServer(t *testing.T, baseNow time.Time) (*Server, string, string) {
	t.Helper()
	static := buildDummyStaticQRIS()
	token := "QRIS-TOKEN-RAHASIA-TEST"
	cfg := testConfig(t, writeDummyData(t))
	cfg.QRISStaticPayload = static
	cfg.QRISDynamicToken = token
	cfg.QRISDynamicMaxTTLSeconds = 3600 // 1 jam untuk tes clamp
	srv := NewServer(cfg, store.NewMemoryStore())
	now := baseNow.UTC()
	srv.nowFn = func() time.Time { return now }
	return srv, static, token
}

func TestQRISDynamicAuthAndConfigErrors(t *testing.T) {
	baseNow := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	// Token kosong di server -> 500 QRIS_NOT_CONFIGURED di semua endpoint.
	cfgNoTok := testConfig(t, writeDummyData(t))
	cfgNoTok.QRISStaticPayload = buildDummyStaticQRIS()
	cfgNoTok.QRISDynamicToken = ""
	srvNoTok := NewServer(cfgNoTok, store.NewMemoryStore())
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/qris/dynamic"},
		{http.MethodGet, "/qris/dynamic/qris_abc"},
		{http.MethodPost, "/qris/dynamic/qris_abc/cancel"},
	} {
		status, body := doRequest(t, srvNoTok, tc.method, tc.path, []byte(`{}`), map[string]string{"Content-Type": "application/json"})
		if status != 500 || !strings.Contains(string(body), `"code":"QRIS_NOT_CONFIGURED"`) {
			t.Fatalf("%s %s token kosong = %d %s, mau 500 QRIS_NOT_CONFIGURED", tc.method, tc.path, status, body)
		}
	}

	// Token salah / tidak ada -> 401 UNAUTHORIZED di semua endpoint.
	srv, _, _ := qrisTestServer(t, baseNow)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/qris/dynamic"},
		{http.MethodGet, "/qris/dynamic/qris_abc"},
		{http.MethodPost, "/qris/dynamic/qris_abc/cancel"},
	} {
		status, body := doRequest(t, srv, tc.method, tc.path, []byte(`{}`), map[string]string{"Content-Type": "application/json"})
		if status != 401 || !strings.Contains(string(body), `"code":"UNAUTHORIZED"`) {
			t.Fatalf("%s %s tanpa token = %d %s, mau 401 UNAUTHORIZED", tc.method, tc.path, status, body)
		}
		status, body = doRequest(t, srv, tc.method, tc.path, []byte(`{}`), map[string]string{"Content-Type": "application/json", "Authorization": "Bearer SALAH"})
		if status != 401 || !strings.Contains(string(body), `"code":"UNAUTHORIZED"`) {
			t.Fatalf("%s %s token salah = %d %s, mau 401 UNAUTHORIZED", tc.method, tc.path, status, body)
		}
	}

	// Static payload kosong atau CRC rusak -> 503 QRIS_NOT_CONFIGURED.
	for _, badStatic := range []string{"", buildDummyStaticQRIS()[:len(buildDummyStaticQRIS())-4] + "0000"} {
		cfgBad := testConfig(t, writeDummyData(t))
		cfgBad.QRISDynamicToken = "TOK"
		cfgBad.QRISStaticPayload = badStatic
		srvBad := NewServer(cfgBad, store.NewMemoryStore())
		status, body := doRequest(t, srvBad, http.MethodPost, "/qris/dynamic",
			[]byte(`{"order_id":"o1","amount":25099,"expires_at":"2027-01-01T10:15:00Z"}`),
			map[string]string{"Content-Type": "application/json", "Authorization": "Bearer TOK"})
		if status != 503 || !strings.Contains(string(body), `"code":"QRIS_NOT_CONFIGURED"`) {
			t.Fatalf("static invalid (%q) = %d %s, mau 503 QRIS_NOT_CONFIGURED", badStatic, status, body)
		}
	}
}

func TestQRISDynamicValidation(t *testing.T) {
	baseNow := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	srv, _, token := qrisTestServer(t, baseNow)
	hdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token}

	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{"invalid json", `{bukan json`, "INVALID_REQUEST"},
		{"empty order_id", `{"order_id":"   ","amount":25099,"expires_at":"2027-01-01T10:15:00Z"}`, "INVALID_ORDER_ID"},
		{"missing amount", `{"order_id":"ORD-1","expires_at":"2027-01-01T10:15:00Z"}`, "INVALID_AMOUNT"},
		{"zero amount", `{"order_id":"ORD-1","amount":0,"expires_at":"2027-01-01T10:15:00Z"}`, "INVALID_AMOUNT"},
		{"negative amount", `{"order_id":"ORD-1","amount":-1,"expires_at":"2027-01-01T10:15:00Z"}`, "INVALID_AMOUNT"},
		{"invalid expires_at", `{"order_id":"ORD-1","amount":25099,"expires_at":"besok"}`, "INVALID_EXPIRES_AT"},
		{"past expires_at", `{"order_id":"ORD-1","amount":25099,"expires_at":"2027-01-01T09:59:59Z"}`, "EXPIRES_AT_IN_PAST"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := doRequest(t, srv, http.MethodPost, "/qris/dynamic", []byte(tc.body), hdr)
			if status != 400 || !strings.Contains(string(body), `"code":"`+tc.wantCode+`"`) {
				t.Fatalf("%s = %d %s, mau 400 %s", tc.name, status, body, tc.wantCode)
			}
		})
	}
}

func TestQRISDynamicLifecycleIdempotencyAndCancel(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	srv, _, token := qrisTestServer(t, now)
	srv.nowFn = func() time.Time { return now }
	hdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token}

	// 1. Happy path generate.
	reqBody := []byte(`{"order_id":"ORD-LIFE-1","amount":25099,"expires_at":"2027-01-01T10:15:00Z"}`)
	status, body := doRequest(t, srv, http.MethodPost, "/qris/dynamic", reqBody, hdr)
	if status != 200 {
		t.Fatalf("create = %d %s, mau 200", status, body)
	}
	var created struct {
		Payload   string `json:"payload"`
		Reference string `json:"reference"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created.Reference == "" || created.ExpiresAt != "2027-01-01T10:15:00Z" {
		t.Fatalf("created = %+v", created)
	}
	tlvs, err := qris.ValidatePayload(created.Payload)
	if err != nil {
		t.Fatalf("payload tidak valid: %v", err)
	}
	var tag01, tag54 string
	for _, item := range tlvs {
		if item.Tag == "01" {
			tag01 = item.Value
		}
		if item.Tag == "54" {
			tag54 = item.Value
		}
	}
	if tag01 != "12" || tag54 != "25099" {
		t.Fatalf("tag01=%q tag54=%q, mau 12 dan 25099", tag01, tag54)
	}

	// 2. Idempotency: request ulang aktif dengan order_id & amount sama mengembalikan QR sama.
	status, body2 := doRequest(t, srv, http.MethodPost, "/qris/dynamic", reqBody, hdr)
	if status != 200 || !strings.Contains(string(body2), created.Reference) || !strings.Contains(string(body2), created.Payload) {
		t.Fatalf("idempotent repeat = %d %s, mau sama dengan %+v", status, body2, created)
	}

	// 3. Konflik nominal untuk order_id yang sama -> 409 ORDER_AMOUNT_CONFLICT.
	status, bodyConflict := doRequest(t, srv, http.MethodPost, "/qris/dynamic",
		[]byte(`{"order_id":"ORD-LIFE-1","amount":25100,"expires_at":"2027-01-01T10:15:00Z"}`), hdr)
	if status != 409 || !strings.Contains(string(bodyConflict), `"code":"ORDER_AMOUNT_CONFLICT"`) {
		t.Fatalf("conflict = %d %s, mau 409 ORDER_AMOUNT_CONFLICT", status, bodyConflict)
	}

	// 4. GET status ACTIVE & 404.
	status, bodyNotFound := doRequest(t, srv, http.MethodGet, "/qris/dynamic/qris_tidak_ada", nil, hdr)
	if status != 404 || !strings.Contains(string(bodyNotFound), `"code":"QR_NOT_FOUND"`) {
		t.Fatalf("get missing = %d %s, mau 404 QR_NOT_FOUND", status, bodyNotFound)
	}
	status, bodyGet := doRequest(t, srv, http.MethodGet, "/qris/dynamic/"+created.Reference, nil, hdr)
	if status != 200 || !strings.Contains(string(bodyGet), `"status":"ACTIVE"`) {
		t.Fatalf("get active = %d %s, mau 200 ACTIVE", status, bodyGet)
	}

	// 5. Lewati expires_at -> GET status menjadi EXPIRED; repeat dengan expires_at lama -> 410 QR_EXPIRED.
	now = now.Add(16 * time.Minute)
	status, bodyExp := doRequest(t, srv, http.MethodGet, "/qris/dynamic/"+created.Reference, nil, hdr)
	if status != 200 || !strings.Contains(string(bodyExp), `"status":"EXPIRED"`) {
		t.Fatalf("get expired = %d %s, mau 200 EXPIRED", status, bodyExp)
	}
	status, bodyCancelExp := doRequest(t, srv, http.MethodPost, "/qris/dynamic/"+created.Reference+"/cancel", nil, hdr)
	if status != 409 || !strings.Contains(string(bodyCancelExp), `"code":"QR_EXPIRED"`) {
		t.Fatalf("cancel expired = %d %s, mau 409 QR_EXPIRED", status, bodyCancelExp)
	}
	status, bodyGone := doRequest(t, srv, http.MethodPost, "/qris/dynamic", reqBody, hdr)
	if status != 410 || !strings.Contains(string(bodyGone), `"code":"QR_EXPIRED"`) {
		t.Fatalf("repeat expired = %d %s, mau 410 QR_EXPIRED", status, bodyGone)
	}

	// 6. Regenerasi order_id kedaluwarsa dengan expires_at baru di masa depan (> maxTTL -> di-clamp).
	status, bodyRegen := doRequest(t, srv, http.MethodPost, "/qris/dynamic",
		[]byte(`{"order_id":"ORD-LIFE-1","amount":25099,"expires_at":"2027-01-01T15:00:00Z"}`), hdr)
	if status != 200 {
		t.Fatalf("regen = %d %s, mau 200", status, bodyRegen)
	}
	var regen struct {
		Reference string `json:"reference"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(bodyRegen, &regen); err != nil {
		t.Fatal(err)
	}
	if regen.Reference == created.Reference {
		t.Fatalf("regen harus membuat reference baru, masih %s", regen.Reference)
	}
	wantClamped := now.Add(time.Hour).Format(time.RFC3339)
	if regen.ExpiresAt != wantClamped {
		t.Fatalf("expires_at = %s, mau di-clamp ke %s", regen.ExpiresAt, wantClamped)
	}

	// 7. Cancel missing -> 404; cancel active -> 200 CANCELLED; cancel ulang -> 200 idempotent.
	status, _ = doRequest(t, srv, http.MethodPost, "/qris/dynamic/qris_tidak_ada/cancel", nil, hdr)
	if status != 404 {
		t.Fatalf("cancel missing = %d, mau 404", status)
	}
	status, bodyCancel := doRequest(t, srv, http.MethodPost, "/qris/dynamic/"+regen.Reference+"/cancel", nil, hdr)
	if status != 200 || !strings.Contains(string(bodyCancel), `"status":"CANCELLED"`) {
		t.Fatalf("cancel active = %d %s, mau 200 CANCELLED", status, bodyCancel)
	}
	status, bodyCancel2 := doRequest(t, srv, http.MethodPost, "/qris/dynamic/"+regen.Reference+"/cancel", nil, hdr)
	if status != 200 || !strings.Contains(string(bodyCancel2), `"status":"CANCELLED"`) {
		t.Fatalf("cancel repeat = %d %s, mau 200 CANCELLED", status, bodyCancel2)
	}
	// Repeat create setelah cancelled -> 409 QR_CANCELLED.
	status, bodyAfterCancel := doRequest(t, srv, http.MethodPost, "/qris/dynamic",
		[]byte(`{"order_id":"ORD-LIFE-1","amount":25099,"expires_at":"2027-01-01T11:00:00Z"}`), hdr)
	if status != 409 || !strings.Contains(string(bodyAfterCancel), `"code":"QR_CANCELLED"`) {
		t.Fatalf("create after cancel = %d %s, mau 409 QR_CANCELLED", status, bodyAfterCancel)
	}
}

func TestQRISDynamicNoSecretLeakAndAllowlistUnchanged(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	srv, staticPayload, token := qrisTestServer(t, now)
	hdr := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	status, body := doRequest(t, srv, http.MethodPost, "/qris/dynamic",
		[]byte(`{"order_id":"ORD-LOG-1","amount":25099,"expires_at":"2027-01-01T10:15:00Z"}`), hdr)
	if status != 200 {
		t.Fatalf("create = %d %s", status, body)
	}
	var created struct {
		Payload   string `json:"payload"`
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	_, _ = doRequest(t, srv, http.MethodGet, "/qris/dynamic/"+created.Reference, nil, hdr)
	_, _ = doRequest(t, srv, http.MethodPost, "/qris/dynamic/"+created.Reference+"/cancel", nil, hdr)

	logs := logBuf.String()
	for _, secret := range []string{staticPayload, created.Payload, token} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log membocorkan nilai rahasia %q:\n%s", secret, logs)
		}
	}

	// /ui/config hanya mengembalikan boolean qris_dynamic_configured, tanpa payload atau token.
	seedAdmin(t, srv)
	cookie := loginCookie(t, srv, "admin", "password123")
	status, cfgBody := doRequest(t, srv, http.MethodGet, "/ui/config", nil, map[string]string{"Cookie": cookie})
	if status != 200 {
		t.Fatalf("ui/config = %d %s", status, cfgBody)
	}
	if !strings.Contains(string(cfgBody), `"qris_dynamic_configured":true`) {
		t.Fatalf("ui/config harus memuat qris_dynamic_configured:true, dapat %s", cfgBody)
	}
	for _, forbidden := range []string{staticPayload, created.Payload, token, "QRIS_STATIC_PAYLOAD", "QRIS_DYNAMIC_TOKEN"} {
		if strings.Contains(string(cfgBody), forbidden) {
			t.Fatalf("ui/config membocorkan %q: %s", forbidden, cfgBody)
		}
	}

	// Allowlist GoBiz tetap 4 route read-only/auth.
	if len(gobiz.AllowedGobizPaths) != 4 {
		t.Fatalf("AllowedGobizPaths berubah: %d route, mau 4", len(gobiz.AllowedGobizPaths))
	}
}
