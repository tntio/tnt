package blockstore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// UploadedPart is one completed multipart upload part.
type UploadedPart struct {
	PartNumber    int32
	ETag          string
	ChecksumCRC32 string
}

// ObjectStore is the object-store side of blocks.
//
// The platform is the only holder of long-lived credentials: it signs
// short-lived URLs for writers and readers, and verifies staged object
// sizes itself with HEAD.
type ObjectStore interface {
	PresignPut(key string, ttl time.Duration) (string, error)
	PresignGet(key string, ttl time.Duration) (string, error)
	PresignUploadPart(key, uploadID string, partNumber int32, ttl time.Duration) (string, error)
	CreateMultipartUpload(ctx context.Context, key string) (string, error)
	CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []UploadedPart) error
	AbortMultipartUpload(ctx context.Context, key, uploadID string) error
	Head(ctx context.Context, key string) (int64, error)
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, data []byte) error
	Delete(ctx context.Context, key string) error
	Walk(ctx context.Context, prefix string, fn func(objects []ListedObject) error) error
}

// S3 is an S3-compatible object store. It uses path-style addressing by
// default (MinIO / versitygw), and virtual-hosted-style addressing for
// Alibaba Cloud OSS, which rejects path-style requests.
type S3 struct {
	Endpoint     string
	Bucket       string
	Region       string
	AccessKey    string
	SecretKey    string
	SessionToken string
	// VirtualHost says the bucket is part of Endpoint's hostname and the
	// object key is the whole URL path.
	VirtualHost bool
	HTTP        *http.Client
	Now         func() time.Time

	// imds supplies credentials when no static key was given. The zero
	// value means static credentials, or no credentials at all.
	imds *imdsCredentials
}

// RepositoryConfig is what the server needs to reach the block store.
type RepositoryConfig struct {
	Endpoint     string
	Bucket       string
	Region       string
	AccessKey    string
	SecretKey    string
	SessionToken string
}

// ParseRepository parses the server configuration's block_repository.
//
// Accepted shapes:
//
//	s3://bucket                     endpoint and credentials from the env
//	http://host:port/bucket         path-style endpoint and bucket
//	https://host/bucket
//
// Credentials come from AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY, the
// region from AWS_REGION (default us-east-1), and the endpoint for
// s3:// from AWS_ENDPOINT_URL_S3 or AWS_ENDPOINT_URL.
func ParseRepository(raw string) (RepositoryConfig, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RepositoryConfig{}, fmt.Errorf("the block repository is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return RepositoryConfig{}, fmt.Errorf("the block repository %q is not a URL: %w", raw, err)
	}
	cfg := RepositoryConfig{
		Region:       strings.TrimSpace(os.Getenv("AWS_REGION")),
		AccessKey:    strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID")),
		SecretKey:    strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY")),
		SessionToken: strings.TrimSpace(os.Getenv("AWS_SESSION_TOKEN")),
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if (cfg.AccessKey == "") != (cfg.SecretKey == "") {
		return RepositoryConfig{}, fmt.Errorf("AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY must be set together")
	}
	switch u.Scheme {
	case "s3":
		cfg.Bucket = strings.Trim(strings.TrimPrefix(u.Path, "/"), "/")
		if u.Host != "" {
			cfg.Bucket = u.Host
		}
		if cfg.Bucket == "" {
			return RepositoryConfig{}, fmt.Errorf("the block repository %q names no bucket", raw)
		}
		cfg.Endpoint = strings.TrimSpace(os.Getenv("AWS_ENDPOINT_URL_S3"))
		if cfg.Endpoint == "" {
			cfg.Endpoint = strings.TrimSpace(os.Getenv("AWS_ENDPOINT_URL"))
		}
		if cfg.Endpoint == "" {
			cfg.Endpoint = "https://s3." + cfg.Region + ".amazonaws.com"
		}
	case "http", "https":
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) == 0 || parts[len(parts)-1] == "" {
			return RepositoryConfig{}, fmt.Errorf("the block repository %q names no bucket", raw)
		}
		cfg.Bucket = parts[len(parts)-1]
		u.Path = strings.TrimSuffix(u.Path, "/"+cfg.Bucket)
		u.RawQuery = ""
		u.Fragment = ""
		cfg.Endpoint = strings.TrimRight(u.String(), "/")
	default:
		return RepositoryConfig{}, fmt.Errorf("the block repository %q is not s3://bucket or an http endpoint", raw)
	}
	return cfg, nil
}

