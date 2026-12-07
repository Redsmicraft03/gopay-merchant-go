# gopay-merchant-go

Robot pengecek pembayaran GoBiz + penghubung settlement untuk
backend apa pun. Aplikasi **independen** — bukan bagian dari produk
atau tim mana pun; siapa pun bisa memakai dengan backend sendiri.
Satu perintah menjalankan semuanya: server poller, pencocokan
pembayaran, dan wire settlement — dalam **satu proses**.

Cara kerja singkat: pelanggan membayar order lewat QRIS GoPay
→ robot ini mengecek mutasi GoBiz → kalau nominalnya cocok persis
dengan total order (harga + kode unik MDR + fee), robot mengusulkan
settlement ke backend → backend mengkredit saldo pengguna.
Robot ini **tidak pernah** mengkredit saldo sendiri dan **tidak
pernah** mengakses database backend langsung.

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
| `BRIDGE_INTERNAL_TOKEN` | Token internal backend (wire + settlement). Tanpa ini wire loop tidak jalan. |
| `SOURCE` | `gobiz` untuk mutasi asli, `mock` untuk data dummy. |
| `DATABASE_URL` | DSN Postgres (mis. `postgres://user:pass@localhost:5432/gopay_merchant`). Buat databasenya dulu. Tanpa ini, user/klaim/reservasi hanya di memori. |
| `GOBIZ_SESSION_KEY` | Kunci enkripsi sesi GoBiz: base64 dari 32 byte acak. Cara buat (PowerShell): `[Convert]::ToBase64String((1..32 \| ForEach-Object { Get-Random -Maximum 256 }))` — atau lihat `.env.example`. |
| `POLLER_INTERNAL_TOKEN` | Token mesin untuk `/mdr/reserve`, `/inquiry`, `/status`. |
| `NOTIFY_PUSH_TOKEN` | Token push dari backend untuk `/notify-order`. |
| `BACKEND_BASE_URL` | Alamat backend (default `http://localhost:8080`). |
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

Kalau log menampilkan `Wire loop AKTIF di proses ini`, robot sudah
bekerja: setiap ada order PENDING, wire memeriksa mutasi GoBiz
tiap 3 detik dan mengusulkan settlement yang cocok.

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
| `admin` | Semua yang bisa dilakukan `viewer`, plus: membuat/menonaktifkan user dan menjalankan action (`POST /ui/reserve`). |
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

Bagian **Status** di dashboard menampilkan kondisi service,
jumlah transaksi diklaim, dan jumlah entri audit (tombol
**Muat ulang status**). Bagian **Konfigurasi** hanya menampilkan
nilai aman (tanpa token/path/merchant/HP/OTP/QRIS) dan tidak bisa
diubah dari UI.

### 7. Uji reserve + step-up (alat tes dummy)

Di dashboard, bagian **Uji MDR (dummy saja)** — reservasi total
saja, bukan kredit dan bukan order nyata:

1. Isi **Order ID (dummy)** (contoh terisi: `ORDER-UI-DUMMY-001`)
   dan **Harga paket** (contoh terisi: `100000`).
