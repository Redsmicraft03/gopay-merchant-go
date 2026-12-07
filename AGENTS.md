# AGENTS.md — gopay-merchant-go

Aturan kerja untuk siapa pun (manusia atau AI) yang mengerjakan
repo ini. Baca file ini dulu sebelum mengubah apa pun. Langgar
salah satu aturan keras = pekerjaan dianggap **gagal**, walau
build lolos.

Sumber kebenaran: **`PRD.md` + `docs/desain-user-system.md`**
(kontrak). Kalau kode tidak sesuai dokumen, yang salah adalah
kodenya — kecuali dokumennya diubah eksplisit dan dicatat.

## 1. Cara kerja

- Langsung, praktis, ringkas. Tanpa pemanis dan tanpa penjelasan
  yang tidak perlu.
- **Scope ketat.** Jangan keluar dari tugas yang diminta. Jangan
  menjelajah kode, arsitektur, atau kebutuhan hipotetis di luar
  tugas. Jangan refactor besar hanya karena "lebih rapi".
- **Solusi paling sederhana yang benar.** Kode membosankan lebih
  baik daripada kode pintar. Ikuti pola yang sudah ada di repo.
- Pikirkan edge case yang relevan, tapi jangan overthinking
  spekulatif. Kalau ada ambiguitas yang mengubah perilaku sistem,
  **tanya dulu, jangan ditebak diam-diam** — kecuali dokumen
  sudah memberi nilai "diusulkan" (lihat PRD §10), pakai nilai
  itu dan catat sebagai asumsi.
- **Sandbox dulu.** Bangun dan verifikasi di sandbox sebelum
  apa pun menyentuh laptop/server. Transfer, commit, push, merge,
  dan deploy hanya atas perintah eksplisit yang menyebut aksi
  itu — satu perintah tidak mengesahkan perintah berikutnya.

## 2. Kontrak dulu, kode belakangan

- Tidak ada fitur tanpa: siapa aktornya, apa inputnya, apa output
  sukses/gagalnya, dan apa efek sampingnya. Kontrak ditulis di
  PRD / dokumen desain dulu, baru kode.
- Kontrak API tetap membosankan: field jelas, tanpa tipe pintar.
  Jangan mengubah path, field, atau bentuk response tanpa
  mencatatnya sebagai perubahan kontrak dan memberi tahu yang
  terdampak.
- **Jangan mengarang.** Jangan mengarang data, relasi, harga,
  status, perilaku, atau kebutuhan user yang tidak ada sumbernya.
  Kalau sumbernya tidak ada, tulis sebagai "Pertanyaan Terbuka".

## 3. Batas scope (jangan keluar ranah)

- **Jangan sentuh** logika wire/matching/settlement
  (`internal/wire`, `internal/match`, `internal/bridge`,
  `internal/mdr`, `internal/reserve`) kecuali tugasnya memang
  itu — dan kalau tugasnya itu, baca dulu PRD §9 (aturan bisnis).
- **Jangan ubah** bind address (tetap `127.0.0.1`), token mesin
  yang sudah ada (`POLLER_INTERNAL_TOKEN`,
  `BRIDGE_INTERNAL_TOKEN`), dan path endpoint backend
  `/api/internal/topup/*` (kontrak hidup).
- **Jangan jalankan** `cmd/wire -loop` bersamaan dengan server.
  Server sudah menjalankan wire loop di dalam prosesnya.
- Proyek ini **independen** — jangan menambahkan rujukan ke
  produk, tim, atau orang tertentu di kode/README (nama, path
  lokal, atau cerita internal). Endpoint dan istilah generik.

## 4. Secret — tidak pernah di kode, log, response, atau commit

- Secret wajib dari environment variable. Tidak ada fallback
  seperti `"secret"` atau `"changeme"`.
- **Jangan pernah membaca, menyalin, atau meng-commit** `.env`
  dan `.gobiz-session.json`. Jangan meminta user menempel token,
  OTP, atau password di chat.
- Sesi GoBiz: file `.gobiz-session.json` **wajib terenkripsi**
  (AES-256-GCM, kunci dari env `GOBIZ_SESSION_KEY`). Load/save
  sesi hanya lewat fungsi enkripsi — tidak ada baca/tulis file
  sesi secara langsung. Sesi tidak pernah ke browser, cookie,
  response, atau log.
- Password hanya sebagai hash bcrypt. Tidak ada password
  plaintext, password default, atau bypass login. Pesan gagal
  login selalu generik.
- `.env.example` hanya berisi nilai dummy/contoh — tidak pernah
  secret asli.

## 5. Kode uang & settlement (modul kritis)

