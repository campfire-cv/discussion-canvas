package blob

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/retry"
)

const (
	defaultR2Region      = "auto"
	r2Service            = "s3"
	r2DefaultTimeout     = 30 * time.Second
	defaultR2MaxRetries  = 2
	defaultR2BaseBackoff = 250 * time.Millisecond
	r2MaxBackoff         = 4 * time.Second
	emptySHA256Hex       = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	maxErrorBodyBytes    = 4096
)

// R2Config configures the Cloudflare R2 (S3-compatible) BlobStore driver.
type R2Config struct {
	AccountID       string
	AccessKeyID     string
	SecretAccessKey string
	Bucket          string
	PublicBaseURL   string

	// Endpoint overrides the default https://{AccountID}.r2.cloudflarestorage.com
	// endpoint (useful for tests or jurisdiction-specific endpoints).
	Endpoint string
	// Region defaults to "auto", which Cloudflare R2 expects for SigV4.
	Region string
	// HTTP is optional; defaults to an *http.Client with a 30s timeout.
	HTTP *http.Client
	// Now is optional; defaults to time.Now.
	Now func() time.Time
	// MaxRetries controls retries on transient 408/429/5xx and transport errors
	// (0 uses default 2; negative disables retries).
	MaxRetries int
	// BaseBackoff is the initial retry backoff (defaults to 250ms).
	BaseBackoff time.Duration
	// Logger is optional; defaults to slog.Default().
	Logger *slog.Logger
}

// R2 stores SVG asset bytes in a Cloudflare R2 bucket via its S3-compatible HTTP API.
type R2 struct {
	endpoint        string
	bucket          string
	region          string
	accessKeyID     string
	secretAccessKey string
	publicBaseURL   string
	http            *http.Client
	now             func() time.Time
	maxRetries      int
	baseBackoff     time.Duration
	logger          *slog.Logger
}

var _ BlobStore = (*R2)(nil)

// NewR2 validates cfg and returns an R2 BlobStore.
func NewR2(cfg R2Config) (*R2, error) {
	accountID := strings.TrimSpace(cfg.AccountID)
	accessKeyID := strings.TrimSpace(cfg.AccessKeyID)
	secretAccessKey := strings.TrimSpace(cfg.SecretAccessKey)
	bucket := strings.TrimSpace(cfg.Bucket)
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	publicBaseURL := strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")
	region := strings.TrimSpace(cfg.Region)

	if endpoint == "" {
		if accountID == "" {
			return nil, fmt.Errorf("blob r2: R2_ACCOUNT_ID is required")
		}
		endpoint = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", accountID)
	}
	if err := validateHTTPURL(endpoint, "endpoint"); err != nil {
		return nil, err
	}
	if accessKeyID == "" {
		return nil, fmt.Errorf("blob r2: R2_ACCESS_KEY_ID is required")
	}
	if secretAccessKey == "" {
		return nil, fmt.Errorf("blob r2: R2_SECRET_ACCESS_KEY is required")
	}
	if bucket == "" {
		return nil, fmt.Errorf("blob r2: R2_BUCKET is required")
	}
	if strings.ContainsAny(bucket, "/\\") {
		return nil, fmt.Errorf("blob r2: invalid bucket %q", bucket)
	}
	if publicBaseURL != "" {
		if err := validateHTTPURL(publicBaseURL, "R2_PUBLIC_BASE_URL"); err != nil {
			return nil, err
		}
	}
	if region == "" {
		region = defaultR2Region
	}
	client := cfg.HTTP
	if client == nil {
		client = &http.Client{Timeout: r2DefaultTimeout}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	maxRetries := cfg.MaxRetries
	if maxRetries == 0 {
		maxRetries = defaultR2MaxRetries
	} else if maxRetries < 0 {
		maxRetries = 0
	}
	baseBackoff := cfg.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultR2BaseBackoff
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &R2{
		endpoint:        endpoint,
		bucket:          bucket,
		region:          region,
		accessKeyID:     accessKeyID,
		secretAccessKey: secretAccessKey,
		publicBaseURL:   publicBaseURL,
		http:            client,
		now:             nowFn,
		maxRetries:      maxRetries,
		baseBackoff:     baseBackoff,
		logger:          logger,
	}, nil
}

func (r *R2) doWithRetry(ctx context.Context, op, method, key string, body []byte, contentType string) (*http.Response, error) {
	for attempt := 0; attempt <= r.maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, err)
		}
		req, err := r.newSignedRequest(ctx, method, key, body, contentType)
		if err != nil {
			return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, err)
		}
		resp, err := r.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, ctx.Err())
			}
			if attempt == r.maxRetries {
				return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, err)
			}
			wait := retry.Backoff(attempt, r.baseBackoff, r2MaxBackoff)
			r.logger.Warn("r2 transport error; retrying",
				"op", op,
				"attempt", attempt+1,
				"wait_ms", wait.Milliseconds(),
				"error", err,
			)
			if !retry.Sleep(ctx, wait) {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, ctx.Err())
				}
				return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, err)
			}
			continue
		}
		if retry.IsRetryableStatus(resp.StatusCode) && attempt < r.maxRetries {
			s3Err := readS3Error(resp)
			retryAfter := retry.ParseRetryAfter(resp.Header.Get("Retry-After"), r.now())
			resp.Body.Close()
			wait := retryAfter
			if wait <= 0 {
				wait = retry.Backoff(attempt, r.baseBackoff, r2MaxBackoff)
			}
			r.logger.Warn("r2 upstream error; retrying",
				"op", op,
				"status", resp.StatusCode,
				"attempt", attempt+1,
				"wait_ms", wait.Milliseconds(),
			)
			if !retry.Sleep(ctx, wait) {
				if ctx.Err() != nil {
					return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, ctx.Err())
				}
				return nil, fmt.Errorf("blob r2 %s %s: %w", op, key, s3Err)
			}
			continue
		}
		return resp, nil
	}
	return nil, fmt.Errorf("blob r2 %s %s: retries exhausted", op, key)
}

