// Package mdr menyimpan konstanta legacy kode unik dan error tabrakan total.
//
// Model fee 0,3% di atas Rp500.000 (`FeeFor`) dan helper `BreakdownFor`
// sudah dihapus mengikuti kontrak push v0.2 (nominal diperlakukan opaque;
// alokasi kode unik dan perhitungan payable dilakukan di backend).
// Semua nominal integer rupiah. Tidak ada HP/OTP/token/secret di sini.
package mdr

import (
	"crypto/rand"
	"math/big"
)

const (
	// UniqueCodeMin / Max adalah rentang kode unik legacy.
	UniqueCodeMin = int64(199)
	UniqueCodeMax = int64(1999)
	// ReserveDurationMs adalah durasi reservasi legacy (15 menit).
	ReserveDurationMs = int64(15 * 60 * 1000)
	// MaxUniqueAttempts adalah percobaan regenerasi kode bila tabrakan.
	MaxUniqueAttempts = 20
)

// RandomUniqueCode menghasilkan kode unik acak 199-1999 dari
// crypto/rand (BUKAN math/rand, supaya tidak mudah ditebak).
func RandomUniqueCode() (int64, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(UniqueCodeMax-UniqueCodeMin+1))
	if err != nil {
		return 0, err
	}
	return UniqueCodeMin + n.Int64(), nil
}

// TotalKembarManualError adalah error fallback manual: total kembar,
// JANGAN auto-credit. Pemanggil WAJIB fallback manual.
type TotalKembarManualError struct{}

func (e *TotalKembarManualError) Error() string {
	return "Total bayar sudah dipakai order aktif lain; lanjutkan manual, jangan auto-credit."
}

// Code adalah kode error yang dipakai pemanggil (mis. HTTP 409).
func (e *TotalKembarManualError) Code() string { return "total-kembar-manual" }