// NewS3 opens an S3 object store from a parsed repository.
func NewS3(cfg RepositoryConfig) *S3 {
	endpoint := strings.TrimRight(cfg.Endpoint, "/")
	virtualHost := false
	if u, err := url.Parse(endpoint); err == nil && cfg.Bucket != "" &&
		(isOSSEndpointHost(u.Hostname()) || isAWSS3EndpointHost(u.Hostname())) {
		if !strings.HasPrefix(u.Host, cfg.Bucket+".") {
			u.Host = cfg.Bucket + "." + u.Host
		}
		endpoint = strings.TrimRight(u.String(), "/")
		virtualHost = true
	}
	s := &S3{
		Endpoint:     endpoint,
		Bucket:       cfg.Bucket,
		Region:       cfg.Region,
		AccessKey:    cfg.AccessKey,
		SecretKey:    cfg.SecretKey,
		SessionToken: cfg.SessionToken,
		VirtualHost:  virtualHost,
		HTTP:         &http.Client{Timeout: 60 * time.Second},
		Now:          time.Now,
	}
	if cfg.AccessKey == "" && cfg.SecretKey == "" {
		s.imds = newIMDSCredentials()
	}
	return s
}

// isAWSS3EndpointHost reports whether host is an AWS S3 endpoint, either
// the regional endpoint or one that already names the bucket.
func isAWSS3EndpointHost(host string) bool {
	host = strings.ToLower(host)
	if host == "s3.amazonaws.com" || host == "s3-external-1.amazonaws.com" {
		return true
	}
	if strings.HasSuffix(host, ".amazonaws.com") &&
		(strings.HasPrefix(host, "s3.") || strings.Contains(host, ".s3.")) {
		return true
	}
	return false
}

type s3Credentials struct {
	AccessKey    string
	SecretKey    string
	SessionToken string
}

// credentials returns the credentials to sign one request with. Static
// credentials from the environment take precedence; otherwise the EC2
// instance role is used through IMDSv2.
func (s *S3) credentials(ctx context.Context) (s3Credentials, error) {
	if s.AccessKey != "" || s.SecretKey != "" {
		return s3Credentials{
			AccessKey:    s.AccessKey,
			SecretKey:    s.SecretKey,
			SessionToken: s.SessionToken,
		}, nil
	}
	if s.imds == nil {
		return s3Credentials{}, fmt.Errorf("no AWS credentials are available")
	}
	return s.imds.credentials(ctx)
}

// isOSSEndpointHost reports whether host is an Alibaba Cloud OSS endpoint,
// either the account-level endpoint or an endpoint that already names the
// bucket.
func isOSSEndpointHost(host string) bool {
	host = strings.ToLower(host)
	if !strings.HasSuffix(host, ".aliyuncs.com") {
		return false
	}
	return strings.HasPrefix(host, "oss-") || strings.Contains(host, ".oss-")
}

