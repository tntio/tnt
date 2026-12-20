package blockstore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// imdsCredentials fetches short-lived credentials from the EC2 instance
// metadata service using IMDSv2. The credentials are cached until shortly
// before they expire, then fetched again.
type imdsCredentials struct {
	base   string
	client *http.Client
	now    func() time.Time

	mu     sync.Mutex
	cached imdsCredentialValue
}

type imdsCredentialValue struct {
	s3Credentials
	expiresAt time.Time
}

type imdsCredentialDocument struct {
	Code            string `json:"Code"`
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string `json:"SecretAccessKey"`
	Token           string `json:"Token"`
	Expiration      string `json:"Expiration"`
}

func newIMDSCredentials() *imdsCredentials {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("AWS_EC2_METADATA_SERVICE_ENDPOINT")), "/")
	if base == "" {
		base = "http://169.254.169.254"
	}
	return &imdsCredentials{
		base:   base,
		client: &http.Client{Timeout: 2 * time.Second},
		now:    time.Now,
	}
}

func (p *imdsCredentials) credentials(ctx context.Context) (s3Credentials, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	if p.cached.AccessKey != "" && now.Add(10*time.Minute).Before(p.cached.expiresAt) {
		return p.cached.s3Credentials, nil
	}

	token, err := p.fetchToken(ctx)
	if err != nil {
		return s3Credentials{}, err
	}
	role, err := p.fetchRole(ctx, token)
	if err != nil {
		return s3Credentials{}, err
	}
	doc, err := p.fetchCredentials(ctx, token, role)
	if err != nil {
		return s3Credentials{}, err
	}
	expiresAt, err := time.Parse(time.RFC3339, strings.TrimSpace(doc.Expiration))
	if err != nil {
		return s3Credentials{}, fmt.Errorf("parse instance role credential expiry: %w", err)
	}
	value := imdsCredentialValue{
		s3Credentials: s3Credentials{
			AccessKey:    strings.TrimSpace(doc.AccessKeyID),
			SecretKey:    strings.TrimSpace(doc.SecretAccessKey),
			SessionToken: strings.TrimSpace(doc.Token),
		},
		expiresAt: expiresAt,
	}
	if value.AccessKey == "" || value.SecretKey == "" || value.SessionToken == "" {
		return s3Credentials{}, fmt.Errorf("instance role returned incomplete credentials")
	}
	p.cached = value
	return value.s3Credentials, nil
}

func (p *imdsCredentials) fetchToken(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, p.base+"/latest/api/token", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "21600")
	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch instance metadata token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", fmt.Errorf("read instance metadata token: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch instance metadata token: status %d", resp.StatusCode)
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", fmt.Errorf("instance metadata returned an empty token")
	}
	return token, nil
}

func (p *imdsCredentials) fetchRole(ctx context.Context, token string) (string, error) {
	body, err := p.metadataGet(ctx, token, "/latest/meta-data/iam/security-credentials/")
	if err != nil {
		return "", err
	}
	role := strings.TrimSpace(string(body))
	if i := strings.IndexByte(role, '\n'); i >= 0 {
		role = strings.TrimSpace(role[:i])
	}
	if role == "" {
		return "", fmt.Errorf("instance metadata returned no IAM role")
	}
	return role, nil
}

func (p *imdsCredentials) fetchCredentials(ctx context.Context, token, role string) (imdsCredentialDocument, error) {
	path := "/latest/meta-data/iam/security-credentials/" + url.PathEscape(role)
	body, err := p.metadataGet(ctx, token, path)
	if err != nil {
		return imdsCredentialDocument{}, err
	}
	var doc imdsCredentialDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return imdsCredentialDocument{}, fmt.Errorf("decode instance role credentials: %w", err)
	}
	if doc.Code != "" && doc.Code != "Success" {
		return imdsCredentialDocument{}, fmt.Errorf("instance role credentials: %s", doc.Code)
	}
	return doc, nil
}

func (p *imdsCredentials) metadataGet(ctx context.Context, token, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-aws-ec2-metadata-token", token)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch instance metadata %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read instance metadata %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch instance metadata %s: status %d", path, resp.StatusCode)
	}
	return body, nil
}
