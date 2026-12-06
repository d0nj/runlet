package github

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func generateTestRSAKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return key
}

func encodePKCS1PEM(key *rsa.PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
}

func encodePKCS8PEM(t *testing.T, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal PKCS8 key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	})
}

func TestParsePrivateKey(t *testing.T) {
	rsa2048 := generateTestRSAKey(t, 2048)

	t.Run("pkcs1", func(t *testing.T) {
		got, err := ParsePrivateKey(encodePKCS1PEM(rsa2048))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.N.Cmp(rsa2048.N) != 0 {
			t.Fatal("parsed key modulus mismatch")
		}
	})

	t.Run("pkcs8", func(t *testing.T) {
		got, err := ParsePrivateKey(encodePKCS8PEM(t, rsa2048))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.N.Cmp(rsa2048.N) != 0 {
			t.Fatal("parsed key modulus mismatch")
		}
	})

	t.Run("invalid pem", func(t *testing.T) {
		if _, err := ParsePrivateKey([]byte("not a pem")); err == nil {
			t.Fatal("expected error for invalid PEM")
		}
	})

	t.Run("ecdsa key rejected", func(t *testing.T) {
		ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate EC key: %v", err)
		}
		if _, err := ParsePrivateKey(encodePKCS8PEM(t, ecKey)); err == nil {
			t.Fatal("expected error for non-RSA key")
		}
	})

	t.Run("1024-bit rsa key rejected", func(t *testing.T) {
		smallKey := generateTestRSAKey(t, 1024)
		if _, err := ParsePrivateKey(encodePKCS1PEM(smallKey)); err == nil {
			t.Fatal("expected error for 1024-bit RSA key")
		}
	})
}

func TestSignAppJWT(t *testing.T) {
	key := generateTestRSAKey(t, 2048)
	now := time.Unix(1700000000, 0).UTC()

	token, err := SignAppJWT(98765, key, now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("got %d JWT segments, want 3", len(parts))
	}

	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}
	if header.Alg != "RS256" || header.Typ != "JWT" {
		t.Fatalf("unexpected header: %+v", header)
	}

	claimsJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	var claims struct {
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
		Issuer    string `json:"iss"`
	}
	if err := json.Unmarshal(claimsJSON, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if claims.Issuer != "98765" {
		t.Fatalf("got iss %q, want 98765", claims.Issuer)
	}
	if claims.IssuedAt != now.Add(-60*time.Second).Unix() {
		t.Fatalf("got iat %d, want %d", claims.IssuedAt, now.Add(-60*time.Second).Unix())
	}
	if claims.ExpiresAt != now.Add(8*time.Minute).Unix() {
		t.Fatalf("got exp %d, want %d", claims.ExpiresAt, now.Add(8*time.Minute).Unix())
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sigBytes); err != nil {
		t.Fatalf("signature verification failed: %v", err)
	}

	if _, err := SignAppJWT(0, key, now); err == nil {
		t.Fatal("expected error for zero appID")
	}
	if _, err := SignAppJWT(1, nil, now); err == nil {
		t.Fatal("expected error for nil key")
	}
}