func (s *S3) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *S3) objectURL(key string) (string, string, string) {
	segs := strings.Split(key, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	escapedKey := strings.Join(segs, "/")
	base := strings.TrimRight(s.Endpoint, "/")
	path := "/" + url.PathEscape(s.Bucket) + "/" + escapedKey
	if key == "" {
		path = "/" + url.PathEscape(s.Bucket)
	}
	if s.VirtualHost {
		path = "/" + escapedKey
		if key == "" {
			path = "/"
		}
	}
	rawURL := base + path
	u, err := url.Parse(rawURL)
	host := ""
	if err == nil {
		host = u.Host
	}
	return rawURL, path, host
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func (s *S3) signingKey(secret, day string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), day)
	kRegion := hmacSHA256(kDate, s.Region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

// PresignGet returns a short-lived GET URL for an object.
func (s *S3) PresignGet(key string, ttl time.Duration) (string, error) {
	return s.presignQuery(context.Background(), http.MethodGet, key, nil, ttl)
}

// PresignPut returns a short-lived PUT URL for an object.
func (s *S3) PresignPut(key string, ttl time.Duration) (string, error) {
	return s.presignQuery(context.Background(), http.MethodPut, key, nil, ttl)
}

// PresignUploadPart returns a short-lived PUT URL for one multipart part.
func (s *S3) PresignUploadPart(key, uploadID string, partNumber int32, ttl time.Duration) (string, error) {
	if uploadID == "" || partNumber < 1 {
		return "", fmt.Errorf("invalid multipart part request")
	}
	if uploadID == "" || partNumber < 1 {
		return "", fmt.Errorf("invalid multipart part request")
	}
	ctx := context.Background()
	creds, err := s.credentials(ctx)
	if err != nil {
		return "", err
	}
	return s.presignQueryWith(ctx, http.MethodPut, key, url.Values{
		"uploadId":   {uploadID},
		"partNumber": {fmt.Sprintf("%d", partNumber)},
	}, ttl, creds)
}

func (s *S3) presignQuery(ctx context.Context, method, key string, extra url.Values, ttl time.Duration) (string, error) {
	creds, err := s.credentials(ctx)
	if err != nil {
		return "", err
	}
	return s.presignQueryWith(ctx, method, key, extra, ttl, creds)
}

func (s *S3) presignQueryWith(_ context.Context, method, key string, extra url.Values, ttl time.Duration, creds s3Credentials) (string, error) {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	now := s.now()
	amzDate := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	_, path, host := s.objectURL(key)
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", day, s.Region)
	params := url.Values{}
	for k, values := range extra {
		for _, v := range values {
			params.Add(k, v)
		}
	}
	params.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	params.Set("X-Amz-Credential", creds.AccessKey+"/"+scope)
	params.Set("X-Amz-Date", amzDate)
	params.Set("X-Amz-Expires", fmt.Sprintf("%d", int(ttl.Seconds())))
	params.Set("X-Amz-SignedHeaders", "host")
	if creds.SessionToken != "" {
		params.Set("X-Amz-Security-Token", creds.SessionToken)
	}
	canonicalQuery := canonicalQuery(params)
	canonicalRequest := strings.Join([]string{
		method,
		path,
		canonicalQuery,
		"host:" + host + "\n",
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")
	sig := hex.EncodeToString(hmacSHA256(s.signingKey(creds.SecretKey, day), stringToSign))
	base := strings.TrimRight(s.Endpoint, "/")
	return base + path + "?" + canonicalQuery + "&X-Amz-Signature=" + sig, nil
}

// CreateMultipartUpload starts a multipart upload and returns its upload id.
func (s *S3) CreateMultipartUpload(ctx context.Context, key string) (string, error) {
	resp, err := s.request(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, nil, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", s3Error(resp, body)
	}
	var out struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode multipart initiation: %w", err)
	}
	if out.UploadID == "" {
		return "", fmt.Errorf("object store returned no multipart upload id")
	}
	return out.UploadID, nil
}

// CompleteMultipartUpload finishes a multipart upload.
func (s *S3) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []UploadedPart) error {
	if uploadID == "" || len(parts) == 0 {
		return fmt.Errorf("multipart completion requires an upload id and parts")
	}
	type xmlPart struct {
		PartNumber    int32  `xml:"PartNumber"`
		ETag          string `xml:"ETag"`
		ChecksumCRC32 string `xml:"ChecksumCRC32,omitempty"`
	}
	payload := struct {
		XMLName xml.Name  `xml:"CompleteMultipartUpload"`
		Parts   []xmlPart `xml:"Part"`
	}{XMLName: xml.Name{Local: "CompleteMultipartUpload"}}
	for _, part := range parts {
		payload.Parts = append(payload.Parts, xmlPart{PartNumber: part.PartNumber, ETag: part.ETag, ChecksumCRC32: part.ChecksumCRC32})
	}
	body, err := xml.Marshal(payload)
	if err != nil {
		return err
	}
	resp, err := s.request(ctx, http.MethodPost, key, url.Values{"uploadId": {uploadID}}, body, map[string]string{"Content-Type": "application/xml"})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return s3Error(resp, raw)
	}
	return nil
}

// AbortMultipartUpload drops a multipart upload and its parts.
func (s *S3) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	if uploadID == "" {
		return nil
	}
	resp, err := s.request(ctx, http.MethodDelete, key, url.Values{"uploadId": {uploadID}}, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return s3Error(resp, raw)
	}
	return nil
}

