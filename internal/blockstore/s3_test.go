package blockstore

import (
	"strings"
	"testing"
	"time"
)

func TestParseRepositoryShapes(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "access")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_ENDPOINT_URL_S3", "http://127.0.0.1:7070")
	t.Setenv("AWS_ENDPOINT_URL", "")

	cfg, err := ParseRepository("s3://blocks")
	if err != nil {
		t.Fatalf("parse s3: %v", err)
	}
	if cfg.Bucket != "blocks" || cfg.Endpoint != "http://127.0.0.1:7070" ||
		cfg.Region != "us-east-1" || cfg.AccessKey != "access" || cfg.SecretKey != "secret" {
		t.Fatalf("s3 config = %+v", cfg)
	}

	cfg, err = ParseRepository("http://127.0.0.1:7070/tnt-blocks")
	if err != nil {
		t.Fatalf("parse http: %v", err)
	}
	if cfg.Bucket != "tnt-blocks" || cfg.Endpoint != "http://127.0.0.1:7070" {
		t.Fatalf("http config = %+v", cfg)
	}

	if _, err := ParseRepository("http://127.0.0.1:7070"); err == nil {
		t.Fatal("repository without a bucket was accepted")
	}
}

func TestNewS3UsesVirtualHostForOSS(t *testing.T) {
	s := NewS3(RepositoryConfig{
		Endpoint: "https://oss-cn-hangzhou.aliyuncs.com", Bucket: "tnt-blocks",
		Region: "cn-hangzhou", AccessKey: "access", SecretKey: "secret",
	})
	if !s.VirtualHost || s.Endpoint != "https://tnt-blocks.oss-cn-hangzhou.aliyuncs.com" {
		t.Fatalf("OSS store = %+v", s)
	}
	s.Now = func() time.Time { return time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC) }
	url, err := s.PresignGet("blocks/tkt_1/a.manifest", time.Minute)
	if err != nil {
		t.Fatalf("presign: %v", err)
	}
	if !strings.HasPrefix(url, "https://tnt-blocks.oss-cn-hangzhou.aliyuncs.com/blocks/tkt_1/a.manifest?") {
		t.Fatalf("presigned URL = %q", url)
	}
	if strings.Contains(url, "tnt-blocks/blocks/") {
		t.Fatalf("presigned URL duplicated the bucket: %q", url)
	}
}

func TestPresignGetCarriesSignature(t *testing.T) {
	s := NewS3(RepositoryConfig{
		Endpoint: "http://127.0.0.1:7070", Bucket: "blocks",
		Region: "us-east-1", AccessKey: "access", SecretKey: "secret",
	})
	s.Now = func() time.Time { return time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC) }
	url, err := s.PresignGet("blocks/tkt_1/a.manifest", time.Minute)
	if err != nil {
		t.Fatalf("presign: %v", err)
	}
	for _, want := range []string{
		"http://127.0.0.1:7070/blocks/blocks/tkt_1/a.manifest?",
		"X-Amz-Algorithm=AWS4-HMAC-SHA256",
		"X-Amz-Credential=access%2F20261215%2Fus-east-1%2Fs3%2Faws4_request",
		"X-Amz-Expires=60",
		"X-Amz-SignedHeaders=host",
		"X-Amz-Signature=",
	} {
		if !strings.Contains(url, want) {
			t.Fatalf("presigned URL %q misses %q", url, want)
		}
	}
}
