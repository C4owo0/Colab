package r2

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSignGetAtDeterministicAndRFC3986(t *testing.T) {
	p, err := NewPresigner(
		"https://acct123.r2.cloudflarestorage.com",
		"vault-previews",
		"AKIAEXAMPLE",
		"SECRETEXAMPLEKEY",
		15*time.Minute,
	)
	if err != nil {
		t.Fatalf("NewPresigner: %v", err)
	}

	ts := time.Date(2025, 3, 15, 10, 20, 30, 0, time.UTC)
	u1 := p.SignGetAt("media/abc-123/scene 01 (4k).webp", ts, 900*time.Second)
	u2 := p.SignGetAt("media/abc-123/scene 01 (4k).webp", ts, 900*time.Second)
	if u1 != u2 {
		t.Fatalf("expected deterministic URL:\n%s\nvs\n%s", u1, u2)
	}

	parsed, err := url.Parse(u1)
	if err != nil {
		t.Fatalf("parse signed URL: %v", err)
	}
	if parsed.Host != "acct123.r2.cloudflarestorage.com" {
		t.Fatalf("unexpected host: %s", parsed.Host)
	}
	if !strings.Contains(parsed.EscapedPath(), "/vault-previews/media/abc-123/scene%2001%20%284k%29.webp") {
		t.Fatalf("expected strict RFC3986 path encoding, got: %s", parsed.EscapedPath())
	}

	q := parsed.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("missing algorithm: %v", q)
	}
	if q.Get("X-Amz-Credential") != "AKIAEXAMPLE/20250315/auto/s3/aws4_request" {
		t.Fatalf("unexpected credential: %s", q.Get("X-Amz-Credential"))
	}
	if q.Get("X-Amz-Date") != "20250315T102030Z" {
		t.Fatalf("unexpected date: %s", q.Get("X-Amz-Date"))
	}
	if q.Get("X-Amz-Expires") != "900" {
		t.Fatalf("unexpected expires: %s", q.Get("X-Amz-Expires"))
	}
	if len(q.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("expected 64-hex signature, got %q", q.Get("X-Amz-Signature"))
	}
}

func TestPresignCacheReusesUntilExpiryBuffer(t *testing.T) {
	p, err := NewPresigner("https://acct.r2.cloudflarestorage.com", "bkt", "AK", "SK", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	p.nowFn = func() time.Time { return now }

	first := p.PresignGet("media/1/thumb.webp")
	now = now.Add(5 * time.Minute)
	second := p.PresignGet("media/1/thumb.webp")
	if first != second {
		t.Fatalf("expected cached presigned URL before buffer window")
	}

	// Within 60s of expiry -> must re-sign!
	now = now.Add(4*time.Minute + 30*time.Second)
	third := p.PresignGet("media/1/thumb.webp")
	if third == first {
		t.Fatalf("expected freshly signed URL once inside 60s expiry buffer")
	}
	if p.PresignGet("") != "" {
		t.Fatalf("empty key should return empty URL")
	}

	// Endpoint mistakenly containing trailing bucket path must not double-prefix bucket in canonical URI.
	p2, err := NewPresigner("https://acct.r2.cloudflarestorage.com/bkt", "bkt", "AK", "SK", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p2.nowFn = func() time.Time { return now }
	u1 := p2.PresignGet("media/1/thumb.webp")
	if strings.Contains(u1, "/bkt/bkt/") {
		t.Fatalf("endpoint path caused duplicate bucket segment: %s", u1)
	}
	// With 60s minimum TTL, buffer is capped at ttl/4 (15s) so immediate reuse still hits cache.
	now = now.Add(10 * time.Second)
	if p2.PresignGet("media/1/thumb.webp") != u1 {
		t.Fatalf("expected cache hit at +10s for 60s TTL")
	}
}
