// Package uploadgateway routes signed uploads through a streaming Nginx gateway.
package uploadgateway

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Prefix is reserved for transferring file contents outside the Go application.
const Prefix = "/_s3-upload/"

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
var dnsName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// Gateway stores validated URLs for the public gateway and its single S3 upstream.
type Gateway struct {
	public   *url.URL
	endpoint *url.URL
	bucket   string
	key      *regexp.Regexp
}

// New validates the settings. An empty public URL preserves direct S3 uploads.
func New(publicURL, endpoint, bucket string, pathStyle bool) (*Gateway, error) {
	if publicURL == "" {
		return nil, nil
	}
	public, err := parseURL(publicURL)
	if err != nil || public.Path != Prefix || public.RawPath != "" {
		return nil, fmt.Errorf("UPLOAD_GATEWAY_URL must be an absolute HTTPS URL ending in %s (HTTP is allowed on loopback only)", Prefix)
	}
	upstream, err := parseURL(endpoint)
	if err != nil || (upstream.Path != "" && upstream.Path != "/") || upstream.RawPath != "" || !pathStyle {
		return nil, fmt.Errorf("upload gateway requires a root S3_ENDPOINT URL and S3_USE_PATH_STYLE=true (HTTP is allowed on loopback only)")
	}
	if !bucketName.MatchString(bucket) || strings.Contains(bucket, "..") {
		return nil, fmt.Errorf("upload gateway requires a DNS-compatible quarantine bucket name")
	}
	return &Gateway{public: public, endpoint: upstream, bucket: bucket,
		key: regexp.MustCompile(`^/` + regexp.QuoteMeta(bucket) + `/(uploads/[a-f0-9]{32}/object|users/[A-Za-z0-9_-]{1,128}/files/[a-f0-9]{32})$`)}, nil
}

func parseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "\r\n\t $;{}\\\"'") {
		return nil, fmt.Errorf("invalid gateway URL")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if host == "" || (ip == nil && !dnsName.MatchString(host)) || strings.Contains(host, "..") {
		return nil, fmt.Errorf("invalid gateway hostname")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "localhost" || (ip != nil && ip.IsLoopback()))) {
		return nil, fmt.Errorf("HTTPS is required")
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("empty port")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("invalid port")
		}
	}
	return u, nil
}

// Rewrite preserves the signed path and raw query without re-encoding them.
func (g *Gateway) Rewrite(signedURL string) (string, error) {
	if g == nil {
		return signedURL, nil
	}
	u, err := url.Parse(signedURL)
	if err != nil || u.Scheme != g.endpoint.Scheme || u.Host != g.endpoint.Host || u.User != nil || u.Fragment != "" || u.RawPath != "" || !g.key.MatchString(u.Path) {
		return "", fmt.Errorf("signed upload target does not match the configured gateway")
	}
	u.Scheme, u.Host = g.public.Scheme, g.public.Host
	u.Path = Prefix + strings.TrimPrefix(u.Path, "/")
	return u.String(), nil
}
