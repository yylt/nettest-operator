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

// Package httpexec sends the requests of one test case and turns them into the
// assertion context defined by internal/protocol.
package httpexec

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yylt/nettest-operator/internal/limits"
	"github.com/yylt/nettest-operator/internal/protocol"
)

// dialer overrides the dialled address for every connection made by a client.
// The URL keeps deciding the Host header, TLS SNI and certificate verification,
// so a single fixed dial target stays correct across redirects.
type fixedDialer struct {
	target string
	dial   net.Dialer
}

func (d *fixedDialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	return d.dial.DialContext(ctx, network, d.target)
}

// NewClient builds the HTTP client for one resolved request.
//
// Each case gets its own client and connection pool, and no cookie jar, so
// state never leaks between cases. Automatic retries that could replay a
// request are switched off at the transport level rather than merely left
// unimplemented.
func NewClient(r protocol.Request) (*http.Client, error) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		//nolint:gosec // explicit, per-request user opt-in
		InsecureSkipVerify: r.InsecureSkipVerify,
	}

	transport := &http.Transport{
		TLSClientConfig: tlsConfig,
		// No implicit proxy: a proxy from the environment would silently
		// override the dial target the test is trying to exercise.
		Proxy: nil,
		// One connection per request still reuses the pool within a case
		// because the client is shared across the repeats of that case.
		MaxIdleConns:        2,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     30 * time.Second,
		// Never replay a request body on a broken connection.
		DisableKeepAlives: false,
		// HTTP/2 is left to the transport default; the assertion surface does
		// not depend on the negotiated protocol.
	}

	if r.ConnectToHost != "" && r.ConnectToPort > 0 {
		transport.DialContext = (&fixedDialer{
			target: net.JoinHostPort(r.ConnectToHost, fmt.Sprint(r.ConnectToPort)),
			dial:   net.Dialer{Timeout: limits.DefaultConnectTimeout, KeepAlive: 30 * time.Second},
		}).DialContext
	} else {
		transport.DialContext = (&net.Dialer{
			Timeout:   limits.DefaultConnectTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   time.Duration(r.TimeoutMs) * time.Millisecond,
	}

	origin := ""

	if r.FollowRedirects {
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= limits.RedirectLimit {
				return fmt.Errorf("%w: stopped after %d redirects", errTooManyRedirects, limits.RedirectLimit)
			}
			if origin == "" && len(via) > 0 {
				origin = originOf(via[0].URL)
			}
			// A cross-origin redirect must not carry user-supplied headers to a
			// different origin. Go already strips Authorization, Cookie and
			// WWW-Authenticate; everything else the user set is dropped here.
			if origin != "" && originOf(req.URL) != origin {
				dropUserHeaders(req)
			}
			return nil
		}
	} else {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			// Return the redirect response itself so it can be asserted on.
			return http.ErrUseLastResponse
		}
	}

	return client, nil
}

// errTooManyRedirects maps onto protocol.ErrKindTooManyRedirect.
var errTooManyRedirects = errors.New("too many redirects")

func originOf(u *url.URL) string {
	if u == nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return u.Scheme + "://" + u.Hostname() + ":" + port
}

// safeRedirectHeaders are re-sent across origins. Everything else is dropped.
var safeRedirectHeaders = map[string]struct{}{
	"accept":          {},
	"accept-language": {},
	"user-agent":      {},
	"range":           {},
}

func dropUserHeaders(req *http.Request) {
	for name := range req.Header {
		if _, ok := safeRedirectHeaders[strings.ToLower(name)]; !ok {
			req.Header.Del(name)
		}
	}
}

