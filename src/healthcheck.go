package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// checkServerHealth checks server readiness without using an external HTTP proxy.
func checkServerHealth(address string, expectedPID int) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("invalid server address: %w", err)
	}
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	} else if host == "::" {
		host = "::1"
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:       time.Second,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Get("http://" + net.JoinHostPort(host, port) + "/health")
	if err != nil {
		return fmt.Errorf("server is not ready: %w", err)
	}
	defer response.Body.Close()
	if expectedPID > 0 && response.Header.Get("X-Lyrarma-PID") != strconv.Itoa(expectedPID) {
		return fmt.Errorf("health endpoint belongs to another process")
	}
	var health struct {
		Status string `json:"status"`
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("health endpoint returned HTTP %d", response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1024)).Decode(&health); err != nil {
		return fmt.Errorf("invalid health response: %w", err)
	}
	if health.Status != "ok" {
		return fmt.Errorf("health endpoint did not report readiness")
	}
	return nil
}
