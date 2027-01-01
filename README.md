# gopay-merchant-go

Sensor pembayaran GoBiz + pengirim mutasi QRIS (**push-only**) untuk
backend apa pun. Aplikasi **independen** — bukan bagian dari produk
atau tim mana pun; siapa pun bisa memakai dengan backend sendiri.
Satu perintah menjalankan server dashboard, sensor GoBiz, dan pengirim
mutasi QRIS ke `POST /api/payment/notification` — dalam **satu proses**.

Cara kerja singkat: pelanggan membayar order lewat QRIS GoPay
→ sensor mengecek mutasi QRIS GoBiz berkala → setiap transaksi QRIS baru
dalam batas skew waktu dikirim ke backend (`POST /api/payment/notification`)
dengan dedupe durable per `transaction_id` → backend mencocokkan nominal
penuh dan mengkredit saldo pengguna.
Robot ini **tidak pernah** mengkredit saldo sendiri, **tidak pernah**
mengakses database backend langsung, dan **tidak** membuat kode unik.

> **Peringatan jujur:** koneksi GoBiz di sini **meniru dashboard web
> GoBiz, bukan API partner resmi** Meta/GoBiz. Pakai akun merchant
> GoPay sendiri, dan jaga file sesi (`.gobiz-session.json`) seperti
> password — jangan dibagikan atau di-commit.

---

## Cara pakai (tutorial)

Jalankan semuanya **dari folder proyek** (file `.env`, sesi,
`web/`, dan `data/` dibaca relatif dari folder ini).

### 1. Siapkan

Prasyarat:

