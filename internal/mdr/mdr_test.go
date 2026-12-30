package mdr

import "testing"

func TestRandomUniqueCodeDalamRentang(t *testing.T) {
	for i := 0; i < 200; i++ {
		code, err := RandomUniqueCode()
		if err != nil || code < UniqueCodeMin || code > UniqueCodeMax {
			t.Fatalf("RandomUniqueCode() = %d, %v; mau 199-1999", code, err)
		}
	}
}
