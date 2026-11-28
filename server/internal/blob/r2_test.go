package blob

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/config"
)

func TestNewR2Validation(t *testing.T) {
	valid := R2Config{
		AccountID:       "acct123",
		AccessKeyID:     "key123",
		SecretAccessKey: "secret123",
		Bucket:          "canvas-assets",
	}

	cases := []struct {
		name    string
		mutate  func(*R2Config)
		wantErr string
	}{
		{
			name:    "missing account id and endpoint",
			mutate:  func(c *R2Config) { c.AccountID = "" },
			wantErr: "R2_ACCOUNT_ID",
		},
		{
			name:    "missing access key",
			mutate:  func(c *R2Config) { c.AccessKeyID = "" },
			wantErr: "R2_ACCESS_KEY_ID",
		},
		{
			name:    "missing secret key",
			mutate:  func(c *R2Config) { c.SecretAccessKey = "" },
			wantErr: "R2_SECRET_ACCESS_KEY",
		},
		{
			name:    "missing bucket",
			mutate:  func(c *R2Config) { c.Bucket = "" },
			wantErr: "R2_BUCKET",
		},
		{
			name:    "bucket with slash",
			mutate:  func(c *R2Config) { c.Bucket = "a/b" },
			wantErr: "invalid bucket",
		},
		{
			name:    "invalid endpoint",
			mutate:  func(c *R2Config) { c.Endpoint = "ftp://example.com" },
			wantErr: "invalid endpoint",
		},
		{
			name:    "invalid public base url",
			mutate:  func(c *R2Config) { c.PublicBaseURL = "not-a-url" },
			wantErr: "invalid R2_PUBLIC_BASE_URL",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			_, err := NewR2(cfg)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}

	r, err := NewR2(valid)
	if err != nil {
		t.Fatalf("NewR2(valid) error = %v", err)
	}
	if r.endpoint != "https://acct123.r2.cloudflarestorage.com" {
		t.Errorf("endpoint = %q", r.endpoint)
	}
	if r.region != "auto" {
		t.Errorf("region = %q, want auto", r.region)
	}
}

func TestFactoryR2(t *testing.T) {
	cfg := config.Config{
		StorageDriver:     "r2",
		R2AccountID:       "acct123",
		R2AccessKeyID:     "key123",
		R2SecretAccessKey: "secret123",
		R2Bucket:          "canvas-assets",
		R2PublicBaseURL:   "https://assets.example.com/",
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatalf("New(r2) error = %v", err)
	}
	if _, ok := s.(*R2); !ok {
		t.Fatalf("New(r2) returned %T, want *R2", s)
	}

	cfg.R2Bucket = ""
	if _, err := New(cfg); err == nil {
		t.Fatal("expected error for incomplete r2 config")
	}
}

func TestSigV4SigningKeyVector(t *testing.T) {
	// Official AWS SigV4 test vector (service=iam, region=us-east-1, date=20150830).
	got := hex.EncodeToString(sigV4SigningKey("wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "20150830", "us-east-1", "iam"))
	want := "c4afb1cc5771d871763a393e44b703571b55cc28424d1a5e86da6ed3c154a4b9"
	if got != want {
		t.Fatalf("signing key = %s, want %s", got, want)
	}
}

type fakeR2 struct {
	t           *testing.T
	accessKey   string
	secretKey   string
	region      string
	bucket      string
	mu          sync.Mutex
	objects     map[string]fakeR2Object
	forceStatus int
	forceBody   string
}

type fakeR2Object struct {
	data        []byte
	contentType string
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newFakeR2(t *testing.T, accessKey, secretKey, bucket string) (*fakeR2, *http.Client) {
	t.Helper()
	f := &fakeR2{
		t:         t,
		accessKey: accessKey,
		secretKey: secretKey,
		region:    "auto",
		bucket:    bucket,
		objects:   map[string]fakeR2Object{},
	}
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			rec := httptest.NewRecorder()
			f.handle(rec, req)
			return rec.Result(), nil
		}),
	}
	return f, client
}

func (f *fakeR2) handle(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read body failed", http.StatusBadRequest)
			return
		}
	}
	if err := f.verifySigV4(r, body); err != nil {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `<Error><Code>SignatureDoesNotMatch</Code><Message>%s</Message></Error>`, err.Error())
		return
	}

	f.mu.Lock()
	forceStatus, forceBody := f.forceStatus, f.forceBody
	f.mu.Unlock()
	if forceStatus != 0 {
		w.WriteHeader(forceStatus)
		_, _ = w.Write([]byte(forceBody))
		return
	}

	prefix := "/" + f.bucket + "/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<Error><Code>NoSuchBucket</Code><Message>The specified bucket does not exist</Message></Error>`))
		return
	}
	key := strings.TrimPrefix(r.URL.Path, prefix)

	f.mu.Lock()
	defer f.mu.Unlock()

	switch r.Method {
	case http.MethodPut:
		f.objects[key] = fakeR2Object{
			data:        body,
			contentType: r.Header.Get("Content-Type"),
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		obj, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>`))
			return
		}
		if obj.contentType != "" {
			w.Header().Set("Content-Type", obj.contentType)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(obj.data)
	case http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeR2) verifySigV4(r *http.Request, body []byte) error {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return fmt.Errorf("missing AWS4-HMAC-SHA256 auth header")
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if len(amzDate) != 16 {
		return fmt.Errorf("invalid X-Amz-Date %q", amzDate)
	}
	dateStamp := amzDate[:8]

	sum := sha256.Sum256(body)
	wantHash := hex.EncodeToString(sum[:])
	gotHash := r.Header.Get("X-Amz-Content-Sha256")
	if gotHash != wantHash {
		return fmt.Errorf("payload hash mismatch: got %s want %s", gotHash, wantHash)
	}

	parts := strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ", ")
	fields := map[string]string{}
	for _, p := range parts {
		k, v, ok := strings.Cut(p, "=")
		if ok {
			fields[k] = v
		}
	}
	credScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, f.region)
	wantCred := f.accessKey + "/" + credScope
	if fields["Credential"] != wantCred {
		return fmt.Errorf("credential = %q, want %q", fields["Credential"], wantCred)
	}

	signedHeaders := fields["SignedHeaders"]
	var canonicalHeaders strings.Builder
	for _, h := range strings.Split(signedHeaders, ";") {
		var val string
		if h == "host" {
			val = r.Host
		} else {
			val = r.Header.Get(h)
		}
		canonicalHeaders.WriteString(h)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(strings.TrimSpace(val))
		canonicalHeaders.WriteByte('\n')
	}

	canonicalRequest := strings.Join([]string{
		r.Method,
		escapeS3Path(r.URL.Path),
		canonicalQueryString(r.URL.Query()),
		canonicalHeaders.String(),
		signedHeaders,
		gotHash,
	}, "\n")
	reqHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credScope,
		hex.EncodeToString(reqHash[:]),
	}, "\n")

	signingKey := sigV4SigningKey(f.secretKey, dateStamp, f.region, "s3")
	wantSig := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	if !hmac.Equal([]byte(fields["Signature"]), []byte(wantSig)) {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}

func TestR2RoundTripAndURLs(t *testing.T) {
	const (
		accessKey = "test-access-key"
		secretKey = "test-secret-key"
		bucket    = "canvas-assets"
	)
	_, client := newFakeR2(t, accessKey, secretKey, bucket)
	fixedNow := func() time.Time { return time.Date(2026, 11, 28, 15, 4, 5, 0, time.UTC) }

	r2, err := NewR2(R2Config{
		AccountID:       "acct123",
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		Bucket:          bucket,
		HTTP:            client,
		Now:             fixedNow,
	})
	if err != nil {
		t.Fatalf("NewR2() error = %v", err)
	}

	ctx := context.Background()
	key := AssetKey("s_abc123", "a_xyz789")
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`

	if err := r2.Put(ctx, key, strings.NewReader(svg), "image/svg+xml"); err != nil {
		t.Fatalf("Put() error = %v", err)
	}

	rc, ct, err := r2.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if string(got) != svg {
		t.Fatalf("body = %q, want %q", got, svg)
	}
	if ct != "image/svg+xml" {
		t.Fatalf("contentType = %q, want image/svg+xml", ct)
	}

	// Without PublicBaseURL, URL falls back to the backend asset content route.
	u, err := r2.URL(ctx, key)
	if err != nil {
		t.Fatalf("URL() error = %v", err)
	}
	if want := "/api/sessions/s_abc123/assets/a_xyz789/content"; u != want {
		t.Fatalf("URL() = %q, want %q", u, want)
	}

	// With PublicBaseURL, URL returns the direct public object URL.
	r2Public, err := NewR2(R2Config{
		AccountID:       "acct123",
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		Bucket:          bucket,
		PublicBaseURL:   "https://assets.example.com/",
		HTTP:            client,
		Now:             fixedNow,
	})
	if err != nil {
		t.Fatalf("NewR2(public) error = %v", err)
	}
	u, err = r2Public.URL(ctx, key)
	if err != nil {
		t.Fatalf("URL(public) error = %v", err)
	}
	if want := "https://assets.example.com/sessions/s_abc123/assets/a_xyz789.svg"; u != want {
		t.Fatalf("URL(public) = %q, want %q", u, want)
	}

	if err := r2.Delete(ctx, key); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, _, err := r2.Get(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete error = %v, want ErrNotFound", err)
	}
	// S3/R2 DeleteObject is idempotent (204 No Content).
	if err := r2.Delete(ctx, key); err != nil {
		t.Fatalf("idempotent Delete() error = %v", err)
	}
}

func TestR2ErrorsAndInvalidKeys(t *testing.T) {
	const (
		accessKey = "test-access-key"
		secretKey = "super-secret-r2-key"
		bucket    = "canvas-assets"
	)
	fake, client := newFakeR2(t, accessKey, secretKey, bucket)
	r2, err := NewR2(R2Config{
		AccountID:       "acct123",
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		Bucket:          bucket,
		HTTP:            client,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	t.Run("invalid keys rejected", func(t *testing.T) {
		for _, bad := range []string{
			"",
			"../secret.svg",
			"/sessions/s_1/assets/a_1.svg",
			"sessions/s_1/assets/a_1.jpeg",
			"sessions/bad/assets/a_1.svg",
			"sessions/s_1/assets/bad.svg",
		} {
			if err := r2.Put(ctx, bad, strings.NewReader("<svg/>"), "image/svg+xml"); err == nil {
				t.Errorf("Put(%q) succeeded, want error", bad)
			}
			if _, _, err := r2.Get(ctx, bad); err == nil {
				t.Errorf("Get(%q) succeeded, want error", bad)
			}
			if err := r2.Delete(ctx, bad); err == nil {
				t.Errorf("Delete(%q) succeeded, want error", bad)
			}
			if _, err := r2.URL(ctx, bad); err == nil {
				t.Errorf("URL(%q) succeeded, want error", bad)
			}
		}
	})

	key := AssetKey("s_1", "a_1")

	t.Run("s3 xml error parsed without leaking secret", func(t *testing.T) {
		fake.mu.Lock()
		fake.forceStatus = http.StatusForbidden
		fake.forceBody = `<Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`
		fake.mu.Unlock()
		defer func() {
			fake.mu.Lock()
			fake.forceStatus = 0
			fake.forceBody = ""
			fake.mu.Unlock()
		}()

		err := r2.Put(ctx, key, strings.NewReader("<svg/>"), "image/svg+xml")
		if err == nil {
			t.Fatal("expected error on 403")
		}
		if !strings.Contains(err.Error(), "AccessDenied") || !strings.Contains(err.Error(), "403") {
			t.Fatalf("unexpected error: %v", err)
		}
		if strings.Contains(err.Error(), secretKey) {
			t.Fatalf("secret leaked in error: %v", err)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := r2.Put(cctx, key, strings.NewReader("<svg/>"), "image/svg+xml"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Put canceled = %v", err)
		}
		if _, _, err := r2.Get(cctx, key); !errors.Is(err, context.Canceled) {
			t.Fatalf("Get canceled = %v", err)
		}
		if err := r2.Delete(cctx, key); !errors.Is(err, context.Canceled) {
			t.Fatalf("Delete canceled = %v", err)
		}
	})
}

func TestR2RetriesTransientFailures(t *testing.T) {
	const (
		accessKey = "test-access-key"
		secretKey = "test-secret-key"
		bucket    = "canvas-assets"
	)
	fake, baseClient := newFakeR2(t, accessKey, secretKey, bucket)
	var attempts int
	var failUntil int
	var failStatus int
	var failErr error

	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			attempts++
			if attempts <= failUntil {
				if failErr != nil {
					return nil, failErr
				}
				rec := httptest.NewRecorder()
				rec.WriteHeader(failStatus)
				_, _ = rec.WriteString(`<Error><Code>ServiceUnavailable</Code><Message>try again</Message></Error>`)
				return rec.Result(), nil
			}
			return baseClient.Transport.RoundTrip(req)
		}),
	}
	r2, err := NewR2(R2Config{
		AccountID:       "acct123",
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
		Bucket:          bucket,
		HTTP:            client,
		BaseBackoff:     time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	key := AssetKey("s_retry", "a_retry")

	// Put recovers after 503 + 503.
	attempts, failUntil, failStatus, failErr = 0, 2, http.StatusServiceUnavailable, nil
	if err := r2.Put(ctx, key, strings.NewReader("<svg/>"), "image/svg+xml"); err != nil {
		t.Fatalf("Put() error = %v", err)
	}
	if attempts != 3 {
		t.Fatalf("Put attempts = %d, want 3", attempts)
	}

	// Get recovers after transient transport error.
	attempts, failUntil, failStatus, failErr = 0, 1, 0, io.ErrUnexpectedEOF
	rc, _, err := r2.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "<svg/>" || attempts != 2 {
		t.Fatalf("Get got=%q attempts=%d", got, attempts)
	}

	// Delete recovers after 429.
	attempts, failUntil, failStatus, failErr = 0, 1, http.StatusTooManyRequests, nil
	if err := r2.Delete(ctx, key); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if attempts != 2 {
		t.Fatalf("Delete attempts = %d, want 2", attempts)
	}

	// Non-retryable 403 does not retry.
	fake.mu.Lock()
	fake.forceStatus = http.StatusForbidden
	fake.forceBody = `<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`
	fake.mu.Unlock()
	defer func() {
		fake.mu.Lock()
		fake.forceStatus = 0
		fake.forceBody = ""
		fake.mu.Unlock()
	}()
	attempts, failUntil, failStatus, failErr = 0, 0, 0, nil
	if err := r2.Put(ctx, key, strings.NewReader("<svg/>"), "image/svg+xml"); err == nil {
		t.Fatal("expected 403 error")
	}
	if attempts != 1 {
		t.Fatalf("403 attempts = %d, want 1", attempts)
	}
}