- **Nominal harus persis sama.** Settlement memakai total
  (`harga + MDR + fee`) — bukan harga saja, bukan total
  dikurangi MDR. MDR = kode unik (199–1999, `crypto/rand`).
  Fee = `ceil(harga × 0,3%)` hanya bila harga > Rp 500.000.
- **MDR tidak pernah dikarang.** Bila backend mengirim rincian,
  MDR tersirat wajib sama dengan MDR order, kalau tidak jangan
  diusulkan.
- **Satu `transaction_id` hanya untuk satu order.**
  Penolakan reuse adalah tanggung jawab backend (misal 409);
  robot tidak pernah mengkredit saldo sendiri.
- Mutasi GoBiz dalam satuan minor (rupiah × 100) — bagi 100;
  yang tidak habis dibagi 100 dilewati.
- **Tanpa fallback diam-diam ke mock.** Mode gobiz tanpa sesi
  valid → HTTP 500, bukan data dummy.
- Setiap perubahan modul uang wajib disertai test yang
  membuktikan hitungannya. Tanpa test, tidak merge.
- Jangan arahkan `DATABASE_URL` ke database backend. Database
  robot (reservations + claims + users + sessions) terpisah
  dari database backend.

## 6. Verifikasi — tidak ada klaim selesai tanpa bukti

- Setiap perubahan wajib: `gofmt` bersih, `go vet` exit 0,
  `go build ./...` exit 0, `go test ./...` 0 fail. Laporkan
  angkanya (PASS / FAIL / SKIP + jumlah).
- **Cross-compile Windows wajib:** `GOOS=windows go build ./...`
  dan `GOOS=windows go vet ./...` harus lolos sebelum
  transfer ke laptop Windows. (Pelajaran 2026-11-09: CLI
  `cmd/user` sempat memakai syscall Linux saja dan gagal
  build di laptop — ketahuan hanya setelah transfer.)
- Verifikasi tersempit yang relevan bila memungkinkan (test
  paket yang diubah dulu), tapi sebelum menyatakan selesai,
  jalankan suite penuh.
- **Jangan mengubah test supaya lulus, jangan menghapus test**
  untuk menghilangkan failure. Kalau test gagal, perbaiki kode
  — kecuali terbukti test-nya salah, dengan bukti.
- Yang tidak bisa diuji di sandbox, tulis sebagai **BELUM
  DIUJI** (bukan LULUS): tidak ada Postgres di sandbox (jalur
  memori saja), tidak ada browser (uji klik + layar 390px
  dilakukan di laptop), tidak ada OTP GoBiz live.
- Uji alur nyata dengan data nyata, bukan hanya "kode terlihat
  konsisten". Alur yang belum dieksekusi = **SKIP, bukan LULUS**.

## 7. Konvensi Go proyek ini

- Go **>= 1.26**. Modul `gopay-merchant-go`. Server: Fiber v3.
  Store: GORM + Postgres (atau MemoryStore bila
  `DATABASE_URL` kosong). Config: env + godotenv.
- Struktur: `cmd/{server,login,wire,user}`,
  `internal/{config,types,match,mdr,gobiz,mock,store,reserve,
  bridge,wire,wirelog,server,auth}`, `web/{ui.html,login.html}`.
- **Tidak ada dependensi baru** tanpa alasan yang ditulis.
  `golang.org/x/crypto` (bcrypt) dan `golang.org/x/sys`
  sudah dependensi langsung — pakai itu dulu sebelum
  menambah modul lain.
- Response error berbentuk flat: `{"error": "..."}` (+ `code`
  bila perlu). Jangan mengubah bentuk ini tanpa perubahan
  kontrak.
- Semua file `.env`, sesi, log, dan binary masuk `.gitignore`
  — jangan di-commit. Data dummy `data/*.json` sengaja TIDAK
  di-ignore.
- Semua perintah dijalankan **dari folder proyek** (file
  `.env`, sesi, `web/`, dan `data/` dibaca relatif dari
  folder itu).

## 8. Cara melapor

Setiap laporan, dalam urutan ini:

1. **Verdict satu kalimat dulu.** ("Selesai dan terverifikasi." /
   "Belum layak, tertahan di X.")
2. **Apa yang berubah** — file, endpoint, dan tabel yang disentuh.
3. **Bukti verifikasi dengan angka** — gofmt, vet, build, test
   (PASS / SKIP / FAIL), dan uji alur nyata.
4. **Perubahan kontrak (kalau ada)** — ditulis eksplisit.
5. **Yang sengaja TIDAK dibuat / TIDAK diubah** — dan alasannya.
6. **Pekerjaan terbuka / keputusan yang masih butuh user** —
   daftar singkat dan berurutan.

Jangan laporkan "sudah dites" tanpa angka. Jangan laporkan
"aman" tanpa menyebut cek apa yang dilakukan.