func TestNewClientValidation(t *testing.T) {
	key := generateTestRSAKey(t, 2048)
	cases := []struct {
		name    string
		baseURL string
		appID   int64
		key     *rsa.PrivateKey
		scope   string
	}{
		{"empty base url", " ", 1, key, "repo"},
		{"zero app id", "https://api.github.com", 0, key, "repo"},
		{"nil key", "https://api.github.com", 1, nil, "repo"},
		{"invalid scope", "https://api.github.com", 1, key, "enterprise"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewClient(tc.baseURL, tc.appID, tc.key, tc.scope, nil); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}

func TestCreateInstallationToken(t *testing.T) {
	key := generateTestRSAKey(t, 2048)

	t.Run("repo scope", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/app/installations/77/access_tokens" {
				t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("Accept") != "application/vnd.github+json" {
				t.Fatalf("missing Accept header: %q", r.Header.Get("Accept"))
			}
			if r.Header.Get("X-GitHub-Api-Version") != apiVersion {
				t.Fatalf("unexpected API version header: %q", r.Header.Get("X-GitHub-Api-Version"))
			}
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "Bearer ") || len(strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")) != 3 {
				t.Fatalf("unexpected Authorization header: %q", auth)
			}

			var payload struct {
				Repositories []string `json:"repositories"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if len(payload.Repositories) != 1 || payload.Repositories[0] != "runlet" {
				t.Fatalf("unexpected repositories filter: %v", payload.Repositories)
			}

			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_repo_token"}`))
		}))
		defer srv.Close()

		client, err := NewClient(srv.URL+"/", 42, key, "repo", srv.Client())
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		tok, err := client.CreateInstallationToken(context.Background(), 77, "runlet")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if tok != "ghs_repo_token" {
			t.Fatalf("got token %q", tok)
		}
	})

	t.Run("org scope omits repository filter", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if len(raw) != 0 {
				t.Fatalf("expected empty body for org scope, got %q", string(raw))
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_org_token"}`))
		}))
		defer srv.Close()

		client, err := NewClient(srv.URL, 42, key, "org", srv.Client())
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		tok, err := client.CreateInstallationToken(context.Background(), 88, "runlet")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if tok != "ghs_org_token" {
			t.Fatalf("got token %q", tok)
		}
	})

	t.Run("empty token rejected and 401 non-retryable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/app/installations/1/access_tokens" {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"token":""}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
		}))
		defer srv.Close()

		client, err := NewClient(srv.URL, 42, key, "repo", srv.Client())
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		if _, err := client.CreateInstallationToken(context.Background(), 1, "runlet"); err == nil {
			t.Fatal("expected error for empty token")
		}

		_, err = client.CreateInstallationToken(context.Background(), 2, "runlet")
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("expected *APIError, got %v", err)
		}
		if apiErr.StatusCode != http.StatusUnauthorized || apiErr.IsRetryable() || apiErr.IsNotFound() {
			t.Fatalf("unexpected APIError flags: %+v", apiErr)
		}
	})
}

