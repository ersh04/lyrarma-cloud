package webui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/lyrarma/cloud-api/src/models"
	"github.com/valyala/fasthttp"
)

func TestUploadForwardsMultipartBody(t *testing.T) {
	for _, mode := range []struct {
		name          string
		stream        bool
		preparse      bool
		bufferInRoute bool
	}{
		{name: "stream", stream: true},
		{name: "buffered"},
		{name: "preparsed", preparse: true},
		{name: "stream with preparse", stream: true, preparse: true},
		{name: "buffered by middleware", stream: true, bufferInRoute: true},
	} {
		sizes := []int{0, 1024, 1024 * 1024}
		if mode.preparse {
			sizes = append(sizes, 17*1024*1024)
		}
		for _, size := range sizes {
			t.Run(fmt.Sprintf("%s/%d", mode.name, size), func(t *testing.T) {
				content := bytes.Repeat([]byte("x"), size)
				body, contentType := uploadTestForm(t, content)
				api := fiber.New(fiber.Config{BodyLimit: 20 * 1024 * 1024})
				calls := 0
				api.Post("/api/files/upload", func(c fiber.Ctx) error {
					calls++
					if c.Get("Authorization") != "Bearer fixture-token" || c.Get("Cookie") != "" {
						t.Error("upload authentication was not forwarded safely")
					}
					if c.Query("folder_id") != "root" {
						t.Error("upload folder was lost")
					}
					form, err := c.Request().MultipartForm()
					if err != nil {
						return c.Status(400).JSON(fiber.Map{"error": "parse_error", "message": err.Error()})
					}
					defer form.RemoveAll()
					if values := form.Value["description"]; len(values) != 1 || values[0] != "fixture" {
						t.Error("additional multipart fields were lost")
					}
					header, err := c.FormFile("file")
					if err != nil {
						return c.Status(400).JSON(fiber.Map{"error": "missing_file"})
					}
					file, err := header.Open()
					if err != nil {
						t.Error(err)
						return c.SendStatus(500)
					}
					defer file.Close()
					got, err := io.ReadAll(file)
					if err != nil || !bytes.Equal(got, content) || header.Filename != "КиТС.docx" {
						t.Errorf("uploaded file changed: name=%q size=%d error=%v", header.Filename, len(got), err)
					}
					return c.Status(201).JSON(models.FileEntry{ID: "fixture", OriginalName: header.Filename, Size: header.Size})
				})
				if mode.bufferInRoute {
					api.Use("/upload", func(c fiber.Ctx) error {
						_ = c.Body()
						return c.Next()
					})
				}
				if _, err := New(api, Config{
					TemplatesDir: "../../web/templates", TranslationsFile: "../../web/static/translations.json",
					AuthCookieName: "auth-session",
				}, nil); err != nil {
					t.Fatal(err)
				}
				root := fiber.New(fiber.Config{BodyLimit: 20 * 1024 * 1024, StreamRequestBody: mode.stream, DisablePreParseMultipartForm: !mode.preparse})
				root.Use("/", api)
				request := httptest.NewRequest("POST", "/upload?folder_id=root", bytes.NewReader(body))
				request.Header.Set("Content-Type", contentType)
				request.Header.Set("Cookie", "auth-session=fixture-token")
				request.Header.Set("Authorization", "Bearer untrusted-header")
				request.Header.Set("X-Requested-With", "XMLHttpRequest")
				request.Header.Set("Connection", "close")
				response, err := root.Test(request, fiber.TestConfig{Timeout: 10 * time.Second, FailOnTimeout: true})
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				output, err := io.ReadAll(response.Body)
				if err != nil || response.StatusCode != 201 || calls != 1 {
					t.Fatalf("upload failed: status=%d calls=%d error=%v body=%s", response.StatusCode, calls, err, output)
				}
				var result struct {
					File models.FileEntry `json:"file"`
				}
				if err := json.Unmarshal(output, &result); err != nil || result.File.Size != int64(size) || result.File.ID != "fixture" {
					t.Fatalf("invalid upload response: %s", output)
				}
			})
		}
	}
}