2. Klik **Hitung dan reserve total**.
3. Dialog **Konfirmasi password** muncul ("Aksi ini perlu
   konfirmasi password lagi sebelum dijalankan.") — isi password
   akun kamu, klik **Konfirmasi**. (Ini step-up: action dari
   dashboard tetap minta password lagi kecuali datang dari origin
   dashboard yang cocok dengan `APP_URL`.)
4. Hasil hijau: "Reservasi berhasil (uji saja, bukan kredit.)"
   Contoh nyata: harga 100000, fee 0, kode unik 1623,
   total 101623, berlaku 15 menit. Saldo tidak berubah sampai
   admin mengonfirmasi.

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
  -d '{"order_id":"ORDER-1","total_snapshot":101623,"price":100000,"fee":0,"mdr":1623,"status":"PENDING","created_at":"2026-12-07T13:00:00Z","expiry_at":"2026-12-07T14:00:00Z","grace_end_at":"2026-12-07T14:15:00Z"}'
# {"order_id":"ORDER-1","matched":true,"transaction_id":"...","amount":101623,
#  "transacted_at":"...","mdr_cocok":true,"reason":"nominal-persis","checked_at":"..."}
```

Aturan: `price`/`fee`/`mdr` (199–1999) **wajib** dari backend —
kode unik datang dari backend, bukan dikarang poller. Harus
`total_snapshot == price + fee + mdr` dan status `PENDING`.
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
| `GOBIZ_SESSION_KEY` | Buat kunci baru base64 32 byte → ganti di `.env` → restart server → jalankan `go run ./cmd/login` untuk membuat sesi terenkripsi baru. | File sesi lama gagal didekripsi (sengaja) → sesi GoBiz lama mati sampai login ulang OTP. |
| `POLLER_INTERNAL_TOKEN` | Ganti nilai di `.env` → restart server → perbarui token di pemanggil `/mdr/reserve`, `/inquiry`, `/status`. | Pemanggil dengan token lama langsung ditolak `401`. |
| `BRIDGE_INTERNAL_TOKEN` | Ganti nilai di `.env` poller **dan** di konfigurasi backend → restart backend lalu server poller. | Token lama langsung ditolak di kedua sisi. |
| `NOTIFY_PUSH_TOKEN` | Ganti nilai di `.env` → restart server → perbarui token push di backend. | Push dengan token lama langsung ditolak `401` (bila kosong di server, `/notify-order` menjawab `500`). |
| Password user dashboard | Lewat API: `POST /auth/password` `{old_password, new_password}` (user login sendiri); atau lewat CLI operator: `go run ./cmd/user passwd --username <nama>`. | **Semua sesi user itu dan token step-up-nya langsung dicabut** (`401` di request berikutnya); login dengan password lama ditolak `401`. |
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
- **Step-up:** action (`POST /ui/reserve`, `POST /auth/users`,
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
  Tidak ada tulis / QR dinamis ke GoBiz — tetap QRIS statis.
  Bila sesi GoBiz bocor, cara revoke resmi masih pertanyaan terbuka
  (belum dikunci lead); jalan darurat sementara adalah memutar
  `GOBIZ_SESSION_KEY` agar salinan file sesi lama tidak terbaca.

## Kontrak backend

Robot ini tidak tahu apa-apa soal bisnismu — ia hanya bicara dengan
backend lewat dua endpoint HTTP. Backend kamu harus menyediakan
keduanya (path di bawah adalah kontrak saat ini; kalau backend kamu
memakai path lain, ubah di `internal/wire/wire.go` pada
`FetchBackendPendingOrders` / `SettleBackendOrder`).

Semua panggilan memakai header
`Authorization: Bearer <BRIDGE_INTERNAL_TOKEN>` dan base URL dari
`BACKEND_BASE_URL`.

| Endpoint backend | Keterangan |
|---|---|
| `GET /api/internal/topup/pending-orders` | Mengembalikan array JSON order PENDING: `order_id`, `total_snapshot`, `created_at`, `expiry_at`, `grace_end_at`, `status`. Opsional untuk cek MDR eksplisit: `price`, `fee`, `mdr`. Hanya order `PENDING` yang diproses. |
| `POST /api/internal/topup/settlements` | Body JSON: `order_id`, `transaction_id`, `amount`, `transacted_at`. Backend wajib: (1) memastikan `amount` sama persis dengan total order, (2) **menolak reuse `transaction_id`** (satu transaksi hanya untuk satu order, misal jawab 409), (3) mengkredit saldo sesuai aturan bisnisnya sendiri — robot hanya memberitahu order mana yang terbayar, bukan menentukan jumlah kredit. |

Jendela settlement ditentukan backend lewat `expiry_at` /
`grace_end_at` tiap order (di pemakaian awal: 60 menit + 15 menit
grace = 75 menit dari `created_at`).

Sebaliknya, backend juga bisa membangunkan robot lewat
`POST /notify-order` di server ini (wajib header
`Authorization: Bearer <NOTIFY_PUSH_TOKEN>`) setiap
ada order baru — robot lalu langsung menjalankan satu siklus wire,
tanpa menunggu interval 3 detik.

## Endpoint server ini

Server hanya mendengarkan di `127.0.0.1` (bind localhost).
Jangan expose port ini ke jaringan tanpa auth tambahan.

| Endpoint | Keterangan |
|---|---|
| `GET /` | Dashboard (UI statis, wajib login). |
| `GET /login` | Halaman login (tanpa login). |
| `GET /health` | Cek server hidup. |
| `GET /proposals` | Usulan settlement dari mutasi GoBiz (baca saja, wajib login). |
| `GET /audit` | Jejak keputusan pencocokan (wajib login). |
| `GET /mutations` | Riwayat pembayaran (baca saja, terbaru dulu; query `start_time`/`end_time` RFC3339 opsional; tanpa rentang di mode gobiz = 24 jam terakhir). |
| `GET /ui/config` | Konfigurasi aman saja (tanpa token/path/merchant/HP/OTP/QRIS, wajib login). |
| `GET /notified-orders` | Daftar order yang masuk lewat push dari backend (wajib login). |
| `POST /ui/reserve` | Alat tes lokal: reservasi MDR (admin + step-up, kecuali dari origin dashboard). |
| `POST /mdr/reserve` | Reservasi MDR, wajib `Authorization: Bearer <POLLER_INTERNAL_TOKEN>`. |
| `POST /inquiry` | Inquiry sinkron: wajib `Authorization: Bearer <POLLER_INTERNAL_TOKEN>`, `price`/`fee`/`mdr` (199–1999) wajib dari backend. |
| `GET /status` | Check status order: wajib `Authorization: Bearer <POLLER_INTERNAL_TOKEN>` atau sesi login; query `order_id` wajib, `transaction_id` opsional. |
| `POST /notify-order` | Push order baru dari backend — hanya membangunkan wire loop (wajib `Authorization: Bearer <NOTIFY_PUSH_TOKEN>`). |
| `POST /auth/login` | Login username + password → cookie sesi `gopay_session`. |
| `POST /auth/logout` | Logout (hapus sesi server + bersihkan cookie). |
| `GET /auth/me` | User dari sesi saat ini (wajib login). |
| `POST /auth/confirm` | Konfirmasi password → token step-up 10 menit (wajib login). |
| `POST /auth/password` | Ganti password user sendiri + cabut semua sesi (wajib login). |
| `GET /auth/users` | Daftar user tanpa hash (admin saja). |
| `POST /auth/users` | Buat user (admin + step-up). |
| `POST /auth/users/:id/disable` | Nonaktifkan user + cabut semua sesinya (admin + step-up). |

## Aturan pencocokan (yang wajib dipahami pemakai)

- Nominal harus **persis sama**: `total = harga + MDR + fee`.
  MDR = kode unik (199–1999). Fee = `ceil(harga × 0,3%)` hanya bila
  harga > Rp 500.000, bila tidak fee = 0.
- Mutasi GoBiz datang dalam **satuan minor (rupiah × 100)** — misal
  Rp 2.780 tampil sebagai `278000`. Robot membagi 100; mutasi yang
  tidak habis dibagi 100 dilewati.
- Jendela cocok: `created_at <= transacted_at <= grace_end_at`
  (60 menit + 15 menit grace = 75 menit).
- Satu `transaction_id` hanya untuk satu order (yang terawal menang).
- Bila order mengirim rincian price/fee/mdr, MDR tersirat dari mutasi
  (`amount - price - fee`) **wajib sama** dengan MDR order — kalau
  beda, tidak diusulkan (alasan `mdr-tidak-cocok`). MDR **tidak
  pernah dikarang**.
- Semua keputusan tercatat di `wire-decisions.log` (JSON per baris:
  `transaction_id`, `amount`, `transacted_at`, `order_id`,
  `decision`, `reason`, `mdr_order`, `mdr_tersirat`, `mdr_cocok`).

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
internal/mdr/        # fee, breakdown, kode unik crypto/rand
internal/gobiz/      # klien GoBiz + sesi terenkripsi (session_crypto.go)
                     #   + pagination + allowlist route
internal/mock/       # loader file dummy data/
internal/store/      # Store: MemoryStore + PostgresStore (GORM),
                     #   termasuk model User + Session
internal/reserve/    # reserveTotal (idempotent, anti-tabrakan)
internal/bridge/     # jembatan POC (mock, bukan endpoint asli)
internal/wire/       # wiring ke backend + jeda loop
internal/wirelog/    # log keputusan wire ke file
internal/server/     # aplikasi Fiber + handler + siklus poller
                     #   + handler auth (auth_handlers.go)
                     #   + handler inquiry/status (payload_handlers.go)
web/ui.html          # dashboard poller
web/login.html       # halaman login
data/                # orders.dummy.json + mutations.dummy.json (dummy)
```

## Status verifikasi (2026-12-07)

- User system + hardening + kontrak payload: `gofmt` bersih,
  `go vet` 0, build Windows + Linux 0, `go test` **93 PASS / 0 FAIL**.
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
