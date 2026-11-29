package uploadgateway

import (
	"bytes"
	_ "embed"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

//go:embed nginx-http.conf
var httpConfig string

//go:embed nginx-server.conf.tmpl
var serverTemplate string

// NginxConfig renders a snippet for http {} or an existing server {}.
// Settings use the same validated snapshot as the upload URLs.
func (g *Gateway) NginxConfig(context string) (string, error) {
	if g == nil {
		return "", fmt.Errorf("UPLOAD_GATEWAY_URL must be configured before rendering Nginx config")
	}
	if context == "http" {
		return httpConfig, nil
	}
	if context != "server" {
		return "", fmt.Errorf("Nginx context must be http or server")
	}
	data := struct {
		PublicHost, BucketRegex, UpstreamHost, Upstream, TLSName string
		TLS                                                      bool
	}{g.public.Host, strings.ReplaceAll(regexp.QuoteMeta(g.bucket), `\`, `\\`), g.endpoint.Host,
		g.endpoint.Scheme + "://" + g.endpoint.Host, g.endpoint.Hostname(), g.endpoint.Scheme == "https"}
	t, err := template.New("nginx").Parse(serverTemplate)
	if err != nil {
		return "", err
	}
	var out bytes.Buffer
	err = t.Execute(&out, data)
	return out.String(), err
}