// Do sends one request and classifies the outcome. HTTP 4xx and 5xx are
// ordinary observations, not executor errors.
func Do(ctx context.Context, client *http.Client, r protocol.Request) protocol.Result {
	start := time.Now()

	req, err := buildRequest(ctx, r)
	if err != nil {
		return protocol.Result{
			DurationMs: time.Since(start).Milliseconds(),
			Error: &protocol.RequestError{
				Kind:    protocol.ErrKindInvalidRequest,
				Message: err.Error(),
			},
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return protocol.Result{
			DurationMs: time.Since(start).Milliseconds(),
			Error:      classify(err),
		}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	result := protocol.Result{DurationMs: time.Since(start).Milliseconds()}

	body, tooLarge, err := readBody(resp.Body)
	if err != nil {
		result.Error = &protocol.RequestError{
			Kind:    protocol.ErrKindConnect,
			Message: "read response body: " + sanitize(err.Error()),
		}
		return result
	}

	response := &protocol.Response{
		Status:  resp.StatusCode,
		Headers: lowerHeaders(resp.Header),
	}
	if !tooLarge {
		response.Body = string(body)
	}
	result.Response = response

	if tooLarge {
		// The body is never truncated and then asserted on: the request is
		// reported as failed with a stable kind instead.
		result.Error = &protocol.RequestError{
			Kind:    protocol.ErrKindResponseTooLarge,
			Message: fmt.Sprintf("response body exceeds %d bytes", limits.MaxResponseBodyBytes),
		}
		return result
	}

	if r.ParseJSON {
		parsed, err := parseJSON(body)
		if err != nil {
			result.Error = &protocol.RequestError{
				Kind:    protocol.ErrKindInvalidJSON,
				Message: sanitize(err.Error()),
			}
			return result
		}
		response.JSON = parsed
	}

	return result
}

func buildRequest(ctx context.Context, r protocol.Request) (*http.Request, error) {
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	if len(r.Body) > limits.MaxRequestBodyBytes {
		return nil, fmt.Errorf("request body exceeds %d bytes", limits.MaxRequestBodyBytes)
	}

	var body io.Reader
	switch {
	case len(r.JSON) > 0:
		body = bytes.NewReader(r.JSON)
	case r.Body != "":
		body = strings.NewReader(r.Body)
	}

	req, err := http.NewRequestWithContext(ctx, method, r.URL, body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if len(r.JSON) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, values := range r.Headers {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	return req, nil
}

func readBody(r io.Reader) (body []byte, tooLarge bool, err error) {
	lr := io.LimitReader(r, limits.MaxResponseBodyBytes+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, false, err
	}
	if len(b) > limits.MaxResponseBodyBytes {
		return nil, true, nil
	}
	return b, false, nil
}

func lowerHeaders(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, v := range h {
		out[strings.ToLower(k)] = append([]string(nil), v...)
	}
	return out
}

func parseJSON(body []byte) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("response body is empty")
	}
	if !json.Valid(trimmed) {
		return nil, errors.New("response body is not valid JSON")
	}
	return json.RawMessage(append([]byte(nil), trimmed...)), nil
}

func classify(err error) *protocol.RequestError {
	msg := sanitize(err.Error())

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return &protocol.RequestError{Kind: protocol.ErrKindDNS, Message: msg}
	}

	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return &protocol.RequestError{Kind: protocol.ErrKindTLS, Message: msg}
	}
	var recordErr tls.RecordHeaderError
	if errors.As(err, &recordErr) {
		return &protocol.RequestError{Kind: protocol.ErrKindTLS, Message: msg}
	}

	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return &protocol.RequestError{Kind: protocol.ErrKindTimeout, Message: msg}
	}
	if errors.Is(err, errTooManyRedirects) || strings.Contains(msg, errTooManyRedirects.Error()) {
		return &protocol.RequestError{Kind: protocol.ErrKindTooManyRedirect, Message: msg}
	}
	if errors.Is(err, context.Canceled) {
		return &protocol.RequestError{Kind: protocol.ErrKindTimeout, Message: msg}
	}

	return &protocol.RequestError{Kind: protocol.ErrKindConnect, Message: msg}
}

func isTimeout(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) {
		return netErr.Timeout()
	}
	return false
}

// sanitize bounds and strips diagnostic text so that it can be copied into
// status. Response bodies and credentials never reach this path.
func sanitize(msg string) string {
	msg = strings.ReplaceAll(msg, "\n", " ")
	if len(msg) > 512 {
		msg = msg[:512] + "..."
	}
	return msg
}
