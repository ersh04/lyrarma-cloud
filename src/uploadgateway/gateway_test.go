package uploadgateway

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestGatewayValidationAndRewrite(t *testing.T) {
	endpoint := "https://s3.example.test"
	public := "https://cloud.example.test" + Prefix
	bucket := "private-quarantine"
	g, err := New(public, endpoint, bucket, true)
	if err != nil {
		t.Fatal(err)
	}
	path := "/" + bucket + "/uploads/" + strings.Repeat("a", 32) + "/object"
	query := "uploadId=a%2Bb%2Fc%3D%20z&partNumber=2&X-Amz-Signature=" + strings.Repeat("b", 64)
	got, err := g.Rewrite(endpoint + path + "?" + query)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(got)
	if u.Scheme != "https" || u.Host != "cloud.example.test" || u.Path != Prefix+strings.TrimPrefix(path, "/") || u.RawQuery != query {
		t.Fatal("gateway changed the signed path or query")
	}
	for _, target := range []string{
		"https://other.example.test" + path, endpoint + "/primary/users/a/files/" + strings.Repeat("b", 32),
		endpoint + path + "/../object", endpoint + strings.Replace(path, "uploads", "%75ploads", 1),
		endpoint + "/" + bucket + "/other/object", endpoint + path + "#fragment",
	} {
		if _, err := g.Rewrite(target); err == nil {
			t.Fatal("unsafe signed target accepted")
		}
	}
	var direct *Gateway
	if got, err := direct.Rewrite(endpoint + path); err != nil || got != endpoint+path {
		t.Fatal("direct mode changed")
	}
	if _, err := direct.NginxConfig("http"); err == nil {
		t.Fatal("disabled gateway rendered")
	}
}

func TestGatewayRejectsUnsafeSettings(t *testing.T) {
	public := "https://cloud.example.test" + Prefix
	for _, tc := range []struct {
		public, endpoint, bucket string
		pathStyle                bool
	}{
		{public, "", "quarantine", true},
		{public, "https://s3.example.test/prefix", "quarantine", true},
		{public, "https://s3.example.test?key=value", "quarantine", true},
		{public, "https://user:secret@s3.example.test", "quarantine", true},
		{public, "http://s3.example.test", "quarantine", true},
		{public, "https://s3.example.test:70000", "quarantine", true},
		{public, "https://s3.example.test", "quarantine", false},
		{public, "https://s3.example.test", "bad$bucket", true},
		{public, "https://s3.example.test", "../bucket", true},
		{"//cloud.example.test" + Prefix, "https://s3.example.test", "quarantine", true},
		{"https://cloud.example.test/api/", "https://s3.example.test", "quarantine", true},
		{public + "?x=y", "https://s3.example.test", "quarantine", true},
		{public + "#fragment", "https://s3.example.test", "quarantine", true},
		{"https://cloud.example.test/_s3-%75pload/", "https://s3.example.test", "quarantine", true},
		{"http://cloud.example.test" + Prefix, "https://s3.example.test", "quarantine", true},
		{"https://cloud.example.test/\n" + Prefix, "https://s3.example.test", "quarantine", true},
	} {
		if _, err := New(tc.public, tc.endpoint, tc.bucket, tc.pathStyle); err == nil {
			t.Fatalf("unsafe gateway settings accepted: %+v", tc)
		}
	}
	if _, err := New("http://127.0.0.1:8081"+Prefix, "http://[::1]:8082/", "quarantine", true); err != nil {
		t.Fatal(err)
	}
}

func TestNginxExamplesMatchGenerator(t *testing.T) {
	g, err := New("https://cloud.lyrarma.com"+Prefix, "https://s3.buckets.ru/", "lyrarma-cloud-quarantine", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, context := range []string{"http", "server"} {
		rendered, err := g.NginxConfig(context)
		if err != nil {
			t.Fatal(err)
		}
		example, err := os.ReadFile("../../deploy/nginx/lyrarma-upload-" + context + ".conf")
		if err != nil {
			t.Fatal(err)
		}
		if rendered != string(example) {
			t.Fatal("deployment example differs from the configuration generator")
		}
	}
	if _, err := g.NginxConfig("invalid"); err == nil {
		t.Fatal("invalid context accepted")
	}
}