func canonicalQuery(values url.Values) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		vals := append([]string(nil), values[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, awsEscape(k)+"="+awsEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

func awsEscape(s string) string {
	escaped := url.QueryEscape(s)
	escaped = strings.ReplaceAll(escaped, "+", "%20")
	escaped = strings.ReplaceAll(escaped, "%7E", "~")
	return escaped
}

func (s *S3) request(ctx context.Context, method, key string, query url.Values, body []byte, headers map[string]string) (*http.Response, error) {
	creds, err := s.credentials(ctx)
	if err != nil {
		return nil, err
	}
	rawURL, path, host := s.objectURL(key)
	if len(query) > 0 {
		rawURL += "?" + canonicalQuery(query)
	}
	now := s.now()
	amzDate := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	payloadHash := sha256Hex(body)
	if method == http.MethodGet || method == http.MethodHead || method == http.MethodDelete {
		if body == nil {
			payloadHash = sha256Hex(nil)
		}
	}
	headerValues := map[string]string{
		"host":                 host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if creds.SessionToken != "" {
		headerValues["x-amz-security-token"] = creds.SessionToken
	}
	headerNames := make([]string, 0, len(headerValues))
	for name := range headerValues {
		headerNames = append(headerNames, name)
	}
	sort.Strings(headerNames)
	var canonicalHeaderBuilder strings.Builder
	for _, name := range headerNames {
		canonicalHeaderBuilder.WriteString(name)
		canonicalHeaderBuilder.WriteString(":")
		canonicalHeaderBuilder.WriteString(headerValues[name])
		canonicalHeaderBuilder.WriteString("\n")
	}
	canonicalHeaders := canonicalHeaderBuilder.String()
	signedHeaders := strings.Join(headerNames, ";")
	canonicalQueryStr := ""
	if len(query) > 0 {
		canonicalQueryStr = canonicalQuery(query)
	}
	canonicalRequest := strings.Join([]string{
		method, path, canonicalQueryStr, canonicalHeaders, signedHeaders, payloadHash,
	}, "\n")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", day, s.Region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256", amzDate, scope, sha256Hex([]byte(canonicalRequest)),
	}, "\n")
	sig := hex.EncodeToString(hmacSHA256(s.signingKey(creds.SecretKey, day), stringToSign))
	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		creds.AccessKey, scope, signedHeaders, sig)

	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
	if err != nil {
		return nil, err
	}
	req.Host = host
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)
	if creds.SessionToken != "" {
		req.Header.Set("x-amz-security-token", creds.SessionToken)
	}
	req.Header.Set("Authorization", auth)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	return client.Do(req)
}

func s3Error(resp *http.Response, body []byte) error {
	return fmt.Errorf("object store returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}

// Head asks the size of an object.
func (s *S3) Head(ctx context.Context, key string) (int64, error) {
	resp, err := s.request(ctx, http.MethodHead, key, nil, nil, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, s3Error(resp, body)
	}
	return resp.ContentLength, nil
}

// Get reads an object.
func (s *S3) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := s.request(ctx, http.MethodGet, key, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, s3Error(resp, body)
	}
	return io.ReadAll(resp.Body)
}

// IsObjectNotFound reports whether an object-store error means the key is
// missing.
func IsObjectNotFound(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "nosuchkey") || strings.Contains(text, "notfound") ||
		strings.Contains(text, "not found") || strings.Contains(text, "returned 404")
}

// Put writes an object with the server's own credentials (tests and GC).
func (s *S3) Put(ctx context.Context, key string, data []byte) error {
	resp, err := s.request(ctx, http.MethodPut, key, nil, data, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return s3Error(resp, body)
	}
	return nil
}

// Delete removes an object.
func (s *S3) Delete(ctx context.Context, key string) error {
	resp, err := s.request(ctx, http.MethodDelete, key, nil, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return s3Error(resp, body)
	}
	return nil
}

// Walk lists objects under a prefix one ListObjects page at a time and
// hands each page to fn. The page slice is reused only for the callback; the
// caller must not retain it after fn returns.
func (s *S3) Walk(ctx context.Context, prefix string, fn func(objects []ListedObject) error) error {
	token := ""
	for {
		q := url.Values{}
		q.Set("list-type", "2")
		if prefix != "" {
			q.Set("prefix", prefix)
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := s.request(ctx, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return s3Error(resp, body)
		}
		var out struct {
			Contents []struct {
				Key          string `xml:"Key"`
				LastModified string `xml:"LastModified"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		err = xml.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if err != nil {
			return err
		}
		if len(out.Contents) > 0 {
			objects := make([]ListedObject, len(out.Contents))
			for i, c := range out.Contents {
				modified, err := time.Parse(time.RFC3339Nano, c.LastModified)
				if err != nil {
					return fmt.Errorf("parse LastModified of %q: %w", c.Key, err)
				}
				objects[i] = ListedObject{Key: c.Key, LastModified: modified}
			}
			if err := fn(objects); err != nil {
				return err
			}
		}
		if !out.IsTruncated {
			return nil
		}
		if out.NextContinuationToken == "" || out.NextContinuationToken == token {
			return fmt.Errorf("object store returned a truncated listing without a next continuation token")
		}
		token = out.NextContinuationToken
	}
}
