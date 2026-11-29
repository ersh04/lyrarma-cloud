package storage

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/uploadgateway"
)

// TestNginxUploadGateway uses real Nginx and verifies signatures at the S3 fixture.
func TestNginxUploadGateway(t *testing.T) {
	for _, useTLS := range []bool{false, true} {
		t.Run(fmt.Sprintf("upstreamTLS=%t", useTLS), func(t *testing.T) { testNginxUploadGateway(t, useTLS) })
	}
}

func testNginxUploadGateway(t *testing.T, useTLS bool) {
	binary := os.Getenv("LYRARMA_TEST_NGINX_BINARY")
	if binary == "" {
		t.Skip("set LYRARMA_TEST_NGINX_BINARY to run real Nginx streaming tests")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "private.quarantine"
	const accessKey, secretKey = "test-id", "test-secret"
	type expectedRequest struct {
		path, query     string
		body            []byte
		session         models.UploadSession
		firstBytes      chan struct{}
		status          int
		rejectSignature bool
	}
	expected := make(chan expectedRequest, 1)
	var calls atomic.Int32
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var want expectedRequest
		select {
		case want = <-expected:
		case <-r.Context().Done():
			return
		case <-time.After(3 * time.Second):
			t.Error("unexpected upstream request")
			w.WriteHeader(500)
			return
		}
		if r.URL.Path != want.path || r.URL.RawQuery != want.query {
			t.Error("Nginx changed the signed path or raw query")
		}
		signatureError := verifyGatewaySignature(r, accessKey, secretKey)
		if want.rejectSignature {
			if signatureError == nil {
				t.Error("S3 accepted a tampered signed request")
			}
			w.WriteHeader(403)
			return
		}
		if signatureError != nil {
			t.Error(signatureError)
			w.WriteHeader(403)
			return
		}
		for _, name := range []string{"Cookie", "Authorization", "Origin", "Referer"} {
			if r.Header.Get(name) != "" {
				t.Errorf("application header %s leaked to S3", name)
			}
		}
		if want.session.Mode == "put" && r.Header.Get("X-Amz-Meta-Upload-Session") != want.session.ID {
			t.Error("session metadata lost")
		}
		if r.ContentLength != int64(len(want.body)) {
			t.Error("signed length changed")
		}
		var body []byte
		if want.firstBytes != nil {
			body = make([]byte, 8192)
			if _, err := io.ReadFull(r.Body, body); err != nil {
				t.Error(err)
				return
			}
			close(want.firstBytes)
		}
		rest, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body = append(body, rest...)
		if !bytes.Equal(body, want.body) {
			t.Error("uploaded bytes changed")
		}
		if want.session.ChecksumSHA256 {
			digest := sha256.Sum256(body)
			if r.Header.Get("X-Amz-Checksum-Sha256") != base64.StdEncoding.EncodeToString(digest[:]) {
				t.Error("checksum header lost")
			}
		}
		w.Header().Set("ETag", `"opaque-etag"`)
		w.Header().Set("X-Amz-Request-Id", "fixture-request-id")
		w.Header().Set("Set-Cookie", "upstream=private")
		w.WriteHeader(want.status)
	}))

	var certificatePEM []byte
	if useTLS {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		certificate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
		der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		privateKey, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		certificatePEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		pair, err := tls.X509KeyPair(certificatePEM, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey}))
		if err != nil {
			t.Fatal(err)
		}
		upstream.Listener.Close()
		// A dual-stack listener lets Nginx use either localhost address returned by DNS.
		upstream.Listener, err = net.Listen("tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		upstream.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
		upstream.StartTLS()
		upstream.URL = "https://localhost:" + strconv.Itoa(upstream.Listener.Addr().(*net.TCPAddr).Port)
	} else {
		upstream.Start()
	}
	defer upstream.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	public := "http://" + address + uploadgateway.Prefix
	gateway, err := uploadgateway.New(public, upstream.URL, bucket, true)
	if err != nil {
		t.Fatal(err)
	}
	httpConfig, _ := gateway.NginxConfig("http")
	serverConfig, _ := gateway.NginxConfig("server")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	if useTLS {
		caFile := filepath.Join(dir, "ca.pem")
		if err := os.WriteFile(caFile, certificatePEM, 0600); err != nil {
			t.Fatal(err)
		}
		serverConfig = strings.ReplaceAll(serverConfig, "/etc/ssl/certs/ca-certificates.crt", caFile)
	}
	logFile := filepath.Join(dir, "upload.log")
	serverConfig = strings.ReplaceAll(serverConfig, "/var/log/nginx/lyrarma-upload-access.log", logFile)
	config := fmt.Sprintf("daemon off;\nmaster_process off;\npid %s/nginx.pid;\nerror_log %s/error.log;\nevents {}\nhttp {\naccess_log off;\n%s\nclient_body_temp_path %s/body;\nserver { listen %s; server_name localhost;\n%s\nlocation / { return 404; }\n}\n}\n", dir, dir, httpConfig, dir, address, serverConfig)
	configFile := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-p", dir + "/", "-c", configFile}
	if output, err := exec.Command(binary, append(args, "-t")...).CombinedOutput(); err != nil {
		t.Fatalf("nginx -t: %v\n%s", err, output)
	}
	var processLog bytes.Buffer
	cmd := exec.Command(binary, args...)
	cmd.Stdout, cmd.Stderr = &processLog, &processLog
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		if err := cmd.Wait(); err != nil {
			t.Errorf("Nginx exit: %v\n%s", err, processLog.String())
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Nginx did not open listener")
		}
		time.Sleep(20 * time.Millisecond)
	}
	store, err := NewS3Store(context.Background(), S3StoreConfig{Bucket: "private-files", QuarantineBucket: bucket, Region: "test-region", Endpoint: upstream.URL, AccessKeyID: accessKey, SecretAccessKey: secretKey, UsePathStyle: true, UploadGatewayURL: public})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	for _, mode := range []string{"put", "multipart"} {
		for _, checksums := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/checksum=%t", mode, checksums), func(t *testing.T) {
				body := bytes.Repeat([]byte("streaming-data-"), 8192)
				u := models.UploadSession{ID: strings.Repeat("a", 32), FileID: strings.Repeat("b", 32), OwnerID: "owner_1", Mode: mode, ExpectedSize: int64(len(body)), PartSize: 5 << 20, ContentType: "application/octet-stream", ChecksumSHA256: checksums, S3UploadID: "opaque+upload/id= value"}
				u.ObjectKey = "uploads/" + u.ID + "/object"
				number := 1
				if mode == "multipart" {
					u.ObjectKey = models.FileObjectKey(u.OwnerID, u.FileID)
					u.ExpectedSize += u.PartSize
					number = 2
				}
				digest := sha256.Sum256(body)
				signed, err := store.SignUpload(context.Background(), u, number, base64.StdEncoding.EncodeToString(digest[:]), time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				target, _ := url.Parse(signed.URL)
				if target.Host != address {
					t.Fatal("API still returned the S3 endpoint")
				}
				firstBytes := make(chan struct{})
				expected <- expectedRequest{path: "/" + bucket + "/" + u.ObjectKey, query: target.RawQuery, body: body, session: u, firstBytes: firstBytes, status: http.StatusOK}
				reader, writer := io.Pipe()
				req, err := http.NewRequest(http.MethodPut, signed.URL, reader)
				if err != nil {
					t.Fatal(err)
				}
				req.ContentLength = signed.Size
				for key, value := range signed.Headers {
					req.Header.Set(key, value)
				}
				req.Header.Set("Cookie", "auth-session=application-secret")
				req.Header.Set("Authorization", "Bearer application-secret")
				req.Header.Set("Referer", "https://cloud.example.test/dashboard")
				req.Header.Set("Origin", "https://cloud.example.test")
				writeDone := make(chan error, 1)
				go func() {
					defer writer.Close()
					if _, err := writer.Write(body[:32768]); err != nil {
						writeDone <- err
						return
					}
					select {
					case <-firstBytes:
					case <-time.After(3 * time.Second):
						_ = writer.CloseWithError(fmt.Errorf("Nginx buffered the upload before contacting S3"))
						writeDone <- fmt.Errorf("streaming stalled")
						return
					}
					_, err := writer.Write(body[32768:])
					writeDone <- err
				}()
				response, err := client.Do(req)
				if err != nil {
					t.Fatal("upload through Nginx failed")
				}
				io.Copy(io.Discard, response.Body)
				response.Body.Close()
				if err := <-writeDone; err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != 200 || response.Header.Get("ETag") != `"opaque-etag"` || response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("Set-Cookie") != "" {
					t.Fatal("gateway changed the S3 response or leaked cookies")
				}
			})
		}
	}
	for _, tc := range []struct {
		status int
		body   string
		tamper bool
	}{
		{200, "", false}, {403, "x", false}, {500, "x", false}, {403, "xx", true},
	} {
		status := tc.status
		u := models.UploadSession{ID: strings.Repeat("c", 32), Mode: "put", ExpectedSize: int64(len(tc.body)), ContentType: "text/plain", ObjectKey: "uploads/" + strings.Repeat("c", 32) + "/object"}
		if tc.tamper {
			u.ExpectedSize = 1
		}
		signed, err := store.SignUpload(context.Background(), u, 1, "", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		target, _ := url.Parse(signed.URL)
		expected <- expectedRequest{path: "/" + bucket + "/" + u.ObjectKey, query: target.RawQuery, body: []byte(tc.body), session: u, status: status, rejectSignature: tc.tamper}
		req, _ := http.NewRequest(http.MethodPut, signed.URL, strings.NewReader(tc.body))
		for key, value := range signed.Headers {
			req.Header.Set(key, value)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("S3 error response lost")
		}
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("S3 status changed: %d", resp.StatusCode)
		}
	}
	before := calls.Load()
	key := "uploads/" + strings.Repeat("a", 32) + "/object"
	fakeQuery := "?X-Amz-Signature=" + strings.Repeat("d", 64)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"OPTIONS", bucket + "/" + key + fakeQuery, 405},
		{"GET", bucket + "/" + key + fakeQuery, 405}, {"DELETE", bucket + "/" + key + fakeQuery, 405}, {"POST", bucket + "/" + key + fakeQuery, 405},
		{"PUT", "private-files/" + key + fakeQuery, 404}, {"PUT", bucket + "/other/object" + fakeQuery, 404},
		{"PUT", bucket + "/" + key, 403}, {"PUT", bucket + "/" + strings.Replace(key, "uploads", "%75ploads", 1) + fakeQuery, 404},
	} {
		req, _ := http.NewRequest(tc.method, public+tc.path, strings.NewReader("x"))
		response, err := client.Do(req)
		if err != nil {
			t.Fatal("gateway rejection request failed")
		}
		response.Body.Close()
		if response.StatusCode != tc.status {
			t.Errorf("%s request: got %d, want %d", tc.method, response.StatusCode, tc.status)
		}
	}

	req, _ := http.NewRequest(http.MethodPut, public+bucket+"/"+key+fakeQuery, io.NopCloser(strings.NewReader("x")))
	response, err := client.Do(req)
	if err != nil {
		t.Fatal("chunked rejection request failed")
	}
	response.Body.Close()
	if response.StatusCode != 411 {
		t.Fatal("gateway accepted an unsigned chunked length")
	}
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprintf(conn, "PUT %s%s/%s%s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", uploadgateway.Prefix, bucket, key, fakeQuery, address, int64(5<<30)+1)
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	oversized, err := http.ReadResponse(bufio.NewReader(conn), nil)
	conn.Close()
	if err != nil {
		t.Fatal("oversized rejection response failed")
	}
	oversized.Body.Close()
	if oversized.StatusCode != 413 {
		t.Fatal("gateway accepted an oversized part")
	}
	if calls.Load() != before {
		t.Fatal("rejected requests reached S3")
	}
	// Check connection error logging too: the standard error_log would expose the signature.
	upstream.Close()
	req, _ = http.NewRequest(http.MethodPut, public+bucket+"/"+key+fakeQuery, strings.NewReader("x"))
	response, err = client.Do(req)
	if err != nil {
		t.Fatal("unreachable upstream response lost")
	}
	response.Body.Close()
	if response.StatusCode != 502 {
		t.Fatalf("unreachable upstream returned %d", response.StatusCode)
	}

	for _, name := range []string{"upload.log", "error.log"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "upload.log" && !bytes.Contains(data, []byte("fixture-request-id")) {
			t.Fatal("safe upload logging did not record the request ID")
		}
		if bytes.Contains(data, []byte("X-Amz-")) || bytes.Contains(data, []byte("application-secret")) || bytes.Contains(data, []byte("opaque+upload")) {
			t.Fatal("signed URL or credentials leaked into Nginx logs")
		}
	}
	if err := filepath.WalkDir(filepath.Join(dir, "body"), func(path string, entry os.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return fmt.Errorf("request body was written to disk")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// verifyGatewaySignature recomputes SigV4 independently of the signing client.
func verifyGatewaySignature(r *http.Request, accessKey, secret string) error {
	q := r.URL.Query()
	actual := q.Get("X-Amz-Signature")
	q.Del("X-Amz-Signature")
	scope := strings.Split(q.Get("X-Amz-Credential"), "/")
	if len(scope) != 5 || scope[0] != accessKey {
		return fmt.Errorf("invalid credential scope")
	}
	var headers strings.Builder
	for _, name := range strings.Split(q.Get("X-Amz-SignedHeaders"), ";") {
		value := r.Header.Get(name)
		if name == "host" {
			value = r.Host
		}
		if name == "content-length" {
			value = strconv.FormatInt(r.ContentLength, 10)
		}
		headers.WriteString(name + ":" + strings.Join(strings.Fields(value), " ") + "\n")
	}
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), strings.ReplaceAll(q.Encode(), "+", "%20"), headers.String(), q.Get("X-Amz-SignedHeaders"), "UNSIGNED-PAYLOAD"}, "\n")
	digest := sha256.Sum256([]byte(canonical))
	toSign := strings.Join([]string{"AWS4-HMAC-SHA256", q.Get("X-Amz-Date"), strings.Join(scope[1:], "/"), hex.EncodeToString(digest[:])}, "\n")
	key := []byte("AWS4" + secret)
	for _, part := range scope[1:] {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(part))
		key = h.Sum(nil)
	}
	h := hmac.New(sha256.New, key)
	h.Write([]byte(toSign))
	if !hmac.Equal([]byte(actual), []byte(hex.EncodeToString(h.Sum(nil)))) {
		return fmt.Errorf("upstream rejected SigV4 after Nginx forwarding")
	}
	return nil
}
