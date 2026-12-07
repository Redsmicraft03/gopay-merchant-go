package store

import (
	"errors"
	"testing"
	"time"
)

// Tes ini hanya MemoryStore (tanpa Postgres live). Store Postgres
// nyata (AutoMigrate) BELUM teruji live di sandbox — lihat README.
func TestMemoryStoreReservationDanClaim(t *testing.T) {
	st := NewMemoryStore()
	now, _ := time.Parse(time.RFC3339, "2026-10-28T10:00:00+07:00")
	r := &Reservation{
		OrderID: "ORDER-1", Price: 1000, Fee: 0, UniqueCode: 1216,
		TotalReserved: 2216, Status: "reserved",
		ExpiresAt: "2026-10-28T10:15:00+07:00", CreatedAt: "2026-10-28T10:00:00+07:00",
	}
	if err := st.InsertReservation(r); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, err := st.GetReservationByOrder("ORDER-1")
	if err != nil || got == nil || got.TotalReserved != 2216 {
		t.Fatalf("get = %+v err = %v", got, err)
	}
	active, err := st.GetActiveReservationByTotal(2216, now)
	if err != nil || active == nil || active.OrderID != "ORDER-1" {
		t.Fatalf("active = %+v err = %v", active, err)
	}
	later := now.Add(20 * time.Minute)
	active, _ = st.GetActiveReservationByTotal(2216, later)
	if active != nil {
		t.Fatalf("setelah kedaluwarsa active harus nil, dapat %+v", active)
	}
	if err := st.InsertClaim("TX-001", "ORDER-1", "2026-10-28T10:10:00+07:00"); err != nil {
		t.Fatalf("insert claim: %v", err)
	}
	if err := st.InsertClaim("TX-001", "ORDER-1", "2026-10-28T10:10:00+07:00"); err != nil {
		t.Fatalf("insert claim duplikat harus di-ignore, bukan error: %v", err)
	}
	claimed, _ := st.IsClaimed("TX-001")
	if !claimed {
		t.Fatal("TX-001 harus claimed")
	}
	ids, _ := st.ListClaimed()
	if len(ids) != 1 || ids[0] != "TX-001" {
		t.Fatalf("list claimed = %v, mau [TX-001]", ids)
	}
}

func TestMemoryStoreUserDanSession(t *testing.T) {
	st := NewMemoryStore()
	now := time.Now().UTC()
	admin := &User{
		ID: "u-1", Username: "admin", PasswordHash: "hash1",
		Role: "admin", Disabled: false, CreatedAt: now,
	}
	if err := st.CreateUser(admin); err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if err := st.CreateUser(&User{ID: "u-2", Username: "admin", PasswordHash: "h", Role: "viewer", CreatedAt: now}); !errors.Is(err, ErrUserExists) {
		t.Fatalf("CreateUser duplikat err = %v, mau ErrUserExists", err)
	}
	viewer := &User{
		ID: "u-3", Username: "viewer1", PasswordHash: "hash2",
		Role: "viewer", Disabled: false, CreatedAt: now,
	}
	if err := st.CreateUser(viewer); err != nil {
		t.Fatalf("CreateUser viewer: %v", err)
	}
	gotByName, err := st.GetUserByUsername("admin")
	if err != nil || gotByName == nil || gotByName.ID != "u-1" {
		t.Fatalf("GetUserByUsername = %+v err = %v", gotByName, err)
	}
	gotByID, err := st.GetUserByID("u-3")
	if err != nil || gotByID == nil || gotByID.Username != "viewer1" {
		t.Fatalf("GetUserByID = %+v err = %v", gotByID, err)
	}
	users, err := st.ListUsers()
	if err != nil || len(users) != 2 {
		t.Fatalf("ListUsers = %d err = %v, mau 2", len(users), err)
	}
	nAdmins, err := st.CountEnabledAdmins()
	if err != nil || nAdmins != 1 {
		t.Fatalf("CountEnabledAdmins = %d err = %v, mau 1", nAdmins, err)
	}
	viewer.Disabled = true
	if err := st.UpdateUser(viewer); err != nil {
		t.Fatalf("UpdateUser: %v", err)
	}
	gotViewer, _ := st.GetUserByID("u-3")
	if !gotViewer.Disabled {
		t.Fatal("UpdateUser disabled harus tersimpan")
	}

	sess1 := &Session{
		ID: "s-1", UserID: "u-1", ExpiresAt: now.Add(time.Hour),
		CreatedAt: now, LastSeenAt: now, UserAgent: "ua-1",
	}
	sess2 := &Session{
		ID: "s-2", UserID: "u-1", ExpiresAt: now.Add(time.Hour),
		CreatedAt: now, LastSeenAt: now, UserAgent: "ua-2",
	}
	if err := st.CreateSession(sess1); err != nil {
		t.Fatalf("CreateSession 1: %v", err)
	}
	if err := st.CreateSession(sess2); err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}
	gotSess, err := st.GetSessionByID("s-1")
	if err != nil || gotSess == nil || gotSess.UserAgent != "ua-1" {
		t.Fatalf("GetSessionByID = %+v err = %v", gotSess, err)
	}
	sess1.LastSeenAt = now.Add(5 * time.Minute)
	if err := st.UpdateSession(sess1); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	gotSess, _ = st.GetSessionByID("s-1")
	if !gotSess.LastSeenAt.Equal(sess1.LastSeenAt) {
		t.Fatalf("UpdateSession LastSeenAt = %v, mau %v", gotSess.LastSeenAt, sess1.LastSeenAt)
	}
	if err := st.DeleteSession("s-1"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if gone, _ := st.GetSessionByID("s-1"); gone != nil {
		t.Fatalf("s-1 harus terhapus, dapat %+v", gone)
	}
	if err := st.DeleteSessionsByUser("u-1"); err != nil {
		t.Fatalf("DeleteSessionsByUser: %v", err)
	}
	if gone2, _ := st.GetSessionByID("s-2"); gone2 != nil {
		t.Fatalf("s-2 harus terhapus, dapat %+v", gone2)
	}
}
