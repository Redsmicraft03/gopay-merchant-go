// Package qris mengonversi payload QRIS statis EMVCo menjadi payload
// QRIS dinamis dengan nominal tertanam (Tag 01 = "12", Tag 54 = nominal,
// Tag 63 = CRC-16/CCITT-FALSE).
//
// Paket ini hanya menggunakan stdlib dan tidak menyentuh klien GoBiz.
// Batas jujur: karena tidak ada pembuatan invoice server-side di PSP,
// expiry dan single-use tidak ditolak di dalam aplikasi pembayar.
package qris

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// MaxAmountDigits membatasi panjang string nominal Tag 54 sesuai EMVCo.
	MaxAmountDigits = 13
)

// TLV merepresentasikan satu objek EMVCo Tag-Length-Value.
type TLV struct {
	Tag   string
	Value string
}

// CRC16CCITT menghitung checksum CRC-16/CCITT-FALSE
// (polynomial 0x1021, initial 0xFFFF, non-reflected, xorOut 0x0000).
func CRC16CCITT(data []byte) uint16 {
	var crc uint16 = 0xFFFF
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if (crc & 0x8000) != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func isTwoDigits(s string) bool {
	return len(s) == 2 && s[0] >= '0' && s[0] <= '9' && s[1] >= '0' && s[1] <= '9'
}

// ParseTLV mem-parse string EMVCo TLV secara ketat dari awal sampai akhir.
func ParseTLV(payload string) ([]TLV, error) {
	if payload == "" {
		return nil, errors.New("payload QRIS kosong")
	}
	var out []TLV
	pos := 0
	for pos < len(payload) {
		if pos+4 > len(payload) {
			return nil, fmt.Errorf("payload QRIS terpotong di offset %d", pos)
		}
		tag := payload[pos : pos+2]
		lenStr := payload[pos+2 : pos+4]
		if !isTwoDigits(tag) {
			return nil, fmt.Errorf("tag EMVCo tidak valid di offset %d: %q", pos, tag)
		}
		if !isTwoDigits(lenStr) {
			return nil, fmt.Errorf("panjang EMVCo tidak valid di offset %d: %q", pos, lenStr)
		}
		length, err := strconv.Atoi(lenStr)
		if err != nil || length < 0 {
			return nil, fmt.Errorf("panjang EMVCo gagal dibaca di offset %d", pos)
		}
		valStart := pos + 4
		valEnd := valStart + length
		if valEnd > len(payload) {
			return nil, fmt.Errorf("nilai tag %s terpotong di offset %d", tag, pos)
		}
		out = append(out, TLV{
			Tag:   tag,
			Value: payload[valStart:valEnd],
		})
		pos = valEnd
	}
	return out, nil
}

// ValidatePayload memvalidasi struktur EMVCo, Tag 00 = "01",
// dan checksum CRC-16/CCITT-FALSE pada Tag 63 di akhir payload.
func ValidatePayload(payload string) ([]TLV, error) {
	trimmed := strings.TrimSpace(payload)
	tlvs, err := ParseTLV(trimmed)
	if err != nil {
		return nil, err
	}
	if len(tlvs) == 0 {
		return nil, errors.New("payload QRIS kosong")
	}
	if tlvs[0].Tag != "00" || tlvs[0].Value != "01" {
		return nil, fmt.Errorf("tag 00 harus bernilai \"01\", ditemukan tag %q=%q", tlvs[0].Tag, tlvs[0].Value)
	}
	last := tlvs[len(tlvs)-1]
	if last.Tag != "63" || len(last.Value) != 4 {
		return nil, errors.New("payload QRIS wajib diakhiri tag 63 sepanjang 4 karakter")
	}
	body := trimmed[:len(trimmed)-4]
	expected := fmt.Sprintf("%04X", CRC16CCITT([]byte(body)))
	if strings.ToUpper(last.Value) != expected {
		return nil, fmt.Errorf("checksum CRC-16 tidak cocok: dapat %q, seharusnya %q", strings.ToUpper(last.Value), expected)
	}
	return tlvs, nil
}

// BuildDynamicPayload mengubah payload QRIS statis menjadi payload dinamis
// dengan Tag 01 = "12", Tag 54 = amount (integer rupiah > 0), dan Tag 63 baru.
func BuildDynamicPayload(staticPayload string, amount int64) (string, error) {
	if amount <= 0 {
		return "", errors.New("amount harus lebih dari 0")
	}
	amountStr := strconv.FormatInt(amount, 10)
	if len(amountStr) > MaxAmountDigits {
		return "", fmt.Errorf("amount melebihi %d digit", MaxAmountDigits)
	}
	tlvs, err := ValidatePayload(staticPayload)
	if err != nil {
		return "", err
	}

	// Buang CRC lama (tag 63 di akhir) dan perbarui tag 01 serta tag 54 bila ada.
	hasTag01 := false
	hasTag54 := false
	base := make([]TLV, 0, len(tlvs)+1)
	for _, t := range tlvs[:len(tlvs)-1] {
		if t.Tag == "63" {
			continue
		}
		if t.Tag == "01" {
			t.Value = "12"
			hasTag01 = true
		}
		if t.Tag == "54" {
			t.Value = amountStr
			hasTag54 = true
		}
		base = append(base, t)
	}

	if !hasTag01 {
		with01 := make([]TLV, 0, len(base)+1)
		for i, t := range base {
			with01 = append(with01, t)
			if i == 0 {
				with01 = append(with01, TLV{Tag: "01", Value: "12"})
			}
		}
		base = with01
	}

	if !hasTag54 {
		inserted := false
		with54 := make([]TLV, 0, len(base)+1)
		for _, t := range base {
			if !inserted && t.Tag == "58" {
				// Bila tag 53 tidak ada, sisipkan tepat sebelum tag 58.
				with54 = append(with54, TLV{Tag: "54", Value: amountStr})
				inserted = true
			}
			with54 = append(with54, t)
			if !inserted && t.Tag == "53" {
				with54 = append(with54, TLV{Tag: "54", Value: amountStr})
				inserted = true
			}
		}
		if !inserted {
			with54 = append(with54, TLV{Tag: "54", Value: amountStr})
		}
		base = with54
	}

	var b strings.Builder
	for _, t := range base {
		if len(t.Value) > 99 {
			return "", fmt.Errorf("nilai tag %s melebihi 99 byte", t.Tag)
		}
		b.WriteString(t.Tag)
		fmt.Fprintf(&b, "%02d", len(t.Value))
		b.WriteString(t.Value)
	}
	b.WriteString("6304")
	crc := CRC16CCITT([]byte(b.String()))
	fmt.Fprintf(&b, "%04X", crc)
	return b.String(), nil
}
