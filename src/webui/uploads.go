package webui

import (
	"bytes"
	"io"
	"net/url"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// directUpload proxies only small control messages; file bytes go from browser to S3.
func (h *Handler) directUpload(c fiber.Ctx) error {
	if !h.validActionOrigin(c) {
		return c.SendStatus(403)
	}
	if c.Request().Header.ContentLength() > 16<<10 {
		return c.SendStatus(413)
	}
	target := "/api/files/uploads"
	if id := c.Params("id"); id != "" {
		target += "/" + url.PathEscape(id)
	}
	route := c.Route().Path
	switch {
	case strings.HasSuffix(route, "/parts/:number"):
		target += "/parts/" + url.PathEscape(c.Params("number"))
	case strings.HasSuffix(route, "/parts"):
		target += "/parts"
	case strings.HasSuffix(route, "/complete"):
		target += "/complete"
	}
	var body io.Reader
	if c.Method() == "POST" {
		reader := c.Request().BodyStream()
		if reader == nil {
			reader = bytes.NewReader(c.Body())
		}
		data, err := io.ReadAll(io.LimitReader(reader, (16<<10)+1))
		if err != nil || len(data) > 16<<10 {
			return c.SendStatus(413)
		}
		body = bytes.NewReader(data)
	}
	response, err := h.callAPI(c, c.Method(), target, body, "application/json", h.token(c))
	c.Set("Cache-Control", "no-store")
	if err != nil {
		return c.Status(503).JSON(fiber.Map{"error": "connect"})
	}
	return c.Status(response.status).Type("json").Send(response.body)
}

// sameOriginAction protects compatibility routes that still mutate state through GET.
func (h *Handler) sameOriginAction(c fiber.Ctx) error {
	if !h.validActionOrigin(c) {
		return c.SendStatus(403)
	}
	return c.Next()
}

func (h *Handler) validActionOrigin(c fiber.Ctx) bool {
	// Secure cookies define the public HTTPS scheme even when TLS terminates at a proxy.
	// Use the actual Host header, never an untrusted forwarded hostname.
	scheme := c.Scheme()
	if h.config.CookieSecure {
		scheme = "https"
	}
	expected := scheme + "://" + string(c.Request().Header.Host())
	if origin := c.Get("Origin"); origin != "" && origin != expected {
		return false
	}
	if c.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	if referer := c.Get("Referer"); referer != "" {
		source, err := url.Parse(referer)
		if err != nil || source.Scheme+"://"+source.Host != expected {
			return false
		}
	}
	return true
}
