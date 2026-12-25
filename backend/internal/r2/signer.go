package r2

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type cachedURL struct {
	url       string
	expiresAt time.Time
}

// Presigner signs short-lived AWS SigV4 GET URLs for a private Cloudflare R2 bucket.
type Presigner struct {
	endpoint        string
	host            string
	bucket          string
	accessKeyID     string
	secretAccessKey string
	region          string
	ttl             time.Duration
	nowFn           func() time.Time

	mu    sync.RWMutex
	cache map[string]cachedURL
}

func NewPresigner(endpoint, bucket, accessKeyID, secretAccessKey string, ttl time.Duration) (*Presigner, error) {
	u, err := url.Parse(strings.TrimRight(endpoint, "/"))
	if err != nil {
		return nil, fmt.Errorf("invalid R2 endpoint: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("R2 endpoint missing host: %q", endpoint)
	}
	scheme := u.Scheme
	if scheme == "" {
		scheme = "https"
	}
	baseEndpoint := scheme + "://" + u.Host
	if ttl < time.Minute {
		ttl = time.Minute
	}
	if ttl > 7*24*time.Hour {
		ttl = 7 * 24 * time.Hour
	}
	return &Presigner{
		endpoint:        baseEndpoint,
		host:            u.Host,
		bucket:          bucket,
		accessKeyID:     accessKeyID,
		secretAccessKey: secretAccessKey,
		region:          "auto",
		ttl:             ttl,
		nowFn:           time.Now,
		cache:           make(map[string]cachedURL),
	}, nil
}

// PresignGet returns a cached or newly signed GET URL for an R2 object key.
// Returns "" if key is empty.
func (p *Presigner) PresignGet(objectKey string) string {
	if p == nil || objectKey == "" {
		return ""
	}
	key := strings.TrimLeft(objectKey, "/")
	if key == "" {
		return ""
	}

	now := p.nowFn().UTC()
	buf := 60 * time.Second
	if quarter := p.ttl / 4; quarter < buf {
		buf = quarter
	}
	p.mu.RLock()
	if c, ok := p.cache[key]; ok && now.Add(buf).Before(c.expiresAt) {
		p.mu.RUnlock()
		return c.url
	}
	p.mu.RUnlock()

	signed := p.SignGetAt(key, now, p.ttl)

	p.mu.Lock()
	if len(p.cache) > 50000 {
		// Prevent unbounded growth on giant libraries.
		for k, v := range p.cache {
			if now.After(v.expiresAt) {
				delete(p.cache, k)
			}
		}
		if len(p.cache) > 50000 {
			p.cache = make(map[string]cachedURL)
		}
	}
	p.cache[key] = cachedURL{url: signed, expiresAt: now.Add(p.ttl)}
	p.mu.Unlock()

	return signed
}

// SignGetAt generates a deterministic AWS SigV4 presigned GET URL at the given UTC timestamp.
func (p *Presigner) SignGetAt(objectKey string, at time.Time, ttl time.Duration) string {
	at = at.UTC()
	dateStamp := at.Format("20060102")
	amzDate := at.Format("20060102T150405Z")
	expiresSec := int64(ttl.Seconds())
	if expiresSec < 1 {
		expiresSec = 60
	}

	canonicalURI := "/" + encodePathSegment(p.bucket) + "/" + encodeObjectPath(objectKey)
	credentialScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, p.region)
	credential := p.accessKeyID + "/" + credentialScope

	queryPairs := [][2]string{
		{"X-Amz-Algorithm", "AWS4-HMAC-SHA256"},
		{"X-Amz-Credential", credential},
		{"X-Amz-Date", amzDate},
		{"X-Amz-Expires", strconv.FormatInt(expiresSec, 10)},
		{"X-Amz-SignedHeaders", "host"},
	}
	sort.Slice(queryPairs, func(i, j int) bool {
		return queryPairs[i][0] < queryPairs[j][0]
	})

	var qParts []string
	for _, kv := range queryPairs {
		qParts = append(qParts, awsPercentEncode(kv[0])+"="+awsPercentEncode(kv[1]))
	}
	canonicalQuery := strings.Join(qParts, "&")

	canonicalHeaders := "host:" + p.host + "\n"
	signedHeaders := "host"
	payloadHash := "UNSIGNED-PAYLOAD"

	canonicalRequest := strings.Join([]string{
		"GET",
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256Hex(canonicalRequest),
	}, "\n")

	signingKey := deriveSigningKey(p.secretAccessKey, dateStamp, p.region, "s3")
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	return p.endpoint + canonicalURI + "?" + canonicalQuery + "&X-Amz-Signature=" + signature
}

func deriveSigningKey(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func encodeObjectPath(key string) string {
	key = strings.TrimLeft(key, "/")
	parts := strings.Split(key, "/")
	for i, seg := range parts {
		parts[i] = encodePathSegment(seg)
	}
	return strings.Join(parts, "/")
}

func encodePathSegment(s string) string {
	return awsPercentEncode(s)
}

// awsPercentEncode implements strict RFC 3986 encoding required by SigV4.
func awsPercentEncode(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
