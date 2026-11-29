package webui

import (
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func TestFileDeletionReturnsAPIStatusToJavaScript(t *testing.T) {
	for _, status := range []int{204, 401, 404, 500} {
		for _, xhr := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/xhr=%t", status, xhr), func(t *testing.T) {
				app := fiber.New()
				calls := 0
				app.Delete("/api/files/fixture", func(c fiber.Ctx) error {
					calls++
					if c.Get("Authorization") != "Bearer fixture-token" {
						t.Error("deletion did not use the authenticated session")
					}
					return c.Status(status).JSON(fiber.Map{"error": "fixture_error"})
				})
				if _, err := New(app, Config{
					TemplatesDir: "../../web/templates", TranslationsFile: "../../web/static/translations.json",
					AuthCookieName: "auth-session",
				}, nil); err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest("POST", "/delete/fixture?folder_id=root", nil)
				request.Header.Set("Cookie", "auth-session=fixture-token")
				if xhr {
					request.Header.Set("X-Requested-With", "XMLHttpRequest")
				}
				response, err := app.Test(request)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				want := fiber.StatusFound
				if xhr {
					want = status
				}
				if response.StatusCode != want || calls != 1 {
					t.Fatalf("deletion returned status=%d calls=%d, want status=%d", response.StatusCode, calls, want)
				}
				if xhr && status >= 400 {
					body, err := io.ReadAll(response.Body)
					if err != nil || !strings.Contains(string(body), "fixture_error") {
						t.Fatal("API deletion error was lost")
					}
				}
			})
		}
	}
}
