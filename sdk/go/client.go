package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Client defaults and protocol limits.
const (
	DefaultUserAgent              = "hookflow-sdk-go/0.2.0"
	DefaultTimeout                = 30 * time.Second
	DefaultMaxResponseBytes int64 = 8 << 20
	MaxIdempotencyKeyBytes        = 200
	MaxUserAgentBytes             = 512
)

// RetryPolicy configures optional automatic retries strictly for GET requests.
//
// Automatic retries are disabled by default. Mutations (POST, PATCH, PUT,
// DELETE) are never automatically retried, even when a RetryPolicy is
// configured.
type RetryPolicy struct {
	// MaxRetries is the maximum number of retry attempts after the initial GET
	// request fails with a transient transport error or HTTP 429/502/503/504.
	MaxRetries int

	// InitialBackoff is the delay before the first retry (defaults to 200ms).
	InitialBackoff time.Duration

	// MaxBackoff caps exponential backoff and Retry-After delays (defaults to 5s).
	MaxBackoff time.Duration
}

// ClientOption configures a HookFlow Client.
type ClientOption func(*clientConfig) error

type clientConfig struct {
	httpClient       *http.Client
	transport        http.RoundTripper
	userAgent        string
	maxResponseBytes int64
	retryPolicy      RetryPolicy
	sleep            func(context.Context, time.Duration) error
}

// WithHTTPClient provides a base *http.Client. The struct is shallow-copied so
// the caller's client is not mutated, and redirect refusal is always enforced
// on the copied client to prevent bearer-token leakage.
func WithHTTPClient(client *http.Client) ClientOption {
	return func(cfg *clientConfig) error {
		if client == nil {
			return fmt.Errorf("%w: HTTP client must not be nil", ErrInvalidOption)
		}
		cfg.httpClient = client
		return nil
	}
}

// WithTransport sets the http.RoundTripper used by the SDK HTTP client.
func WithTransport(rt http.RoundTripper) ClientOption {
	return func(cfg *clientConfig) error {
		if rt == nil {
			return fmt.Errorf("%w: transport must not be nil", ErrInvalidOption)
		}
		cfg.transport = rt
		return nil
	}
}

// WithUserAgent sets a custom User-Agent header sent on SDK requests.
func WithUserAgent(userAgent string) ClientOption {
	return func(cfg *clientConfig) error {
		if strings.TrimSpace(userAgent) == "" || len(userAgent) > MaxUserAgentBytes || !utf8.ValidString(userAgent) || hasControl(userAgent) {
			return fmt.Errorf("%w: user agent must be 1 to %d non-blank UTF-8 bytes without control characters", ErrInvalidOption, MaxUserAgentBytes)
		}
		cfg.userAgent = userAgent
		return nil
	}
}

// WithMaxResponseBytes sets the maximum response body size read from the API.
func WithMaxResponseBytes(limit int64) ClientOption {
	return func(cfg *clientConfig) error {
		if limit <= 0 {
			return fmt.Errorf("%w: max response bytes must be positive", ErrInvalidOption)
		}
		cfg.maxResponseBytes = limit
		return nil
	}
}

// WithGETRetryPolicy enables bounded exponential-backoff retries strictly for
// GET requests. Mutations (POST, PATCH, PUT, DELETE) are never automatically
// retried.
func WithGETRetryPolicy(policy RetryPolicy) ClientOption {
	return func(cfg *clientConfig) error {
		if policy.MaxRetries < 0 {
			return fmt.Errorf("%w: MaxRetries must not be negative", ErrInvalidOption)
		}
		if policy.InitialBackoff < 0 || policy.MaxBackoff < 0 {
			return fmt.Errorf("%w: retry backoff durations must not be negative", ErrInvalidOption)
		}
		if policy.InitialBackoff > 0 && policy.MaxBackoff > 0 && policy.InitialBackoff > policy.MaxBackoff {
			return fmt.Errorf("%w: InitialBackoff must not exceed MaxBackoff", ErrInvalidOption)
		}
		cfg.retryPolicy = policy
		return nil
	}
}

// Client is a concurrency-safe HookFlow HTTP API client.
type Client struct {
	baseURL          string
	apiKey           string
	httpClient       *http.Client
	userAgent        string
	maxResponseBytes int64
	retryPolicy      RetryPolicy
	sleep            func(context.Context, time.Duration) error
}

// String implements fmt.Stringer without exposing the API key.
func (c *Client) String() string {
	return "hookflow.Client{<redacted>}"
}

// GoString implements fmt.GoStringer without exposing the API key.
func (c *Client) GoString() string {
	return "hookflow.Client{<redacted>}"
}

