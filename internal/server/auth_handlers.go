package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"gopay-merchant-go/internal/auth"
	"gopay-merchant-go/internal/store"
)

// Handler auth (desain §5.1–§5.2, handoff BA §3.1–§3.2).
// Semua response user TANPA hash password.

// userPublic adalah tampilan user yang aman dikirim ke client.
func userPublic(u *store.User) fiber.Map {
	return fiber.Map{"id": u.ID, "username": u.Username, "role": u.Role, "disabled": u.Disabled}
}

type loginBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(c fiber.Ctx) error {
	var body loginBody
	if err := c.Bind().JSON(&body); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "Body harus JSON."})
	}
	if strings.TrimSpace(body.Username) == "" || body.Password == "" {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "username dan password wajib diisi."})
	}
	user, token, err := s.auth.Login(body.Username, body.Password, c.Get("User-Agent"), c.IP())
	if err != nil {
		if errors.Is(err, auth.ErrRateLimited) {
			return c.Status(429).JSON(fiber.Map{"error": auth.RateLimitError})
		}
		if errors.Is(err, auth.ErrInvalidCredentials) {
			return c.Status(401).JSON(fiber.Map{"error": auth.GenericLoginError})
		}
		return c.Status(500).JSON(fiber.Map{"error": "konfigurasi-tidak-valid", "detail": "Login gagal."})
	}
	// Masa cookie mengikuti TTL sesi (sliding diperpanjang tiap request).
	s.auth.SetSessionCookie(c, token, time.Now().UTC().Add(s.auth.Config().SessionTTL))
	return c.JSON(fiber.Map{"user": userPublic(user)})
}

func (s *Server) handleLogout(c fiber.Ctx) error {
	// Boleh tanpa sesi; tetap 200 dan cookie dibersihkan.
	_ = s.auth.Logout(c.Cookies(auth.CookieName))
	s.auth.ClearSessionCookie(c)
	return c.JSON(fiber.Map{"ok": true})
}

func (s *Server) handleMe(c fiber.Ctx) error {
	user, ok := auth.CurrentUser(c)
	if !ok || user == nil {
		return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
	}
	return c.JSON(fiber.Map{"user": userPublic(user)})
}

// handleLoginPage menyajikan web/login.html (dibaca dari disk tiap
// request, seperti handleUI). Bila file tidak ditemukan, jawab 404
// JSON — JANGAN crash.
func (s *Server) handleLoginPage(c fiber.Ctx) error {
	loginPath := filepath.Join(filepath.Dir(s.cfg.UIPath), "login.html")
	html, err := os.ReadFile(loginPath)
	if err != nil {
		return c.Status(404).JSON(fiber.Map{
			"error": "not-found", "detail": "Halaman login belum tersedia.",
		})
	}
	c.Set("Content-Type", "text/html; charset=utf-8")
	return c.Send(html)
}

type createUserBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

func (s *Server) handleCreateUser(c fiber.Ctx) error {
	var body createUserBody
	if err := c.Bind().JSON(&body); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "Body harus JSON."})
	}
	user, err := s.auth.CreateUser(body.Username, body.Password, body.Role)
	if err != nil {
		if errors.Is(err, auth.ErrUserExists) {
			return c.Status(409).JSON(fiber.Map{"error": "username-sudah-ada"})
		}
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": err.Error()})
	}
	return c.Status(201).JSON(fiber.Map{"user": userPublic(user)})
}

func (s *Server) handleListUsers(c fiber.Ctx) error {
	users, err := s.auth.ListUsers()
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": "konfigurasi-tidak-valid", "detail": "Gagal membaca daftar user."})
	}
	out := make([]fiber.Map, 0, len(users))
	for _, u := range users {
		out = append(out, userPublic(u))
	}
	return c.JSON(out)
}

func (s *Server) handleDisableUser(c fiber.Ctx) error {
	actor, ok := auth.CurrentUser(c)
	if !ok || actor == nil {
		return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
	}
	target, err := s.auth.DisableUser(actor.ID, c.Params("id"))
	if err != nil {
		if errors.Is(err, auth.ErrUserNotFound) {
			return c.Status(404).JSON(fiber.Map{"error": "not-found", "detail": "User tidak ditemukan."})
		}
		if errors.Is(err, auth.ErrCannotDisableSelf) || errors.Is(err, auth.ErrCannotDisableLastAdmin) {
			return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": err.Error()})
		}
		return c.Status(500).JSON(fiber.Map{"error": "konfigurasi-tidak-valid", "detail": "Gagal menonaktifkan user."})
	}
	return c.JSON(fiber.Map{"user": userPublic(target)})
}

type confirmBody struct {
	Password string `json:"password"`
}

// handleConfirm menerbitkan token step-up (10 menit, terikat sesi itu
// saja — ASUMSI Q12, belum dikunci lead).
func (s *Server) handleConfirm(c fiber.Ctx) error {
	user, ok := auth.CurrentUser(c)
	if !ok || user == nil {
		return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
	}
	sess, ok := auth.CurrentSession(c)
	if !ok || sess == nil {
		return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
	}
	var body confirmBody
	if err := c.Bind().JSON(&body); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "Body harus JSON."})
	}
	if body.Password == "" {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "password wajib diisi."})
	}
	token, expires, err := s.auth.CreateStepUp(user, sess, body.Password, c.IP())
	if err != nil {
		if errors.Is(err, auth.ErrRateLimited) {
			return c.Status(429).JSON(fiber.Map{"error": auth.RateLimitError})
		}
		if errors.Is(err, auth.ErrInvalidCredentials) {
			return c.Status(401).JSON(fiber.Map{"error": auth.GenericLoginError})
		}
		return c.Status(500).JSON(fiber.Map{"error": "konfigurasi-tidak-valid", "detail": "Konfirmasi gagal."})
	}
	return c.JSON(fiber.Map{
		"ok": true, "step_up_token": token,
		"expires_at": expires.Format(time.RFC3339),
	})
}

type changePasswordBody struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// handleChangePassword mengganti password user yang sedang login lalu
// mencabut semua sesi miliknya (ASUMSI P6, belum dikunci lead).
func (s *Server) handleChangePassword(c fiber.Ctx) error {
	user, ok := auth.CurrentUser(c)
	if !ok || user == nil {
		return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
	}
	var body changePasswordBody
	if err := c.Bind().JSON(&body); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "Body harus JSON."})
	}
	if body.OldPassword == "" || body.NewPassword == "" {
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": "old_password dan new_password wajib diisi."})
	}
	err := s.auth.ChangePassword(user.ID, body.OldPassword, body.NewPassword, c.IP())
	if err != nil {
		if errors.Is(err, auth.ErrRateLimited) {
			return c.Status(429).JSON(fiber.Map{"error": auth.RateLimitError})
		}
		if errors.Is(err, auth.ErrInvalidCredentials) {
			return c.Status(401).JSON(fiber.Map{"error": auth.GenericLoginError})
		}
		return c.Status(400).JSON(fiber.Map{"error": "input-tidak-valid", "detail": err.Error()})
	}
	s.auth.ClearSessionCookie(c)
	return c.JSON(fiber.Map{"ok": true})
}