func (r *R2) Put(ctx context.Context, key string, body io.Reader, contentType string) error {
	if _, err := assetContentURL(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return fmt.Errorf("blob r2 put %s: read body: %w", key, err)
	}
	if contentType == "" {
		contentType = "image/svg+xml"
	}

	resp, err := r.doWithRetry(ctx, "put", http.MethodPut, key, data, contentType)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("blob r2 put %s: %w", key, readS3Error(resp))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (r *R2) Get(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if _, err := assetContentURL(key); err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}

	resp, err := r.doWithRetry(ctx, "get", http.MethodGet, key, nil, "")
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return nil, "", fmt.Errorf("blob r2 get %s: %w", key, ErrNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := readS3Error(resp)
		resp.Body.Close()
		return nil, "", fmt.Errorf("blob r2 get %s: %w", key, err)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/svg+xml"
	}
	return resp.Body, ct, nil
}

func (r *R2) Delete(ctx context.Context, key string) error {
	if _, err := assetContentURL(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	resp, err := r.doWithRetry(ctx, "delete", http.MethodDelete, key, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("blob r2 delete %s: %w", key, ErrNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("blob r2 delete %s: %w", key, readS3Error(resp))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (r *R2) URL(_ context.Context, key string) (string, error) {
	apiURL, err := assetContentURL(key)
	if err != nil {
		return "", err
	}
	if r.publicBaseURL != "" {
		return r.publicBaseURL + "/" + escapeS3Path(key), nil
	}
	return apiURL, nil
}

func (r *R2) newSignedRequest(ctx context.Context, method, key string, body []byte, contentType string) (*http.Request, error) {
	objectURL := r.endpoint + "/" + escapeS3Segment(r.bucket) + "/" + escapeS3Path(key)
	var bodyReader io.Reader
	payloadHash := emptySHA256Hex
	if body != nil {
		bodyReader = bytes.NewReader(body)
		sum := sha256.Sum256(body)
		payloadHash = hex.EncodeToString(sum[:])
	}

	req, err := http.NewRequestWithContext(ctx, method, objectURL, bodyReader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	now := r.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	headersToSign := map[string]string{
		"host":                 host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if contentType != "" {
		headersToSign["content-type"] = contentType
	}

	headerNames := make([]string, 0, len(headersToSign))
	for k := range headersToSign {
		headerNames = append(headerNames, k)
	}
	sort.Strings(headerNames)

	var canonicalHeaders strings.Builder
	for _, k := range headerNames {
		canonicalHeaders.WriteString(k)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(strings.TrimSpace(headersToSign[k]))
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(headerNames, ";")

	canonicalURI := escapeS3Path(req.URL.Path)
	if !strings.HasPrefix(canonicalURI, "/") {
		canonicalURI = "/" + canonicalURI
	}
	canonicalQuery := canonicalQueryString(req.URL.Query())

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, r.region, r2Service)
	reqHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		hex.EncodeToString(reqHash[:]),
	}, "\n")

	signingKey := sigV4SigningKey(r.secretAccessKey, dateStamp, r.region, r2Service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		r.accessKeyID, credentialScope, signedHeaders, signature,
	))
	return req, nil
}

func sigV4SigningKey(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func escapeS3Path(p string) string {
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); i++ {
		c := p[i]
		if isUnreserved(c) || c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func escapeS3Segment(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreserved(c) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func isUnreserved(c byte) bool {
	return (c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') ||
		c == '-' || c == '_' || c == '.' || c == '~'
}

func canonicalQueryString(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type pair struct{ k, v string }
	var pairs []pair
	for k, vs := range q {
		ek := escapeS3Segment(k)
		for _, v := range vs {
			pairs = append(pairs, pair{ek, escapeS3Segment(v)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

func validateHTTPURL(raw, field string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("blob r2: invalid %s %q", field, raw)
	}
	return nil
}

type s3ErrorXML struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func readS3Error(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	var parsed s3ErrorXML
	if xml.Unmarshal(body, &parsed) == nil && (parsed.Code != "" || parsed.Message != "") {
		if parsed.Message != "" {
			return fmt.Errorf("http %d (%s: %s)", resp.StatusCode, parsed.Code, parsed.Message)
		}
		return fmt.Errorf("http %d (%s)", resp.StatusCode, parsed.Code)
	}
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 256 {
		snippet = snippet[:256] + "..."
	}
	if snippet != "" {
		return fmt.Errorf("http %d: %s", resp.StatusCode, snippet)
	}
	return fmt.Errorf("http %d", resp.StatusCode)
}
