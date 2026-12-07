package auth

import (
	"time"

	"github.com/gofiber/fiber/v3"

	"gopay-merchant-go/internal/store"
)

// Middleware + cookie sesi untuk Fiber.
//
//   - RequireAuth: cookie sesi valid, bila tidak 401 {"error":"unauthorized"}.
//   - RequireRole: role user harus sama, bila tidak 403 {"error":"forbidden"}.
//   - RequireStepUp: action dari origin dashboard (APP_URL) + sesi valid
//     lolos tanpa token; dari origin lain wajib header X-Step-Up-Token
//     yang valid, bila tidak 401 {"error":"konfirmasi password diperlukan"}.
//
// User + sesi yang lolos disimpan di c.Locals("auth_user") dan
// c.Locals("auth_session").

// ctxUserKey / ctxSessionKey adalah kunci Locals Fiber.
const (
	ctxUserKey    = "auth_user"
	ctxSessionKey = "auth_session"
)

// CurrentUser mengambil user dari Locals (sudah diautentikasi middleware).
func CurrentUser(c fiber.Ctx) (*store.User, bool) {
	u, ok := c.Locals(ctxUserKey).(*store.User)
	return u, ok
}

// CurrentSession mengambil sesi dari Locals.
func CurrentSession(c fiber.Ctx) (*store.Session, bool) {
	s, ok := c.Locals(ctxSessionKey).(*store.Session)
	return s, ok
}

// RequireAuth adalah middleware: wajib cookie sesi valid.
func (s *Service) RequireAuth(c fiber.Ctx) error {
	user, sess, err := s.ValidateSession(c.Cookies(CookieName))
	if err != nil {
		return c.Status(401).JSON(fiber.Map{"error": "unauthorized"})
	}
	c.Locals(ctxUserKey, user)
	c.Locals(ctxSessionKey, sess)
	return c.Next()
}

// RequireRole adalah middleware: user harus punya role itu.
// Dipakai setelah RequireAuth.
func (s *Service) RequireRole(role string) fiber.Handler {
	return func(c fiber.Ctx) error {
		user, ok := CurrentUser(c)
		if !ok || user == nil || user.Role != role {
			return c.Status(403).JSON(fiber.Map{"error": "forbidden"})
		}
		return c.Next()
	}
}

// RequireStepUp adalah middleware action: dari origin dashboard
// (APP_URL) lolos; dari tempat lain wajib X-Step-Up-Token valid
// untuk sesi itu. Dipakai setelah RequireAuth (+ RequireRole admin).
func (s *Service) RequireStepUp(c fiber.Ctx) error {
	if s.OriginMatchesAppURL(c.Get("Origin"), c.Get("Referer")) {
		return c.Next()
	}
	sess, ok := CurrentSession(c)
	if !ok || sess == nil {
		return c.Status(401).JSON(fiber.Map{"error": StepUpRequiredError})
	}
	if !s.ValidateStepUp(sess.ID, c.Get("X-Step-Up-Token")) {
		return c.Status(401).JSON(fiber.Map{"error": StepUpRequiredError})
	}
	return c.Next()
}

// SetSessionCookie memasang cookie sesi login.
func (s *Service) SetSessionCookie(c fiber.Ctx, token string, expires time.Time) {
	c.Cookie(&fiber.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
		HTTPOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: fiber.CookieSameSiteLaxMode,
	})
}

// ClearSessionCookie menghapus cookie sesi (logout).
func (s *Service) ClearSessionCookie(c fiber.Ctx) {
	c.Cookie(&fiber.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Now().Add(-time.Hour),
		MaxAge:   -1,
		HTTPOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: fiber.CookieSameSiteLaxMode,
	})
}
