package middleware

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
)

func TestAuthRejectsUnboundedOrUnsafeIdentities(t *testing.T) {
	const secret = "test-signing-secret-with-at-least-32-bytes"
	app := fiber.New()
	app.Get("/private", RequireAuth(secret), func(c fiber.Ctx) error { return c.SendStatus(204) })
	for _, test := range []struct {
		id     string
		expiry bool
		method jwt.SigningMethod
		status int
	}{
		{"owner", true, jwt.SigningMethodHS256, 204}, {"", true, jwt.SigningMethodHS256, 401}, {"../owner", true, jwt.SigningMethodHS256, 401},
		{"owner", false, jwt.SigningMethodHS256, 401}, {"owner", true, jwt.SigningMethodHS512, 401},
	} {
		claims := Claims{UserID: test.id}
		if test.expiry {
			claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
		}
		token, err := jwt.NewWithClaims(test.method, claims).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest("GET", "/private", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != test.status {
			t.Fatalf("identity %q: status %d", test.id, response.StatusCode)
		}
	}
}