// NewClient constructs a HookFlow API client targeting baseURL using apiKey for
// Bearer authentication on /v1/ routes.
func NewClient(baseURL, apiKey string, opts ...ClientOption) (*Client, error) {
	normalizedBase, err := validateBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if err := validateAPIKey(apiKey); err != nil {
		return nil, err
	}

	cfg := clientConfig{
		userAgent:        DefaultUserAgent,
		maxResponseBytes: DefaultMaxResponseBytes,
		sleep:            sleepContext,
	}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}

	var httpClient http.Client
	if cfg.httpClient != nil {
		httpClient = *cfg.httpClient
	} else {
		httpClient = http.Client{Timeout: DefaultTimeout}
	}
	if cfg.transport != nil {
		httpClient.Transport = cfg.transport
	}
	// Always block redirects by default to prevent forwarding Authorization
	// headers to third-party or unintended locations.
	httpClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return ErrRedirectBlocked
	}

	retryPolicy := cfg.retryPolicy
	if retryPolicy.MaxRetries > 0 {
		if retryPolicy.InitialBackoff == 0 {
			retryPolicy.InitialBackoff = 200 * time.Millisecond
		}
		if retryPolicy.MaxBackoff == 0 {
			retryPolicy.MaxBackoff = 5 * time.Second
		}
		if retryPolicy.InitialBackoff > retryPolicy.MaxBackoff {
			retryPolicy.InitialBackoff = retryPolicy.MaxBackoff
		}
	}

	return &Client{
		baseURL:          normalizedBase,
		apiKey:           apiKey,
		httpClient:       &httpClient,
		userAgent:        cfg.userAgent,
		maxResponseBytes: cfg.maxResponseBytes,
		retryPolicy:      retryPolicy,
		sleep:            cfg.sleep,
	}, nil
}

func validateBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", ErrInvalidBaseURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Opaque != "" {
		return "", ErrInvalidBaseURL
	}
	if parsed.User != nil || parsed.Fragment != "" || strings.Contains(trimmed, "#") || parsed.RawQuery != "" {
		return "", ErrInvalidBaseURL
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String(), nil
}

func validateAPIKey(apiKey string) error {
	if apiKey == "" || !utf8.ValidString(apiKey) {
		return ErrMissingAPIKey
	}
	for _, r := range apiKey {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ErrMissingAPIKey
		}
	}
	return nil
}

// ValidateIdempotencyKey verifies that key matches HookFlow's server contract:
// 1 to 200 valid UTF-8 bytes with no control characters.
func ValidateIdempotencyKey(key string) error {
	if key == "" || len(key) > MaxIdempotencyKeyBytes || !utf8.ValidString(key) {
		return ErrInvalidIdempotencyKey
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return ErrInvalidIdempotencyKey
		}
	}
	return nil
}

func hasControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func validatePathID(name, value string) (string, error) {
	if strings.TrimSpace(value) == "" || value == "." || value == ".." || !utf8.ValidString(value) || strings.ContainsAny(value, "/\\?#") || hasControl(value) {
		return "", fmt.Errorf("%w: %s", ErrInvalidID, name)
	}
	return url.PathEscape(value), nil
}

func validateIfMatch(ifMatch string) error {
	if ifMatch == "" {
		return nil
	}
	if !utf8.ValidString(ifMatch) || hasControl(ifMatch) {
		return fmt.Errorf("%w: If-Match must not contain control characters", ErrInvalidRequest)
	}
	return nil
}

func validatePageSize(pageSize int) error {
	if pageSize < 0 {
		return fmt.Errorf("%w: page_size must not be negative", ErrInvalidRequest)
	}
	return nil
}

func validateLimit(limit int) error {
	if limit < 0 {
		return fmt.Errorf("%w: limit must not be negative", ErrInvalidRequest)
	}
	return nil
}

type requestSpec struct {
	method        string
	path          string
	query         url.Values
	headers       http.Header
	body          []byte
	authenticated bool
}

type responseMeta struct {
	statusCode int
	headers    http.Header
	body       []byte
}

func (c *Client) do(ctx context.Context, spec requestSpec) (responseMeta, error) {
	if c == nil || c.httpClient == nil {
		return responseMeta{}, fmt.Errorf("%w: client must be initialized with NewClient", ErrInvalidRequest)
	}
	if ctx == nil {
		return responseMeta{}, fmt.Errorf("%w: context is required", ErrInvalidRequest)
	}
	targetURL := c.baseURL + spec.path
	if len(spec.query) > 0 {
		targetURL += "?" + spec.query.Encode()
	}

	maxAttempts := 1
	// Mandatory invariant: automatic retries apply ONLY to GET requests.
	if spec.method == http.MethodGet && c.retryPolicy.MaxRetries > 0 {
		maxAttempts += c.retryPolicy.MaxRetries
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		meta, retryable, retryAfter, err := c.doOnce(ctx, spec, targetURL)
		if err == nil {
			return meta, nil
		}
		if !retryable || attempt+1 >= maxAttempts || ctx.Err() != nil {
			return responseMeta{}, err
		}
		delay := c.backoffForAttempt(attempt, retryAfter)
		if sleepErr := c.sleep(ctx, delay); sleepErr != nil {
			return responseMeta{}, sleepErr
		}
	}
	return responseMeta{}, fmt.Errorf("hookflow: request exhausted retries")
}

