/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package httpexec

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
)

func TestDoStatusCodesAreObservationsNotErrors(t *testing.T) {
	for _, code := range []int{200, 404, 500} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(code)
				_, _ = w.Write([]byte("body"))
			}))
			defer srv.Close()

			client, err := NewClient(protocol.Request{TimeoutMs: 5000})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			res := Do(context.Background(), client, protocol.Request{URL: srv.URL, TimeoutMs: 5000})

			if res.Error != nil {
				t.Fatalf("HTTP %d classified as error: %+v", code, res.Error)
			}
			if res.Response == nil || res.Response.Status != code {
				t.Fatalf("status = %+v, want %d", res.Response, code)
			}
			if res.Response.Body != "body" {
				t.Fatalf("body = %q, want %q", res.Response.Body, "body")
			}
		})
	}
}

func TestConnectToOverridesDialButNotHostOrSNI(t *testing.T) {
	// The URL points at a name that does not resolve. connectTo points at the
	// real server. The request must reach the server, and the server must see
	// the original Host and the SNI derived from the original URL.
	const fakeHost = "does-not-exist.invalid"

	var gotHost, gotServerName string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		if r.TLS != nil {
			gotServerName = r.TLS.ServerName
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	if err != nil {
		t.Fatalf("split httptest url: %v", err)
	}
	port := mustAtoi(t, portStr)

	client, err := NewClient(protocol.Request{
		ConnectToHost:      "127.0.0.1",
		ConnectToPort:      port,
		InsecureSkipVerify: true,
		TimeoutMs:          5000,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	res := Do(context.Background(), client, protocol.Request{
		URL:                "https://" + net.JoinHostPort(fakeHost, portStr) + "/probe",
		ConnectToHost:      "127.0.0.1",
		ConnectToPort:      port,
		InsecureSkipVerify: true,
		TimeoutMs:          5000,
	})
	if res.Error != nil {
		t.Fatalf("request through connectTo failed: %+v", res.Error)
	}
	if res.Response == nil || res.Response.Status != http.StatusOK {
		t.Fatalf("unexpected response: %+v", res.Response)
	}
	if gotHost != net.JoinHostPort(fakeHost, portStr) {
		t.Fatalf("server saw Host %q, want %q", gotHost, net.JoinHostPort(fakeHost, portStr))
	}
	if gotServerName != fakeHost {
		t.Fatalf("server saw SNI %q, want %q", gotServerName, fakeHost)
	}
}

func TestRedirectHandling(t *testing.T) {
	t.Run("disabled returns the redirect itself", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/from" {
				http.Redirect(w, r, "/to", http.StatusFound)
				return
			}
			_, _ = w.Write([]byte("final"))
		}))
		defer srv.Close()

		req := protocol.Request{URL: srv.URL + "/from", TimeoutMs: 5000}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error != nil {
			t.Fatalf("unexpected error: %+v", res.Error)
		}
		if res.Response.Status != http.StatusFound {
			t.Fatalf("status = %d, want %d", res.Response.Status, http.StatusFound)
		}
	})

	t.Run("follows up to the limit and then reports tooManyRedirects", func(t *testing.T) {
		var hits int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			http.Redirect(w, r, fmt.Sprintf("/hop%d", hits), http.StatusFound)
		}))
		defer srv.Close()

		req := protocol.Request{URL: srv.URL + "/start", FollowRedirects: true, TimeoutMs: 5000}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error == nil {
			t.Fatalf("expected an error after the redirect limit")
		}
		// A redirect loop is picked up by the client, not by the executor, so
		// the kind may be either the redirect limit or a transport error that
		// carries the same message. The message is what proves the limit.
		if !strings.Contains(res.Error.Message, "redirect") {
			t.Fatalf("error message %q does not mention redirects", res.Error.Message)
		}
		if hits > limits.RedirectLimit+1 {
			t.Fatalf("server saw %d redirects, want at most %d", hits, limits.RedirectLimit+1)
		}
	})

	t.Run("cross-origin redirect drops user headers", func(t *testing.T) {
		var got http.Header
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			_, _ = w.Write([]byte("final"))
		}))
		defer target.Close()

		source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/landing", http.StatusFound)
		}))
		defer source.Close()

		req := protocol.Request{
			URL:             source.URL + "/start",
			Headers:         map[string][]string{"X-Secret-Route": {"v1"}, "Accept": {"application/json"}},
			FollowRedirects: true,
			TimeoutMs:       5000,
		}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error != nil {
			t.Fatalf("unexpected error: %+v", res.Error)
		}
		if got.Get("X-Secret-Route") != "" {
			t.Fatalf("user header leaked across origins: %q", got.Get("X-Secret-Route"))
		}
		if got.Get("Accept") != "application/json" {
			t.Fatalf("safe header was dropped: %q", got.Get("Accept"))
		}
	})
}