func TestUploadPreservesEarlyAPIError(t *testing.T) {
	for _, status := range []int{400, 401, 413, 507} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			api := fiber.New()
			api.Post("/api/files/upload", func(c fiber.Ctx) error {
				return c.Status(status).JSON(fiber.Map{"error": "fixture_error"})
			})
			if _, err := New(api, Config{
				TemplatesDir: "../../web/templates", TranslationsFile: "../../web/static/translations.json",
				AuthCookieName: "auth-session",
			}, nil); err != nil {
				t.Fatal(err)
			}
			body, contentType := uploadTestForm(t, []byte("fixture"))
			request := httptest.NewRequest("POST", "/upload", bytes.NewReader(body))
			request.Header.Set("Content-Type", contentType)
			request.Header.Set("Cookie", "auth-session=fixture-token")
			request.Header.Set("X-Requested-With", "XMLHttpRequest")
			request.Header.Set("Connection", "close")
			response, err := api.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			output, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != status || !bytes.Contains(output, []byte(`"fixture_error"`)) {
				t.Fatalf("API error was not preserved: status=%d error=%v body=%s", response.StatusCode, err, output)
			}
		})
	}
}

func TestForwardedRequestBodyStopsWhenUnused(t *testing.T) {
	var request fasthttp.Request
	request.SetBodyString("fixture")
	body, release := forwardedRequestBody(&request)
	if body == nil {
		t.Fatal("buffered body was dropped")
	}
	release()
	request.Reset()
}

type uploadTrackedStream struct {
	io.Reader
	closes int
}

func (stream *uploadTrackedStream) Close() error {
	stream.closes++
	return nil
}

func TestForwardedRequestBodyKeepsOriginalStreamOwnership(t *testing.T) {
	stream := &uploadTrackedStream{Reader: bytes.NewReader([]byte("fixture"))}
	var original, internal fasthttp.Request
	original.SetBodyStream(stream, 7)
	defer original.Reset()
	body, release := forwardedRequestBody(&original)
	defer release()
	internal.SetBodyStream(body, -1)
	got, err := io.ReadAll(internal.BodyStream())
	if err != nil || string(got) != "fixture" {
		t.Fatalf("forwarded stream changed: %q, %v", got, err)
	}
	if err := internal.CloseBodyStream(); err != nil {
		t.Fatal(err)
	}
	if stream.closes != 0 {
		t.Fatalf("internal API closed the externally owned stream %d times", stream.closes)
	}
	if err := original.CloseBodyStream(); err != nil {
		t.Fatal(err)
	}
	if stream.closes != 1 {
		t.Fatalf("original request must close its stream exactly once, got %d", stream.closes)
	}
}

