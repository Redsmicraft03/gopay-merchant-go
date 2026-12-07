// Command user mengelola akun dashboard gopay-merchant-go
// (tanpa password default, tanpa registrasi publik).
//
// Pemakaian (dari folder proyek):
//
//	go run ./cmd/user create --username <nama> [--role admin|viewer]
//	go run ./cmd/user passwd --username <nama>
//
// Password diminta interaktif di terminal (tidak tampil saat diketik,
// tidak di argumen / riwayat shell) dan diminta dua kali (konfirmasi).
// Role default: admin — karena user pertama adalah admin
// (keputusan Backend; ASUMSI Q3, belum dikunci lead: admin pertama
// via CLI). Subcommand passwd mencabut semua sesi user itu
// (ASUMSI P6, belum dikunci lead).
//
// Store yang dipakai sama dengan server: Postgres bila DATABASE_URL
// terisi, MemoryStore bila kosong. PERINGATAN: bila DATABASE_URL
// kosong, perubahan HANYA di memori proses ini dan HILANG saat proses
// selesai — jadi CLI ini hanya berguna bila DATABASE_URL terisi, atau
// untuk tes. Pesan peringatan itu dicetak jelas.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/joho/godotenv"

	"gopay-merchant-go/internal/auth"
	"gopay-merchant-go/internal/config"
	"gopay-merchant-go/internal/store"
)

// stdinReader adalah SATU reader untuk stdin selama proses ini.
// Penting: bufio.Reader melakukan buffering — bila tiap prompt
// membuat reader baru, reader pertama bisa menelan baris password
// kedua (khususnya saat stdin berupa pipe).
var stdinReader = bufio.NewReader(os.Stdin)

// readPasswordHidden ada di password_unix.go (Linux/macOS) dan
// password_windows.go (Windows) — baca password tanpa echo,
// sesuai platform. Jangan pindahkan ke sini tanpa build tag.

func openCLIStore() (store.Store, func()) {
	cfg := config.LoadServerConfig()
	if cfg.DatabaseURL != "" {
		st, err := store.OpenPostgres(cfg.DatabaseURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Gagal membuka store Postgres: %s\n", err)
			os.Exit(1)
		}
		return st, func() { _ = st.Close() }
	}
	fmt.Fprintln(os.Stderr, "PERINGATAN: DATABASE_URL kosong — user dibuat hanya di memori proses ini dan HILANG saat proses selesai. Isi DATABASE_URL dulu untuk user permanen.")
	return store.NewMemoryStore(), func() {}
}

func promptConfirmedPassword(prompt1, prompt2 string) string {
	password, err := readPasswordHidden(prompt1)
	if err != nil || password == "" {
		fmt.Fprintln(os.Stderr, "Password kosong, dibatalkan.")
		os.Exit(1)
	}
	confirm, err := readPasswordHidden(prompt2)
	if err != nil {
		password = ""
		fmt.Fprintln(os.Stderr, "Gagal membaca konfirmasi password, dibatalkan.")
		os.Exit(1)
	}
	if password != confirm {
		password, confirm = "", ""
		fmt.Fprintln(os.Stderr, "Password tidak sama, dibatalkan.")
		os.Exit(1)
	}
	confirm = ""
	return password
}

func main() {
	_ = godotenv.Load()
	if len(os.Args) < 2 || (os.Args[1] != "create" && os.Args[1] != "passwd") {
		fmt.Fprintln(os.Stderr, "Pemakaian: go run ./cmd/user <create|passwd> --username <nama> [--role admin|viewer]")
		os.Exit(1)
	}
	sub := os.Args[1]
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	username := fs.String("username", "", "username akun (wajib)")
	var role *string
	if sub == "create" {
		role = fs.String("role", "admin", "role: admin atau viewer (default admin)")
	}
	if err := fs.Parse(os.Args[2:]); err != nil {
		os.Exit(1)
	}
	if strings.TrimSpace(*username) == "" {
		fmt.Fprintln(os.Stderr, "username wajib diisi: --username <nama>")
		os.Exit(1)
	}

	st, cleanup := openCLIStore()
	defer cleanup()
	svc := auth.NewService(st, auth.Config{})

	if sub == "create" {
		password := promptConfirmedPassword("Password (min 8 karakter): ", "Ulangi password: ")
		user, err := svc.CreateUser(*username, password, *role)
		password = ""
		if err != nil {
			fmt.Fprintf(os.Stderr, "Gagal membuat user: %s\n", err)
			os.Exit(1)
		}
		fmt.Printf("User %q (%s) berhasil dibuat.\n", user.Username, user.Role)
		return
	}

	password := promptConfirmedPassword("Password baru (min 8 karakter): ", "Ulangi password baru: ")
	user, err := svc.ResetPasswordByUsername(*username, password)
	password = ""
	if err != nil {
		fmt.Fprintf(os.Stderr, "Gagal mengganti password: %s\n", err)
		os.Exit(1)
	}
	fmt.Printf("Password user %q berhasil diganti. Semua sesi lama telah dicabut.\n", user.Username)
}