func TestGetWorkflowJob(t *testing.T) {
	key := generateTestRSAKey(t, 2048)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/d0nj/runlet/actions/jobs/10":
			if r.Header.Get("Authorization") != "Bearer tok-1" {
				t.Fatalf("unexpected auth header: %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"id":10,"status":"queued","conclusion":""}`))
		case "/repos/d0nj/runlet/actions/jobs/404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case "/repos/d0nj/runlet/actions/jobs/429":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"rate limit"}`))
		case "/repos/d0nj/runlet/actions/jobs/502":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("upstream error"))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client, err := NewClient(srv.URL, 42, key, "repo", srv.Client())
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	status, err := client.GetWorkflowJob(context.Background(), "tok-1", "d0nj", "runlet", 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status.ID != 10 || status.Status != "queued" {
		t.Fatalf("unexpected job status: %+v", status)
	}

	_, err = client.GetWorkflowJob(context.Background(), "tok-1", "d0nj", "runlet", 404)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !apiErr.IsNotFound() || apiErr.IsRetryable() {
		t.Fatalf("expected non-retryable 404 APIError, got %v", err)
	}

	for _, jobID := range []int64{429, 502} {
		_, err = client.GetWorkflowJob(context.Background(), "tok-1", "d0nj", "runlet", jobID)
		if !errors.As(err, &apiErr) || !apiErr.IsRetryable() {
			t.Fatalf("expected retryable APIError for job %d, got %v", jobID, err)
		}
	}
}

func TestGenerateJITConfig(t *testing.T) {
	key := generateTestRSAKey(t, 2048)

	t.Run("repo scope with default work folder", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/repos/d0nj/runlet/actions/runners/generate-jitconfig" {
				t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
			}
			var body struct {
				Name          string   `json:"name"`
				RunnerGroupID int64    `json:"runner_group_id"`
				Labels        []string `json:"labels"`
				WorkFolder    string   `json:"work_folder"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body.WorkFolder != "_work" {
				t.Fatalf("got work_folder %q, want _work", body.WorkFolder)
			}
			if body.Name != "runlet-1" || body.RunnerGroupID != 1 {
				t.Fatalf("unexpected body: %+v", body)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"runner":{"id":555,"name":"runlet-1"},"encoded_jit_config":"encoded-blob"}`))
		}))
		defer srv.Close()

		client, err := NewClient(srv.URL, 42, key, "repo", srv.Client())
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		jit, err := client.GenerateJITConfig(context.Background(), "tok", JITConfigRequest{
			Owner:         "d0nj",
			Repo:          "runlet",
			RunnerName:    "runlet-1",
			RunnerGroupID: 1,
			Labels:        []string{"self-hosted", "runlet-arm64"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if jit.RunnerID != 555 || jit.RunnerName != "runlet-1" || jit.EncodedConfig != "encoded-blob" {
			t.Fatalf("unexpected JITConfig: %+v", jit)
		}
	})

	t.Run("org scope with custom work folder", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/orgs/my-org/actions/runners/generate-jitconfig" {
				t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
			}
			var body struct {
				WorkFolder string `json:"work_folder"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body.WorkFolder != "_custom" {
				t.Fatalf("got work_folder %q, want _custom", body.WorkFolder)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"runner":{"id":666,"name":"runlet-2"},"encoded_jit_config":"org-blob"}`))
		}))
		defer srv.Close()

		client, err := NewClient(srv.URL, 42, key, "org", srv.Client())
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		jit, err := client.GenerateJITConfig(context.Background(), "tok", JITConfigRequest{
			Owner:         "my-org",
			RunnerName:    "runlet-2",
			RunnerGroupID: 2,
			Labels:        []string{"runlet-arm64"},
			WorkFolder:    "_custom",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if jit.RunnerID != 666 || jit.EncodedConfig != "org-blob" {
			t.Fatalf("unexpected JITConfig: %+v", jit)
		}
	})

	t.Run("incomplete response and 422", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/d0nj/missing-blob/actions/runners/generate-jitconfig" {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"runner":{"id":10,"name":"r"},"encoded_jit_config":""}`))
				return
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Runner group not found"}`))
		}))
		defer srv.Close()

		client, err := NewClient(srv.URL, 42, key, "repo", srv.Client())
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		if _, err := client.GenerateJITConfig(context.Background(), "tok", JITConfigRequest{
			Owner:         "d0nj",
			Repo:          "missing-blob",
			RunnerName:    "r",
			RunnerGroupID: 1,
			Labels:        []string{"runlet-arm64"},
		}); err == nil {
			t.Fatal("expected error for missing encoded_jit_config")
		}

		_, err = client.GenerateJITConfig(context.Background(), "tok", JITConfigRequest{
			Owner:         "d0nj",
			Repo:          "runlet",
			RunnerName:    "r",
			RunnerGroupID: 99,
			Labels:        []string{"runlet-arm64"},
		})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 APIError, got %v", err)
		}
	})
}

func TestDeleteRunner(t *testing.T) {
	key := generateTestRSAKey(t, 2048)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Fatalf("unexpected method: %s", r.Method)
		}
		switch r.URL.Path {
		case "/repos/d0nj/runlet/actions/runners/101":
			w.WriteHeader(http.StatusNoContent)
		case "/repos/d0nj/runlet/actions/runners/404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case "/orgs/my-org/actions/runners/202":
			w.WriteHeader(http.StatusNoContent)
		case "/orgs/my-org/actions/runners/500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"Internal error"}`))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	repoClient, err := NewClient(srv.URL, 42, key, "repo", srv.Client())
	if err != nil {
		t.Fatalf("new repo client: %v", err)
	}
	if err := repoClient.DeleteRunner(context.Background(), "tok", "d0nj", "runlet", 101); err != nil {
		t.Fatalf("unexpected error on 204: %v", err)
	}
	if err := repoClient.DeleteRunner(context.Background(), "tok", "d0nj", "runlet", 404); err != nil {
		t.Fatalf("expected 404 to be idempotent nil, got: %v", err)
	}

	orgClient, err := NewClient(srv.URL, 42, key, "org", srv.Client())
	if err != nil {
		t.Fatalf("new org client: %v", err)
	}
	if err := orgClient.DeleteRunner(context.Background(), "tok", "my-org", "", 202); err != nil {
		t.Fatalf("unexpected error on org 204: %v", err)
	}
	err = orgClient.DeleteRunner(context.Background(), "tok", "my-org", "", 500)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !apiErr.IsRetryable() || apiErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected retryable 500 APIError, got %v", err)
	}
}