func (c *Client) doOnce(ctx context.Context, spec requestSpec, targetURL string) (responseMeta, bool, string, error) {
	var bodyReader io.Reader
	if spec.body != nil {
		bodyReader = bytes.NewReader(spec.body)
	}
	req, err := http.NewRequestWithContext(ctx, spec.method, targetURL, bodyReader)
	if err != nil {
		return responseMeta{}, false, "", fmt.Errorf("hookflow: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json, application/problem+json")
	req.Header.Set("User-Agent", c.userAgent)
	if spec.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if spec.authenticated {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	for name, values := range spec.headers {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, ErrRedirectBlocked) {
			return responseMeta{}, false, "", ErrRedirectBlocked
		}
		// Never leak URL query/credentials or retry non-GET mutations.
		retryable := spec.method == http.MethodGet && ctx.Err() == nil
		return responseMeta{}, retryable, "", fmt.Errorf("hookflow: %s %s: %w", spec.method, spec.path, sanitizeTransportError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.ContentLength > c.maxResponseBytes {
		return responseMeta{}, false, "", ErrResponseTooLarge
	}
	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	if readErr != nil {
		retryable := spec.method == http.MethodGet && ctx.Err() == nil
		return responseMeta{}, retryable, "", fmt.Errorf("hookflow: read response body: %w", readErr)
	}
	if int64(len(rawBody)) > c.maxResponseBytes {
		return responseMeta{}, false, "", ErrResponseTooLarge
	}

	meta := responseMeta{
		statusCode: resp.StatusCode,
		headers:    resp.Header.Clone(),
		body:       rawBody,
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return meta, false, "", nil
	}

	apiErr := parseAPIError(resp.StatusCode, resp.Header, rawBody)
	retryable := spec.method == http.MethodGet && isRetryableGETStatus(resp.StatusCode)
	return meta, retryable, resp.Header.Get("Retry-After"), apiErr
}

func buildPaginationQuery(cursor string, pageSize int) (url.Values, error) {
	if err := validatePageSize(pageSize); err != nil {
		return nil, err
	}
	query := url.Values{}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if pageSize > 0 {
		query.Set("page_size", strconv.Itoa(pageSize))
	}
	return query, nil
}

func paginate[T any](ctx context.Context, initialCursor string, fetch func(cursor string) ([]T, string, error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		cursor := initialCursor
		for {
			var zero T
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					yield(zero, err)
					return
				}
			}
			items, nextCursor, err := fetch(cursor)
			if err != nil {
				yield(zero, err)
				return
			}
			for _, item := range items {
				if !yield(item, nil) {
					return
				}
			}
			if nextCursor == "" {
				return
			}
			if nextCursor == cursor || len(items) == 0 {
				yield(zero, ErrPaginationStalled)
				return
			}
			cursor = nextCursor
		}
	}
}

func sanitizeTransportError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

func isRetryableGETStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func (c *Client) backoffForAttempt(attempt int, retryAfter string) time.Duration {
	if delay, ok := parseRetryAfter(retryAfter, time.Now()); ok {
		if delay > c.retryPolicy.MaxBackoff {
			return c.retryPolicy.MaxBackoff
		}
		return delay
	}
	delay := c.retryPolicy.InitialBackoff
	for i := 0; i < attempt && delay < c.retryPolicy.MaxBackoff; i++ {
		if delay > c.retryPolicy.MaxBackoff/2 {
			delay = c.retryPolicy.MaxBackoff
			break
		}
		delay *= 2
	}
	return delay
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(trimmed, 10, 64); err == nil && secs >= 0 {
		if secs > 3600 {
			secs = 3600
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(trimmed); err == nil && t.After(now) {
		return t.Sub(now), true
	}
	return 0, false
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type problemDocument struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Code   string `json:"code"`
	Field  string `json:"field"`
	Error  string `json:"error"`
	Health string `json:"status_text"`
}

func parseAPIError(statusCode int, headers http.Header, body []byte) *APIError {
	apiErr := &APIError{
		StatusCode: statusCode,
		Title:      http.StatusText(statusCode),
		ETag:       headers.Get("ETag"),
		Allow:      headers.Get("Allow"),
		RetryAfter: headers.Get("Retry-After"),
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return apiErr
	}
	var doc problemDocument
	if err := json.Unmarshal(trimmed, &doc); err == nil {
		if doc.Type != "" {
			apiErr.Type = doc.Type
		}
		if doc.Title != "" {
			apiErr.Title = doc.Title
		}
		if doc.Detail != "" {
			apiErr.Detail = doc.Detail
		}
		if doc.Code != "" {
			apiErr.Code = doc.Code
		} else if doc.Error != "" {
			apiErr.Code = doc.Error
		}
		apiErr.Field = doc.Field
		return apiErr
	}
	// Fallback for plain health probe error bodies such as {"status":"unavailable"}.
	var healthDoc struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(trimmed, &healthDoc); err == nil {
		if healthDoc.Error != "" {
			apiErr.Code = healthDoc.Error
		} else if healthDoc.Status != "" {
			apiErr.Code = healthDoc.Status
		}
	}
	return apiErr
}

func decodeJSON(body []byte, dest any) error {
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("hookflow: decode response JSON: %w", err)
	}
	return nil
}
