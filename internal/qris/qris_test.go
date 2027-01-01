package qris

import (
	"fmt"
	"strings"
	"testing"
)

func buildSignedTestQR(fields []TLV) string {
	var b strings.Builder
	for _, f := range fields {
		b.WriteString(f.Tag)
		fmt.Fprintf(&b, "%02d", len(f.Value))
		b.WriteString(f.Value)
	}
	b.WriteString("6304")
	fmt.Fprintf(&b, "%04X", CRC16CCITT([]byte(b.String())))
	return b.String()
}

func findTag(tlvs []TLV, tag string) (string, int) {
	count := 0
	val := ""
	for _, t := range tlvs {
		if t.Tag == tag {
			count++
			val = t.Value
		}
	}
	return val, count
}

func TestCRC16CCITTCheckVector(t *testing.T) {
	got := CRC16CCITT([]byte("123456789"))
	const want uint16 = 0x29B1
	if got != want {
		t.Fatalf("CRC16CCITT(\"123456789\") = 0x%04X, mau 0x%04X", got, want)
	}
}

func TestBuildDynamicPayloadFromStatic(t *testing.T) {
	static := buildSignedTestQR([]TLV{
		{Tag: "00", Value: "01"},
		{Tag: "01", Value: "11"},
		{Tag: "26", Value: "0014ID.CO.GOPAY.WW0118ID10200000000000010303UMI"},
		{Tag: "52", Value: "5411"},
		{Tag: "53", Value: "360"},
		{Tag: "58", Value: "ID"},
		{Tag: "59", Value: "TOKO DUMMY"},
		{Tag: "60", Value: "JAKARTA"},
		{Tag: "61", Value: "12345"},
	})

	dyn1, err := BuildDynamicPayload(static, 25099)
	if err != nil {
		t.Fatalf("BuildDynamicPayload: %v", err)
	}
	dyn2, err := BuildDynamicPayload(static, 25099)
	if err != nil {
		t.Fatalf("BuildDynamicPayload kedua: %v", err)
	}
	if dyn1 != dyn2 {
		t.Fatalf("payload tidak deterministik:\n1: %s\n2: %s", dyn1, dyn2)
	}

	tlvs, err := ValidatePayload(dyn1)
	if err != nil {
		t.Fatalf("ValidatePayload(dynamic): %v", err)
	}
	if v, n := findTag(tlvs, "01"); n != 1 || v != "12" {
		t.Fatalf("tag 01 = (%q, %d), mau (\"12\", 1)", v, n)
	}
	if v, n := findTag(tlvs, "54"); n != 1 || v != "25099" {
		t.Fatalf("tag 54 = (%q, %d), mau (\"25099\", 1)", v, n)
	}
	// Pastikan tag 54 tepat setelah tag 53.
	idx53, idx54 := -1, -1
	for i, item := range tlvs {
		if item.Tag == "53" {
			idx53 = i
		}
		if item.Tag == "54" {
			idx54 = i
		}
	}
	if idx53 < 0 || idx54 != idx53+1 {
		t.Fatalf("posisi tag 53=%d tag 54=%d, mau tag 54 tepat setelah tag 53", idx53, idx54)
	}
	// Pastikan tag lain tetap utuh.
	for _, want := range []TLV{
		{Tag: "26", Value: "0014ID.CO.GOPAY.WW0118ID10200000000000010303UMI"},
		{Tag: "52", Value: "5411"},
		{Tag: "53", Value: "360"},
		{Tag: "58", Value: "ID"},
		{Tag: "59", Value: "TOKO DUMMY"},
		{Tag: "60", Value: "JAKARTA"},
		{Tag: "61", Value: "12345"},
	} {
		if v, n := findTag(tlvs, want.Tag); n != 1 || v != want.Value {
			t.Fatalf("tag %s = (%q, %d), mau (%q, 1)", want.Tag, v, n, want.Value)
		}
	}
}

