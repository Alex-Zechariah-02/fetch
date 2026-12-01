// Service command argument checks and full five-service startup and shutdown.

package services

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServiceCommandValidation(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "control.secret")
	if err := os.WriteFile(secretFile, testSecret, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "orders.key"), testKeyset["orders"], 0600); err != nil {
		t.Fatal(err)
	}
	valid := []string{"-control-secret", secretFile, "-keys", dir}
	cases := []struct {
		args   []string
		want   string
		prefix bool
	}{
		{valid, "choose a known service", false},
		{append([]string{"-service", "unknown"}, valid...), "choose a known service", false},
		{[]string{"-service", "inventory", "-control-secret", secretFile}, "inventory needs -keys, the folder of its internal call keys", false},
		{[]string{"-service", "inventory", "-control-secret", filepath.Join(dir, "missing.secret"), "-keys", dir}, "reading the control secret:", true},
	}
	t.Setenv("EAT_PORT_OFFSET", "")
	for _, c := range cases {
		err := Command(context.Background(), "", c.args, io.Discard)
		if err == nil {
			t.Fatalf("invalid command accepted: %v", c.args)
		}
		match := err.Error() == c.want
		if c.prefix {
			match = strings.HasPrefix(err.Error(), c.want)
		}
		if !match {
			t.Fatalf("%v: got %q, want %q", c.args, err, c.want)
		}
	}
	t.Setenv("EAT_PORT_OFFSET", "65535")
	err := Command(context.Background(), "", append([]string{"-service", "inventory"}, valid...), io.Discard)
	if err == nil || err.Error() != "the port offset exceeds the available port range" {
		t.Fatalf("overflowing offset: %v", err)
	}
}

func freeServiceAddress(t *testing.T) string {
	t.Helper()
	// 127.0.0.2 avoids ephemeral port collisions with parallel tests on 127.0.0.1.
	listener, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	return address
}

func TestServiceCommandLifecycle(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "control.secret")
	if err := os.WriteFile(secretFile, testSecret, 0600); err != nil {
		t.Fatal(err)
	}
	for name, key := range testKeyset {
		if err := os.WriteFile(filepath.Join(dir, name+".key"), key, 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, _, signingFile := accountService(t)
	addresses := map[string]string{}
	client := &http.Client{Timeout: 5 * time.Second}
	for _, name := range []string{"inventory", "orders", "reports", "support", "accounts"} {
		api, control := freeServiceAddress(t), freeServiceAddress(t)
		addresses[name] = api
		args := []string{"-listen", api, "-control", control, "-control-secret", secretFile}
		fixed := ""
		if name == "accounts" {
			fixed = "accounts"
			args = append(args, "-signing-settings", signingFile)
		} else {
			args = append(args, "-service", name, "-keys", dir)
		}
		if name == "orders" {
			args = append(args, "-inventory", "http://"+addresses["inventory"])
		}
		if name == "reports" {
			args = append(args, "-orders", "http://"+addresses["orders"])
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- Command(ctx, fixed, args, io.Discard) }()
		t.Cleanup(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("%s shutdown: %v", name, err)
				}
			case <-time.After(7 * time.Second):
				t.Errorf("%s did not stop", name)
			}
		})
		deadline := time.Now().Add(15 * time.Second)
		for {
			select {
			case err := <-done:
				t.Fatalf("%s exited before ready: %v", name, err)
			default:
			}
			request, _ := http.NewRequest("GET", "http://"+control+"/state", nil)
			request.Header.Set("Authorization", "Bearer "+string(testSecret))
			response, err := client.Do(request)
			if err == nil {
				response.Body.Close()
				if response.StatusCode != http.StatusOK || response.Header.Get("X-Service") != name {
					t.Fatalf("%s readiness: %d", name, response.StatusCode)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s startup: %v", name, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		paths := map[string]string{"inventory": "/inventory/categories", "orders": "/orders/wallet", "reports": "/reports/summary", "support": "/support/mine", "accounts": "/accounts/me"}
		request, _ := http.NewRequest("GET", "http://"+api+paths[name], nil)
		request.Header.Set("X-Gateway-Subject", "cust-001")
		request.Header.Set("X-Gateway-Roles", "CUSTOMER")
		if name == "reports" {
			request.Header.Set("X-Gateway-Subject", "ops-01")
			request.Header.Set("X-Gateway-Roles", "OPERATIONS")
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK || response.Header.Get("X-Service") != name {
			t.Fatalf("%s endpoint: %d", name, response.StatusCode)
		}
	}
}