func TestConcurrentStreamingUploads(t *testing.T) {
	api := fiber.New(fiber.Config{BodyLimit: 2 * 1024 * 1024})
	api.Post("/api/files/upload", func(c fiber.Ctx) error {
		form, err := c.Request().MultipartForm()
		if err != nil {
			return c.Status(400).JSON(fiber.Map{"error": err.Error()})
		}
		defer form.RemoveAll()
		header, err := c.FormFile("file")
		if err != nil {
			return c.Status(400).SendString(err.Error())
		}
		file, err := header.Open()
		if err != nil {
			return c.Status(500).SendString(err.Error())
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || !bytes.Equal(data, bytes.Repeat([]byte("x"), 100*1024)) {
			return c.Status(400).SendString("file content changed")
		}
		if c.Query("folder_id") != "parallel-folder" {
			return c.Status(400).SendString("upload folder changed")
		}
		return c.Status(201).JSON(models.FileEntry{ID: "fixture", OriginalName: header.Filename, Size: header.Size})
	})
	if _, err := New(api, Config{
		TemplatesDir: "../../web/templates", TranslationsFile: "../../web/static/translations.json",
		AuthCookieName: "auth-session",
	}, nil); err != nil {
		t.Fatal(err)
	}
	api.Handler()
	root := fiber.New(fiber.Config{BodyLimit: 2 * 1024 * 1024, StreamRequestBody: true, DisablePreParseMultipartForm: true})
	root.Use("/", api)
	response, err := root.Test(httptest.NewRequest("GET", "/health", nil))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	body, contentType := uploadTestForm(t, bytes.Repeat([]byte("x"), 100*1024))
	errors := make(chan error, 3)
	var workers sync.WaitGroup
	for range 3 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for range 20 {
				request := httptest.NewRequest("POST", "/upload?folder_id=parallel-folder", bytes.NewReader(body))
				request.Header.Set("Content-Type", contentType)
				request.Header.Set("Cookie", "auth-session=fixture-token")
				request.Header.Set("X-Requested-With", "XMLHttpRequest")
				request.Header.Set("Connection", "close")
				response, err := root.Test(request, fiber.TestConfig{Timeout: 10 * time.Second, FailOnTimeout: true})
				if err != nil {
					errors <- err
					return
				}
				output, err := io.ReadAll(response.Body)
				response.Body.Close()
				if err != nil || response.StatusCode != 201 {
					errors <- fmt.Errorf("concurrent upload: status=%d error=%v body=%s", response.StatusCode, err, output)
					return
				}
			}
		}()
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
}

func uploadTestForm(t *testing.T, content []byte) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("description", "fixture"); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("file", "КиТС.docx")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func TestDirectUploadControlPreservesSessionAndRejectsCrossSite(t *testing.T) {
	app := fiber.New()
	calls := 0
	app.Post("/api/files/uploads/:id/parts/:number", func(c fiber.Ctx) error {
		calls++
		if c.Get("Authorization") != "Bearer fixture-token" || c.Params("id") != "session" || c.Params("number") != "2" {
			t.Error("control identity not forwarded")
		}
		return c.JSON(fiber.Map{"method": "PUT", "size": 5})
	})
	if _, err := New(app, Config{TemplatesDir: "../../web/templates", TranslationsFile: "../../web/static/translations.json", AuthCookieName: "auth-session"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, crossSite := range []bool{false, true} {
		request := httptest.NewRequest("POST", "/uploads/session/parts/2", strings.NewReader(`{"sha256":"digest"}`))
		request.Header.Set("Cookie", "auth-session=fixture-token")
		request.Header.Set("Content-Type", "application/json")
		if crossSite {
			request.Header.Set("Origin", "https://attacker.example.test")
			request.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		response, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		expected := 200
		if crossSite {
			expected = 403
		}
		if response.StatusCode != expected {
			t.Fatalf("control status=%d", response.StatusCode)
		}
	}
	if calls != 1 {
		t.Fatal("cross-site control reached API")
	}
}

func TestActionOriginSupportsTLSProxyWithoutTrustingForwardedHost(t *testing.T) {
	for _, test := range []struct {
		name, origin, referer, forwarded string
		allowed                          bool
	}{
		{name: "TLS termination", origin: "https://cloud.example.test", referer: "https://cloud.example.test/dashboard", allowed: true},
		{name: "cross origin", origin: "https://attacker.example.test", allowed: false},
		{name: "forged forwarded host", origin: "https://attacker.example.test", forwarded: "attacker.example.test", allowed: false},
		{name: "HTTP downgrade", origin: "http://cloud.example.test", allowed: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := &Handler{config: Config{CookieSecure: true}}
			app := fiber.New()
			app.Post("/action", handler.sameOriginAction, func(c fiber.Ctx) error { return c.SendStatus(204) })
			request := httptest.NewRequest("POST", "http://cloud.example.test/action", nil)
			request.Header.Set("Origin", test.origin)
			request.Header.Set("Referer", test.referer)
			request.Header.Set("X-Forwarded-Host", test.forwarded)
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			expected := 403
			if test.allowed {
				expected = 204
			}
			if response.StatusCode != expected {
				t.Fatalf("status %d", response.StatusCode)
			}
		})
	}
}