- Go **>= 1.26** (`go version` untuk mengecek).
- Backend kamu jalan (default `http://localhost:8080`) dan menyediakan
  dua endpoint internal (lihat [Kontrak backend](#kontrak-backend)).
- Akun GoBiz/GoPay merchant + nomor HP yang bisa menerima OTP
  (untuk login pertama).
- Postgres (opsional tapi disarankan) — tanpa itu, klaim dan
  reservasi hanya tersimpan di memori dan **hilang saat restart**.

```powershell
# Masuk folder proyek
cd gopay-merchant-go

# Salin contoh konfigurasi, lalu isi nilainya
copy .env.example .env
```

Yang wajib diisi di `.env` (nilai lain boleh default dulu):

| Variabel | Untuk apa |
|---|---|
| `PUSH_ENABLED` | `true` untuk mengaktifkan loop sensor push QRIS (bisa diubah runtime via `POST /ui/config`). |
| `PUSH_BACKEND_BASE_URL` | Alamat backend tujuan `POST /api/payment/notification` (bisa diubah runtime). |
| `PUSH_DEVICE_TOKEN` | Device token `tdt_...` untuk `POST /api/payment/notification` (bisa diubah runtime tanpa restart). |
| `PUSH_INTERVAL_MS` | Interval polling sensor push dalam ms (default `3000`; min `1000`). |
| `PUSH_MAX_SKEW_SECONDS` | Batas skew waktu transaksi ke backend dalam detik (default `300`; min `30`). |
| `MUTATIONS_REQUIRE_AUTH` | Bila `true`, `GET /mutations` wajib `Bearer <POLLER_INTERNAL_TOKEN>` atau sesi login. **Wajib `true` bila `/mutations` diakses dari non-localhost** (mis. mode pull dari backend / reverse proxy / tunnel); default `false` hanya aman untuk bind `127.0.0.1`. |
| `QRIS_DYNAMIC_TOKEN` | Token mesin Bearer terpisah khusus untuk endpoint `/qris/dynamic*`. Kosong → endpoint membalas `500 QRIS_NOT_CONFIGURED`. |
| `QRIS_STATIC_PAYLOAD` | Payload QRIS statis merchant (EMVCo valid, berakhiran CRC-16 Tag `63`) untuk konversi static-to-dynamic. Kosong/tidak valid → `503 QRIS_NOT_CONFIGURED`. Tidak pernah dikirim ke `/ui/config` atau log. |
| `QRIS_DYNAMIC_MAX_TTL_SECONDS` | Batas maksimum masa berlaku `expires_at` QRIS dinamis dalam detik (default `86400` = 24 jam). |
| `SOURCE` | `gobiz` untuk mutasi asli, `mock` untuk data dummy. |
| `DATABASE_URL` | DSN Postgres (mis. `postgres://user:pass@localhost:5432/gopay_merchant`). Buat databasenya dulu. Tanpa ini, user/klaim/dedupe hanya di memori. |
| `GOBIZ_SESSION_KEY` | Kunci enkripsi sesi GoBiz: base64 dari 32 byte acak. Cara buat (PowerShell): `[Convert]::ToBase64String((1..32 \| ForEach-Object { Get-Random -Maximum 256 }))` — atau lihat `.env.example`. |
| `POLLER_INTERNAL_TOKEN` | Token mesin untuk `/inquiry`, `/status` (dan `/mutations` bila `MUTATIONS_REQUIRE_AUTH=true`). |
| `NOTIFY_PUSH_TOKEN` | Token push dari backend untuk `/notify-order`. |
| `BACKEND_BASE_URL` | Fallback alamat backend (default `http://localhost:8080`). |
| `SESSION_TTL` | Masa sesi dashboard (default 12 jam, maks 7 hari). |
| `SESSION_COOKIE_SECURE` | `true` bila diakses lewat HTTPS. |
| `APP_URL` | Origin dashboard (default `http://127.0.0.1:3101`). |

### 2. Login GoBiz (sekali saja)

```powershell
go run ./cmd/login
```

Ketik nomor HP merchant GoBiz, lalu OTP dari HP kamu (OTP tidak
disimpan di mana pun). Berhasil: sesi tersimpan terenkripsi di
`.gobiz-session.json` (AES-256-GCM, kunci dari `GOBIZ_SESSION_KEY`).
Tanpa kunci yang benar, sesi tidak bisa dipakai — wajib login ulang
OTP. Ini disengaja, bukan bug.

### 3. Buat akun admin dashboard (sekali saja)

Tanpa akun ini dashboard tidak bisa dibuka. Tidak ada password
default.

```powershell
# Buat admin pertama (password diminta interaktif, tidak tampil)
go run ./cmd/user create --username admin

# Akun baca saja (viewer): tambah --role viewer
go run ./cmd/user create --username pantau --role viewer

# Ganti password user (mencabut SEMUA sesi user itu)
go run ./cmd/user passwd --username admin
```

> **Penting:** tanpa `DATABASE_URL`, user yang dibuat CLI ini hanya
> hidup di memori proses CLI itu dan hilang. Isi `DATABASE_URL`
> dulu untuk user permanen.

### 4. Jalankan server

```powershell
# Cara utama: server + wire loop dalam 1 proses, 1 terminal
go run ./cmd/server

# Atau build binary dulu, baru jalankan
go build -o gopay-merchant-go-server.exe ./cmd/server
.\gopay-merchant-go-server.exe
```

Kalau log menampilkan `Push worker AKTIF` (atau diubah runtime lewat
`POST /ui/config` tanpa restart), sensor memeriksa mutasi QRIS GoBiz
dan mengirimkannya ke `POST /api/payment/notification` backend.
Wire loop lama (`pending-orders`/`settlements`) dan `/mdr/reserve`
dinonaktifkan (alokasi kode unik milik backend).

> **Jangan jalankan `go run ./cmd/wire -loop` bersamaan dengan
> server.** Server sudah menjalankan wire loop yang sama di dalam
> prosesnya. Dua loop akan memeriksa order yang sama — pengaman
> ganda di backend (penolakan reuse `transaction_id`) mencegah
> kredit dobel, tapi log jadi berisik dan siklusnya ganda.
> Berhenti bersih: `Ctrl+C`.
>
> `go run ./cmd/wire` (tanpa `-loop`) hanya untuk tes: menjalankan
> SATU siklus saja, dan server harus MATI saat itu.

### 5. Buka dashboard dan login

Buka di browser (dari mesin yang sama): `http://127.0.0.1:3101/`

Belum login → diarahkan ke halaman login (`/login`, judul
"Login — Poller GoBiz"): isi Username + Password → tombol
"Masuk". Berhasil: masuk dashboard ("Poller GoBiz — Dashboard",
tertulis "Login sebagai admin (admin)").

Tanpa login, yang terbuka hanya `GET /health` dan `GET /mutations`
(baca uang masuk — aturan lead). Semua endpoint lain menjawab
`401 {"error":"unauthorized"}`.

| Peran | Bisa apa |
|---|---|
| `admin` | Semua yang bisa dilakukan `viewer`, plus: membuat/menonaktifkan user dan mengubah konfigurasi runtime (`POST /ui/config`). |
| `viewer` | Membaca dashboard: `/proposals`, `/audit`, `/mutations`, `/ui/config`, `/notified-orders`. |

Cek siapa yang login (wajib login):

```powershell
curl http://127.0.0.1:3101/auth/me
# {"user":{"disabled":false,"id":"...","role":"admin","username":"admin"}}
```

### 6. Cek uang masuk

Di dashboard, bagian **Riwayat pembayaran GoBiz** (baca saja):
isi filter Dari/Sampai (kosong = 24 jam terakhir di mode gobiz)
dan/atau Filter nominal, lalu klik **Muat riwayat**. Tabel
menampilkan mutasi terbaru dulu, termasuk yang tidak cocok dengan
order mana pun. Tombol ini **tidak** memajukan klaim, tidak
mengkredit, tidak mengubah status order.

Lewat terminal:

```powershell
curl http://127.0.0.1:3101/mutations
# {"count":0,"mutations":[],"source":"gobiz", ...}  (0 bila belum ada pembayaran)

curl http://127.0.0.1:3101/health
# {"status":"ok","service":"gopay-merchant-go-poller","version":"1.0.0","port":3101, ...}
```

Bagian **Status & Observabilitas Push** di dashboard menampilkan
indikator kesehatan service (`healthy`, `push_status`), waktu poll & push
terakhir sukses, jumlah antrean pending, jumlah `manual_backlog` (>5 menit),
dan `listing_lag_seconds` (tombol **Muat ulang status**).

### 7. Konfigurasi runtime + step-up (tanpa restart)

Di dashboard, bagian **Konfigurasi Runtime** (khusus `admin`):

1. Atur `push_enabled`, `push_base_url`, `push_device_token` (kosongkan
   bila tidak mengganti), `push_interval_ms`, dan `push_max_skew_seconds`.
2. Klik **Simpan konfigurasi runtime**.
3. Jika aksi datang dari luar origin dashboard yang cocok dengan `APP_URL`,
   dialog **Konfirmasi password** muncul (step-up 10 menit) → isi password
   lalu klik **Konfirmasi**.
4. Konfigurasi aktif langsung tanpa restart server; `push_device_token`
   tidak pernah ditampilkan ulang oleh server.

### 8. Logout

Klik tombol **Keluar** di kanan atas header dashboard. Berhasil:
kembali ke halaman login dengan field kosong, sesi berakhir.
Request berikutnya tanpa sesi menjawab `401`.

### 9. Pakai endpoint inquiry & status (untuk backend)

Dua endpoint mesin ini untuk backend yang memanggil poller
(wajib `Authorization: Bearer <POLLER_INTERNAL_TOKEN>`):

**Inquiry sinkron** — tanyakan apakah ada mutasi yang cocok
dengan satu order, tanpa menunggu siklus wire:

```powershell
curl -X POST http://127.0.0.1:3101/inquiry `
  -H "Authorization: Bearer <POLLER_INTERNAL_TOKEN>" `
  -H "Content-Type: application/json" `
  -d '{"order_id":"ORDER-1","total_snapshot":101623,"status":"PENDING","created_at":"2026-12-07T13:00:00Z","expiry_at":"2026-12-07T14:00:00Z","grace_end_at":"2026-12-07T14:15:00Z"}'
# {"order_id":"ORDER-1","matched":true,"transaction_id":"...","amount":101623,
#  "transacted_at":"...","mdr_cocok":null,"reason":"nominal-persis","checked_at":"..."}
```

Aturan: nominal diperlakukan **opaque** — wajib hanya `order_id`,
`total_snapshot`, `status` (`PENDING` atau `EXPIRED` dalam masa tenggang
`created_at <= transacted_at <= grace_end_at`), dan timestamp; `price`/`fee`/`mdr`
opsional dan tidak divalidasi ulang oleh poller (model fee 0,3% dan
validasi 199..1999 tidak dipakai).
Di mode gobiz tidak ada fallback mock: error GoBiz → 500.

**Check status** — tanyakan status pencocokan satu order
(bisa pakai token mesin ATAU sesi login):

```powershell
curl "http://127.0.0.1:3101/status?order_id=ORDER-1" `
  -H "Authorization: Bearer <POLLER_INTERNAL_TOKEN>"
# {"order_id":"ORDER-1","status":"PENDING"|"MATCHED"|"SETTLED"|"REJECTED"|"EXPIRED", ...}
```

Batas jujur: poller hanya bisa menjawab "mutasi cocok
ditemukan?" dan "settlement diusulkan/diterima backend (HTTP 200)?".
Apakah saldo sudah dikredit — itu keputusan backend, bukan poller.

### 10. Rotasi kredensial

Semua kredensial di bawah dapat diganti **tanpa ubah kode** (lewat
`.env` / CLI / API). Setelah rotasi, kredensial lama langsung tidak
berlaku lagi. Jangan menaruh kredensial baru atau lama di log/commit.

| Kredensial | Prosedur rotasi | Dampak ke yang sedang berjalan |
|---|---|---|
| `PUSH_DEVICE_TOKEN` | Buat token baru di backend (`tdt_...`) → ubah **live tanpa restart** lewat `POST /ui/config` / dashboard (atau perbarui `.env` + restart). | Token lama langsung ditolak `401` oleh backend; bila status server sempat `unauthorized`, rotasi via `POST /ui/config` langsung memulihkan push tanpa restart. |
| `GOBIZ_SESSION_KEY` | Buat kunci baru base64 32 byte → ganti di `.env` → restart server → jalankan `go run ./cmd/login` untuk membuat sesi terenkripsi baru. | File sesi lama gagal didekripsi (sengaja) → sesi GoBiz lama mati sampai login ulang OTP. |
| `POLLER_INTERNAL_TOKEN` | Ganti nilai di `.env` → restart server → perbarui token di pemanggil `/inquiry`, `/status` (dan `/mutations` bila `MUTATIONS_REQUIRE_AUTH=true`). | Pemanggil dengan token lama langsung ditolak `401`. |
| `BRIDGE_INTERNAL_TOKEN` | Ganti nilai di `.env` poller **dan** di konfigurasi backend → restart backend lalu server poller. | Token lama langsung ditolak di kedua sisi. |
| `NOTIFY_PUSH_TOKEN` | Ganti nilai di `.env` → restart server → perbarui token push di backend. | Push dengan token lama langsung ditolak `401` (bila kosong di server, `/notify-order` menjawab `500`). |
| Password user dashboard | Lewat API: `POST /auth/password` `{old_password, new_password}` (user login sendiri); atau lewat CLI operator: `go run ./cmd/user passwd --username <nama>`. | **Semua sesi user itu dan token step-up-nya langsung dicabut** (`401` di request berikutnya); login dengan password lama ditolak `401`. |
| `QRIS_DYNAMIC_TOKEN` | Ganti env `QRIS_DYNAMIC_TOKEN` → restart server; perbarui juga di backend pemanggil `/qris/dynamic*`. | Token lama langsung ditolak `401`. |
| Sesi login user | `POST /auth/logout`, `POST /auth/users/:id/disable` (admin), atau ganti password user. | Sesi yang dicabut langsung ditolak `401`. |
| Sesi GoBiz | Revoke resmi masih pertanyaan terbuka (belum dikunci lead). Jalan darurat: putar `GOBIZ_SESSION_KEY` → restart → login ulang OTP (`cmd/login`). | Salinan file `.gobiz-session.json` lama tidak lagi bisa didekripsi server. |
| Password `DATABASE_URL` | Ubah password role di Postgres, perbarui `DATABASE_URL` di `.env`, lalu restart server. | Koneksi lama terputus sampai server restart dengan DSN baru. |

---

## Aturan auth (ringkas)

- Tanpa sesi valid (atau sesi kedaluwarsa): **401**
  `{"error": "unauthorized"}`. Sesi `viewer` di route admin:
  **403** `{"error": "forbidden"}`.
- Masa sesi: **12 jam, sliding** (diperpanjang tiap request aktif),
  maks **7 hari** sejak dibuat. Nilai ini masih usulan (belum
  dikunci lead) — ubah lewat `SESSION_TTL`.
- Rate limit login: maks **5 gagal per 15 menit** per
  (username + IP) → **429**
  `{"error": "terlalu banyak percobaan, coba lagi nanti"}`.
  Berlaku juga untuk `POST /auth/confirm`.
- **Step-up:** action (`POST /ui/config`, `POST /auth/users`,
  `POST /auth/users/:id/disable`) yang datang dari dashboard
  sendiri (header `Origin`/`Referer` cocok dengan `APP_URL`,
  default `http://127.0.0.1:3101`) + sesi valid → jalan tanpa
  input password lagi. Dari origin lain (atau tanpa `Origin` yang
  cocok) → wajib token step-up: `POST /auth/confirm {password}`
  → token 10 menit, kirim sebagai header `X-Step-Up-Token`.
  Token hilang/kedaluwarsa → **401**
  `{"error": "konfirmasi password diperlukan"}`. Catatan jujur:
  `Origin`/`Referer` bisa dipalsukan client non-browser; batas
  sebenarnya tetap sesi login + cookie `SameSite`.
- `POST /notify-order` (server-ke-server) wajib header
  `Authorization: Bearer <NOTIFY_PUSH_TOKEN>`; token kosong di
  server → 500; token salah → 401. `POST /mdr/reserve` tetap
  `POLLER_INTERNAL_TOKEN` (tidak berubah).
- Manajemen user (admin saja): `POST /auth/users`
  `{username, password, role}` (password min 8 karakter; 201;
  username sudah ada → 409), `GET /auth/users` (array user, tanpa
  hash), `POST /auth/users/:id/disable` (mencabut semua sesi user
  itu; 400 bila menonaktifkan diri sendiri / admin terakhir;
  404 bila user tidak ada).
- Tidak ada registrasi publik, tidak ada 2FA/OAuth/reset password
  lewat email di versi ini.

## Enkripsi sesi GoBiz

File sesi GoBiz (`.gobiz-session.json`) **wajib terenkripsi**
(AES-256-GCM). Kunci dari env `GOBIZ_SESSION_KEY` (base64 dari
32 byte acak — cara membuatnya ada di `.env.example`). Isi file di
disk adalah envelope `{"nonce": "...", "data": "..."}` — bukan
token yang bisa dibaca.

- Tanpa kunci yang benar, server **tidak bisa** memakai sesi
  (wajib login ulang OTP). Kunci hilang = sesi hilang — ini
  disengaja, bukan bug.
- Sesi plaintext lama (bila ada) dimigrasi otomatis sekali saat
  pertama jalan dengan kunci terisi: baca → enkripsi → timpa file.
  Bila migrasi gagal, sesi dianggap hilang dan tidak ada plaintext
  yang dibiarkan tertinggal. (Perilaku migrasi masih usulan, belum
  dikunci lead.)
- Sesi GoBiz tidak pernah keluar dari server: tidak ada di cookie,
  response, atau log. Setiap panggilan GoBiz dicatat di log
  (route + waktu + hasil, tanpa token).
- Aplikasi hanya memanggil 4 route GoBiz (allowlist **fail-closed**
  — override env di luar 4 route menolak start dan diblokir saat
  runtime): `GET /merchant-analytics/v2/merchants/transactions`,
  `POST /goid/login/request`, `POST /goid/token` (verifikasi OTP +
  refresh berbagi path ini), `GET /goresto/v5/public/users/config`.
  Tidak ada tulis / pembuatan QR ke API GoBiz — endpoint QRIS dinamis
  (`/qris/dynamic`) bekerja lokal lewat konversi EMVCo dari
  `QRIS_STATIC_PAYLOAD` tanpa menambah route GoBiz.
  Bila sesi GoBiz bocor, cara revoke resmi masih pertanyaan terbuka
  (belum dikunci lead); jalan darurat sementara adalah memutar
  `GOBIZ_SESSION_KEY` agar salinan file sesi lama tidak terbaca.

## Kontrak backend (push-only QRIS)

Robot ini menjadi **sensor GoBiz + pengirim mutasi QRIS (push-only)**
dan mengirim setiap transaksi QRIS pemasukan ke satu endpoint backend:

- **Endpoint:** `POST {PUSH_BACKEND_BASE_URL}/api/payment/notification`
- **Header:** `Authorization: Bearer <PUSH_DEVICE_TOKEN>`
- **Body JSON:** `providerReference` (`transaction_id` GoBiz), `amount`
  (integer rupiah, diperlakukan opaque), `mutatedAt` (ISO 8601 dengan
  offset; memakai waktu `CAPTURE` bila muncul ganda dengan `SETTLEMENT`),
  dan `rawPayload` opsional (berisi `outlet_id`, `outlet_name`, `payment_type`,
  `status`, `source`).
- **Balasan backend:** `200` berarti selesai (`settled:true`, `created:false`,
  atau `settled:false`) — jangan kirim ulang; `401` menghentikan push
  dengan status `unauthorized` sampai token diganti; `429` di-retry dengan
  backoff; `422` dan `4xx` lain dicatat `rejected` tanpa retry;
  `5xx`/jaringan di-retry dengan backoff.
- **Kesiapan waktu:** transaksi yang melewati `PUSH_MAX_SKEW_SECONDS`
  (default `300` detik) dicatat sebagai `manual_backlog` tanpa retry loop.
- **Yang dinonaktifkan:** wire loop lama (`/api/internal/topup/pending-orders`
  & `/api/internal/topup/settlements`), `/mdr/reserve`, dan `/ui/reserve`.

Sebaliknya, backend juga bisa membangunkan sensor lewat
`POST /notify-order` di server ini (wajib header
`Authorization: Bearer <NOTIFY_PUSH_TOKEN>`).

## Kontrak QRIS dinamis (EMVCo static-to-dynamic)

Endpoint ini mengonversi `QRIS_STATIC_PAYLOAD` (disimpan server-side di env)
menjadi payload QRIS dinamis dengan nominal tertanam (Tag `01` → `12`,
Tag `54` = integer rupiah `amount`, Tag `63` = CRC-16/CCITT-FALSE baru),
tanpa menambah route ke allowlist GoBiz.

- **Auth (semua endpoint `/qris/dynamic*`):** header
  `Authorization: Bearer <QRIS_DYNAMIC_TOKEN>`. Token kosong di server →
  `500 QRIS_NOT_CONFIGURED`; token hilang/salah → `401 UNAUTHORIZED`.
- **`POST /qris/dynamic`:**
  - Request JSON: `{ "order_id": "...", "amount": 25099, "expires_at": "2027-01-01T10:15:00Z" }`.
    `order_id` wajib (maks 128 karakter); `amount` wajib integer rupiah `> 0`
    maks 13 digit (diperlakukan **opaque**, tidak dihitung ulang); `expires_at`
    wajib timestamp RFC3339 (di-clamp ke `QRIS_DYNAMIC_MAX_TTL_SECONDS`, default `86400` detik).
  - Respons `200 OK`: `{ "payload": "000201010212...", "reference": "qris_...", "expires_at": "..." }`.
  - Bila `QRIS_STATIC_PAYLOAD` kosong atau tidak valid (EMVCo/CRC gagal) → `503 QRIS_NOT_CONFIGURED`.
- **Idempotensi per `order_id` (tabel `dynamic_qrs`, terpisah dari DB backend):**
  - Record masih `ACTIVE` dengan `expires_at > now` dan `amount` sama → `200 OK` mengembalikan `payload`, `reference`, dan `expires_at` yang sama.
  - `order_id` sama tetapi `amount` berbeda → `409 ORDER_AMOUNT_CONFLICT`.
  - Record sudah `CANCELLED` → `409 QR_CANCELLED`.
  - Record sudah `EXPIRED`: jika request `expires_at > now` (nominal sama) → regenerasi `reference` baru (`200 OK`); jika `expires_at <= now` → `410 QR_EXPIRED`.
  - Order baru dengan `expires_at <= now` → `400 EXPIRES_AT_IN_PAST`.
- **`GET /qris/dynamic/:reference`:** mengembalikan `{ reference, order_id, amount, status, expires_at, created_at, cancelled_at? }` dengan `status` ∈ `ACTIVE` | `EXPIRED` | `CANCELLED` (otomatis berubah ke `EXPIRED` bila lewat `expires_at`). Tidak ada → `404 QR_NOT_FOUND`.
- **`POST /qris/dynamic/:reference/cancel`:** menandai record `ACTIVE` menjadi `CANCELLED` (`200 OK`, idempotent bila sudah `CANCELLED`). Bila sudah `EXPIRED` → `409 QR_EXPIRED`; tidak ada → `404 QR_NOT_FOUND`.
- **Format error (flat JSON):** `{ "error": "...", "code": "...", "message": "..." }`.
  Kode error: `QRIS_NOT_CONFIGURED`, `UNAUTHORIZED`, `INVALID_REQUEST`,
  `INVALID_ORDER_ID`, `INVALID_AMOUNT`, `INVALID_EXPIRES_AT`,
  `EXPIRES_AT_IN_PAST`, `ORDER_AMOUNT_CONFLICT`, `QR_CANCELLED`,
  `QR_EXPIRED`, `QR_NOT_FOUND`.
- **Batas jujur:**
  - Aplikasi pembayar mengunci nominal final sesuai `amount` (bukan open amount),
    dan pembayaran masuk ke merchant GoBiz yang sama lalu dikirim otomatis
    lewat sensor push `POST /api/payment/notification`.
  - Karena tidak ada pembuatan invoice server-side di switching QRIS / PSP,
    **`expires_at` dan single-use tidak ditolak di dalam aplikasi pembayar**
    (mis. bila screenshot QR di-scan ulang atau melewati batas waktu).
    Penegakan expiry dan pencegahan kredit ganda dilakukan di level API,
    tampilan frontend, serta dedupe `providerReference` / status order di backend.

## Endpoint server ini

Server hanya mendengarkan di `127.0.0.1` (bind localhost).
Jangan expose port ini ke jaringan tanpa auth tambahan.

| Endpoint | Keterangan |
|---|---|
| `GET /` | Dashboard (UI statis, wajib login). |
| `GET /login` | Halaman login (tanpa login). |
| `GET /health` | Cek server hidup + observabilitas push (`healthy`, `push_status`, `last_poll_success_at`, `last_push_success_at`, `pending_queue_count`, `manual_backlog_count`, `listing_lag_seconds`). |
| `GET /proposals` | Usulan settlement dari mutasi GoBiz (baca saja, wajib login). |
| `GET /audit` | Jejak keputusan pencocokan (wajib login). |
| `GET /mutations` | Riwayat pembayaran (baca saja, terbaru dulu; terbuka bila `MUTATIONS_REQUIRE_AUTH=false`, wajib Bearer token atau sesi bila `true`). |
| `GET /ui/config` | Konfigurasi aman saja (tanpa token/path/merchant/HP/OTP/QRIS, wajib login). |
| `POST /ui/config` | Ubah konfigurasi runtime sensor push tanpa restart (admin + step-up). |
| `GET /notified-orders` | Daftar order yang masuk lewat push dari backend (wajib login). |
| `POST /ui/reserve` | Dinonaktifkan (`410 Gone`) — alokasi kode unik milik backend. |
| `POST /mdr/reserve` | Dinonaktifkan (`410 Gone`) — alokasi kode unik milik backend. |
| `POST /inquiry` | Inquiry sinkron (nominal opaque, `price`/`fee`/`mdr` opsional): wajib `Authorization: Bearer <POLLER_INTERNAL_TOKEN>`. |
| `GET /status` | Check status order: wajib `Authorization: Bearer <POLLER_INTERNAL_TOKEN>` atau sesi login; query `order_id` wajib, `transaction_id` opsional. |
| `POST /notify-order` | Push order baru dari backend — hanya membangunkan wire loop (wajib `Authorization: Bearer <NOTIFY_PUSH_TOKEN>`). |
| `POST /qris/dynamic` | Generate payload QRIS dinamis (EMVCo static-to-dynamic, nominal opaque dari backend, idempotent per `order_id`; wajib `Authorization: Bearer <QRIS_DYNAMIC_TOKEN>`). |
| `GET /qris/dynamic/:reference` | Cek status record QRIS dinamis (`ACTIVE`, `EXPIRED`, `CANCELLED`; wajib `Authorization: Bearer <QRIS_DYNAMIC_TOKEN>`). |
| `POST /qris/dynamic/:reference/cancel` | Batalkan record QRIS dinamis aktif (idempotent; wajib `Authorization: Bearer <QRIS_DYNAMIC_TOKEN>`). |
| `POST /auth/login` | Login username + password → cookie sesi `gopay_session`. |
| `POST /auth/logout` | Logout (hapus sesi server + bersihkan cookie). |
| `GET /auth/me` | User dari sesi saat ini (wajib login). |
| `POST /auth/confirm` | Konfirmasi password → token step-up 10 menit (wajib login). |
| `POST /auth/password` | Ganti password user sendiri + cabut semua sesi (wajib login). |
| `GET /auth/users` | Daftar user tanpa hash (admin saja). |
| `POST /auth/users` | Buat user (admin + step-up). |
| `POST /auth/users/:id/disable` | Nonaktifkan user + cabut semua sesinya (admin + step-up). |

## Aturan nominal & filter QRIS (yang wajib dipahami pemakai)

- Nominal diperlakukan **opaque**: angka final dari backend adalah kebenaran;
  aplikasi tidak menurunkan/memvalidasi ulang `unique`/`mdr` dan **tidak**
  memakai model `fee` 0,3% di atas Rp 500.000.
- Untuk push notification: hanya mutasi **QRIS** pemasukan (`CAPTURE` /
  `SETTLEMENT`) yang dikirim; dompet GoPay, `refund`, `void`, dan `reversal`
  dilewati. Bila muncul ganda (`CAPTURE` lalu `SETTLEMENT`), dipakai waktu
  `CAPTURE` sebagai `mutatedAt`.
- Mutasi GoBiz datang dalam **satuan minor (rupiah × 100)** — robot
  membagi 100; mutasi yang tidak habis dibagi 100 dilewati.
- Transaksi yang usianya melewati `PUSH_MAX_SKEW_SECONDS` (default 300s)
  dicatat sebagai `manual_backlog` dan **tidak** di-retry terus ke backend.

## Troubleshooting

| Gejala | Kemungkinan penyebab & perbaikan |
|---|---|
| Server jalan tapi `Wire loop MATI` di log | `BRIDGE_INTERNAL_TOKEN` kosong di `.env`. Isi, lalu restart server. |
| `/proposals` 500 `sumber-gobiz-error` | Sesi GoBiz hilang/kedaluwarsa. Jalankan `go run ./cmd/login` lagi. |
| `/proposals` 500 `konfigurasi-tidak-valid` | `SOURCE` bukan `mock`/`gobiz`, atau token MDR belum di-set untuk `/mdr/reserve`. |
| Order sudah dibayar tapi tetap PENDING | Cek `wire-decisions.log`: nominal tidak persis, di luar jendela 75 menit, atau MDR tidak cocok. Cek juga `/mutations` — pastikan mutasinya ada dan waktunya cocok. |
| `backend-tidak-terjangkau` di log wire | Backend tidak jalan atau `BACKEND_BASE_URL` salah. |
| Klaim/reservasi hilang setelah restart | `DATABASE_URL` kosong → MemoryStore. Isi `DATABASE_URL` Postgres, buat databasenya dulu, lalu restart. |
| Port 3101 sudah dipakai | Server lain masih jalan di port itu, atau `PORT` di `.env` bentrok. Matikan proses lama dulu. |
| `go build` gagal `requires go >= 1.26` | Update Go ke 1.26 atau lebih baru. |
| Browser cloud diblokir saat buka tunnel | Cloudflare memblokir browser otomatis di alamat `trycloudflare.com`. Buka dari browser biasa (laptop/HP), atau pakai tunnel lain. |

## File penting (jangan dihapus/dibagikan sembarangan)

- `.env` — berisi token. **Tidak di-commit** (sudah di `.gitignore`).
- `.gobiz-session.json` — sesi login GoBiz (token TERENKRIPSI
  AES-256-GCM, kunci dari `GOBIZ_SESSION_KEY`).
  **Tidak di-commit.** Hapus file ini = logout; login ulang untuk
  sesi baru (dan kunci harus tetap sama / diisi).
- `wire-decisions.log` — jejak settlement, aman dibaca, tapi tidak
  di-commit.
- `data/*.json` — data dummy mode mock. Boleh dipakai untuk tes,
  jangan dipakai untuk settlement sungguhan.

## Struktur file

```
go.mod, go.sum, .env.example, .gitignore
cmd/server/main.go   # server poller + wire loop internal (1 proses)
cmd/login/main.go    # login GoBiz interaktif (HP + OTP)
cmd/user/main.go     # buat user dashboard (password interaktif)
cmd/wire/main.go     # wire: satu siklus, atau -loop (mandiri; JANGAN
                     #   jalan bersamaan dengan server)
internal/auth/       # user system: bcrypt, sesi cookie, rate limit,
                     #   middleware auth + step-up
internal/config/     # konfigurasi server dari env
internal/types/      # OrderPending, Mutasi, Proposal, AuditLogEntry
internal/match/      # pencocokan murni + cek identitas MDR + backoff
internal/mdr/        # konstanta kode unik legacy + RandomUniqueCode (tanpa fee/breakdown)
internal/gobiz/      # klien GoBiz + sesi terenkripsi (session_crypto.go)
                     #   + pagination + allowlist route
internal/mock/       # loader file dummy data/
internal/qris/       # konversi EMVCo QRIS static-to-dynamic + CRC-16/CCITT-FALSE
internal/store/      # Store: MemoryStore + PostgresStore (GORM),
                     #   termasuk User, Session, PushedTransaction, PushCheckpoint, DynamicQR
internal/push/       # sensor GoBiz + pengirim mutasi QRIS push-only
internal/bridge/     # jembatan POC (mock, bukan endpoint asli)
internal/wire/       # wiring ke backend + jeda loop
internal/wirelog/    # log keputusan wire ke file
internal/server/     # aplikasi Fiber + handler + siklus poller
                     #   + handler auth (auth_handlers.go)
                     #   + handler inquiry/status (payload_handlers.go)
                     #   + handler QRIS dinamis (qris_handlers.go)
web/ui.html          # dashboard poller
web/login.html       # halaman login
data/                # orders.dummy.json + mutations.dummy.json (dummy)
```

## Status verifikasi (2027-01-01)

- Endpoint QRIS dinamis EMVCo static-to-dynamic (`POST /qris/dynamic`,
  `GET /qris/dynamic/:reference`, `POST /qris/dynamic/:reference/cancel`,
  paket `internal/qris`, model `DynamicQR` di `internal/store`):
  `gofmt` bersih, `go vet` 0, `go build` 0 (Windows + Linux),
  `go test -v ./...` **115 PASS / 0 FAIL / 0 SKIP**.
- Sebelumnya (2026-12-30), checklist finalisasi push v0.2: **105 PASS / 0 FAIL / 0 SKIP**.
- Live di laptop: login GoBiz (OTP) + sesi terenkripsi, server
  port 3101, `/health` + `/mutations` terbuka, endpoint lain 401
  tanpa login, `/inquiry` + `/status` + `/auth/password` hidup
  dan butuh auth.
- Dashboard terverifikasi lewat browser: halaman login, dashboard
  (status/konfigurasi/usulan/audit), tombol logout, `/auth/me`,
  step-up (dialog konfirmasi password) + reserve dummy
  (100000 + kode unik 1623 = 101623, fee 0, 15 menit), logout.
- Belum terverifikasi: tampilan 390px (login + dashboard) —
  perlu dicek di browser desktop biasa (F12 > device toolbar).
- Dokumen kontrak (PRD, kontrak payload, desain user system)
  disimpan lokal dan tidak ikut di repo. Pertanyaan terbuka
  untuk lead (P1–P11, Q1–Q15) masih menunggu dikunci.