func TestBuildDynamicPayloadReplacesExistingTag54(t *testing.T) {
	static := buildSignedTestQR([]TLV{
		{Tag: "00", Value: "01"},
		{Tag: "01", Value: "12"},
		{Tag: "26", Value: "0014ID.CO.GOPAY.WW"},
		{Tag: "53", Value: "360"},
		{Tag: "54", Value: "10000"},
		{Tag: "58", Value: "ID"},
		{Tag: "59", Value: "TOKO DUMMY"},
		{Tag: "60", Value: "JAKARTA"},
	})
	dyn, err := BuildDynamicPayload(static, 42500)
	if err != nil {
		t.Fatalf("BuildDynamicPayload: %v", err)
	}
	tlvs, err := ValidatePayload(dyn)
	if err != nil {
		t.Fatalf("ValidatePayload: %v", err)
	}
	if v, n := findTag(tlvs, "54"); n != 1 || v != "42500" {
		t.Fatalf("tag 54 = (%q, %d), mau (\"42500\", 1)", v, n)
	}
}

func TestBuildDynamicPayloadInsertsMissing01And54Before58(t *testing.T) {
	static := buildSignedTestQR([]TLV{
		{Tag: "00", Value: "01"},
		{Tag: "26", Value: "0014ID.CO.GOPAY.WW"},
		{Tag: "58", Value: "ID"},
		{Tag: "59", Value: "TOKO DUMMY"},
		{Tag: "60", Value: "JAKARTA"},
	})
	dyn, err := BuildDynamicPayload(static, 15000)
	if err != nil {
		t.Fatalf("BuildDynamicPayload: %v", err)
	}
	tlvs, err := ValidatePayload(dyn)
	if err != nil {
		t.Fatalf("ValidatePayload: %v", err)
	}
	if v, n := findTag(tlvs, "01"); n != 1 || v != "12" {
		t.Fatalf("tag 01 = (%q, %d), mau (\"12\", 1)", v, n)
	}
	if v, n := findTag(tlvs, "54"); n != 1 || v != "15000" {
		t.Fatalf("tag 54 = (%q, %d), mau (\"15000\", 1)", v, n)
	}
	idx54, idx58 := -1, -1
	for i, item := range tlvs {
		if item.Tag == "54" {
			idx54 = i
		}
		if item.Tag == "58" {
			idx58 = i
		}
	}
	if idx54 < 0 || idx58 != idx54+1 {
		t.Fatalf("posisi tag 54=%d tag 58=%d, mau tag 54 tepat sebelum tag 58", idx54, idx58)
	}
}

func TestBuildDynamicPayloadErrors(t *testing.T) {
	validStatic := buildSignedTestQR([]TLV{
		{Tag: "00", Value: "01"},
		{Tag: "01", Value: "11"},
		{Tag: "53", Value: "360"},
		{Tag: "58", Value: "ID"},
	})
	corruptCRC := validStatic[:len(validStatic)-4] + "0000"
	if corruptCRC == validStatic {
		corruptCRC = validStatic[:len(validStatic)-4] + "FFFF"
	}
	wrongTag00 := buildSignedTestQR([]TLV{
		{Tag: "00", Value: "02"},
		{Tag: "58", Value: "ID"},
	})
	missingCRC := "000201010211"

	cases := []struct {
		name    string
		payload string
		amount  int64
	}{
		{"amount zero", validStatic, 0},
		{"amount negative", validStatic, -100},
		{"amount over 13 digits", validStatic, 10000000000000},
		{"empty payload", "", 1000},
		{"corrupted crc", corruptCRC, 1000},
		{"truncated tlv", "00020101021", 1000},
		{"non-digit tag", "AA02016304ABCD", 1000},
		{"non-digit length", "00AA016304ABCD", 1000},
		{"wrong tag 00", wrongTag00, 1000},
		{"missing tag 63", missingCRC, 1000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildDynamicPayload(tc.payload, tc.amount); err == nil {
				t.Fatalf("BuildDynamicPayload(%s) sukses, seharusnya error", tc.name)
			}
		})
	}
}