func TestResponseSizeCap(t *testing.T) {
	big := strings.Repeat("a", limits.MaxResponseBodyBytes+1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(big))
	}))
	defer srv.Close()

	req := protocol.Request{URL: srv.URL, TimeoutMs: 10000}
	client, err := NewClient(req)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	res := Do(context.Background(), client, req)

	if res.Error == nil || res.Error.Kind != protocol.ErrKindResponseTooLarge {
		t.Fatalf("error = %+v, want kind %q", res.Error, protocol.ErrKindResponseTooLarge)
	}
	if res.Response != nil && res.Response.Body != "" {
		t.Fatalf("oversized body was retained (%d bytes)", len(res.Response.Body))
	}
}

func TestJSONParsing(t *testing.T) {
	t.Run("valid json is parsed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"backend":"v1","n":2}`))
		}))
		defer srv.Close()

		req := protocol.Request{URL: srv.URL, ParseJSON: true, TimeoutMs: 5000}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error != nil {
			t.Fatalf("unexpected error: %+v", res.Error)
		}
		var parsed map[string]any
		if err := json.Unmarshal(res.Response.JSON, &parsed); err != nil {
			t.Fatalf("response.JSON is not usable: %v", err)
		}
		if parsed["backend"] != "v1" {
			t.Fatalf("parsed backend = %v", parsed["backend"])
		}
	})

	t.Run("invalid json is explicit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`not json`))
		}))
		defer srv.Close()

		req := protocol.Request{URL: srv.URL, ParseJSON: true, TimeoutMs: 5000}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error == nil || res.Error.Kind != protocol.ErrKindInvalidJSON {
			t.Fatalf("error = %+v, want kind %q", res.Error, protocol.ErrKindInvalidJSON)
		}
		if res.Response == nil || res.Response.Status != http.StatusOK {
			t.Fatalf("the response itself must still be reported: %+v", res.Response)
		}
	})
}

func TestErrorKinds(t *testing.T) {
	t.Run("dns", func(t *testing.T) {
		// Port 0 with a name that cannot resolve: the failure is DNS.
		req := protocol.Request{URL: "http://nettest-does-not-resolve.invalid:80/", TimeoutMs: 5000}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error == nil || res.Error.Kind != protocol.ErrKindDNS {
			t.Fatalf("error = %+v, want kind %q", res.Error, protocol.ErrKindDNS)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			<-release
			_, _ = w.Write([]byte("late"))
		}))
		defer func() { close(release); srv.Close() }()

		req := protocol.Request{URL: srv.URL, TimeoutMs: 50}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error == nil || res.Error.Kind != protocol.ErrKindTimeout {
			t.Fatalf("error = %+v, want kind %q", res.Error, protocol.ErrKindTimeout)
		}
	})

	t.Run("connect", func(t *testing.T) {
		// A closed port on loopback fails to connect rather than to resolve.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()

		req := protocol.Request{URL: "http://" + addr + "/", TimeoutMs: 2000}
		client, err := NewClient(req)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		res := Do(context.Background(), client, req)
		if res.Error == nil || res.Error.Kind != protocol.ErrKindConnect {
			t.Fatalf("error = %+v, want kind %q", res.Error, protocol.ErrKindConnect)
		}
	})
}

func TestEnvironmentProxyIsIgnored(t *testing.T) {
	// A proxy in the environment must not be able to divert the request: the
	// design requires the dial target to be exactly what the test asked for.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("direct"))
	}))
	defer srv.Close()

	req := protocol.Request{URL: srv.URL, TimeoutMs: 5000}
	client, err := NewClient(req)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	res := Do(context.Background(), client, req)
	if res.Error != nil {
		t.Fatalf("request was diverted by the environment proxy: %+v", res.Error)
	}
	if res.Response.Body != "direct" {
		t.Fatalf("body = %q, want %q", res.Response.Body, "direct")
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return n
}

var _ = url.URL{}
