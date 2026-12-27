package uploads

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type Part struct {
	Number int
	ETag   string
	Size   int64
}

type Store interface {
	CreateMultipart(context.Context, string) (string, error)
	PutPart(context.Context, string, string, int, io.Reader, int64) (string, error)
	ListParts(context.Context, string, string) ([]Part, error)
	Complete(context.Context, string, string, []Part) error
	Abort(context.Context, string, string) error
	DeleteObject(context.Context, string) error
	// ObjectSize is the size of a stored object, or ok false if there is none.
	ObjectSize(context.Context, string) (size int64, ok bool, err error)
	PresignGet(string, time.Duration) (string, time.Time, error)
}

// ErrNotFound means that the store has no such upload or object. A multipart
// upload is gone once it is completed or aborted.
var ErrNotFound = errors.New("not found in the store")

// S3 implements the small multipart API used by this service. It uses
// path-style addressing so it works with MinIO as well as AWS S3.
type S3 struct {
	Endpoint, Region, Bucket, AccessKey, SecretKey string
	Client                                         *http.Client
}

func NewS3(endpoint, region, bucket, access, secret string) *S3 {
	return &S3{strings.TrimRight(endpoint, "/"), region, bucket, access, secret, &http.Client{Timeout: 2 * time.Minute}}
}

func shaHex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func hmac256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(s))
	return m.Sum(nil)
}
func (s *S3) objectURL(key string) (*url.URL, error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, err
	}
	escaped := strings.TrimRight(u.EscapedPath(), "/") + "/" + url.PathEscape(s.Bucket) + "/" + escapeKey(key)
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return nil, err
	}
	u.Path, u.RawPath = decoded, escaped
	return u, nil
}
func escapeKey(k string) string {
	parts := strings.Split(k, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func (s *S3) request(ctx context.Context, method, key, query string, body []byte, extra http.Header) (*http.Response, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return nil, err
	}
	u.RawQuery = query
	payload := shaHex(body)
	now := time.Now().UTC()
	stamp := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if extra != nil {
		req.Header = extra.Clone()
	}
	req.Header.Set("x-amz-content-sha256", payload)
	req.Header.Set("x-amz-date", stamp)
	canonHeaders := "host:" + u.Host + "\n" + "x-amz-content-sha256:" + payload + "\n" + "x-amz-date:" + stamp + "\n"
	signed := "host;x-amz-content-sha256;x-amz-date"
	canonical := method + "\n" + u.EscapedPath() + "\n" + query + "\n" + canonHeaders + "\n" + signed + "\n" + payload
	ch := shaHex([]byte(canonical))
	scope := date + "/" + s.Region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + ch
	kDate := hmac256([]byte("AWS4"+s.SecretKey), date)
	kRegion := hmac256(kDate, s.Region)
	kService := hmac256(kRegion, "s3")
	kSigning := hmac256(kService, "aws4_request")
	sig := hex.EncodeToString(hmac256(kSigning, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		err := fmt.Errorf("S3 %s: %s", resp.Status, strings.TrimSpace(string(msg)))
		if resp.StatusCode == http.StatusNotFound {
			err = fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return nil, err
	}
	return resp, nil
}

func (s *S3) CreateMultipart(ctx context.Context, key string) (string, error) {
	r, e := s.request(ctx, "POST", key, "uploads=", nil, nil)
	if e != nil {
		return "", e
	}
	defer r.Body.Close()
	var x struct {
		UploadID string `xml:"UploadId"`
	}
	e = xml.NewDecoder(r.Body).Decode(&x)
	return x.UploadID, e
}
func (s *S3) PutPart(ctx context.Context, key, id string, n int, body io.Reader, size int64) (string, error) {
	b, e := io.ReadAll(io.LimitReader(body, size+1))
	if e != nil {
		return "", e
	}
	if int64(len(b)) != size {
		return "", fmt.Errorf("part length changed while reading")
	}
	q := url.Values{"partNumber": {fmt.Sprint(n)}, "uploadId": {id}}.Encode()
	r, e := s.request(ctx, "PUT", key, q, b, nil)
	if e != nil {
		return "", e
	}
	defer r.Body.Close()
	return strings.Trim(r.Header.Get("ETag"), "\""), nil
}

// ListParts reads every page; S3 returns at most 1000 parts in one.
func (s *S3) ListParts(ctx context.Context, key, id string) ([]Part, error) {
	var out []Part
	marker := ""
	for {
		q := url.Values{"uploadId": {id}}
		if marker != "" {
			q.Set("part-number-marker", marker)
		}
		r, e := s.request(ctx, "GET", key, q.Encode(), nil, nil)
		if e != nil {
			return nil, e
		}
		var x struct {
			Parts []struct {
				Number int    `xml:"PartNumber"`
				ETag   string `xml:"ETag"`
				Size   int64  `xml:"Size"`
			} `xml:"Part"`
			IsTruncated bool   `xml:"IsTruncated"`
			Next        string `xml:"NextPartNumberMarker"`
		}
		e = xml.NewDecoder(r.Body).Decode(&x)
		r.Body.Close()
		if e != nil {
			return nil, e
		}
		for _, p := range x.Parts {
			out = append(out, Part{p.Number, strings.Trim(p.ETag, "\""), p.Size})
		}
		if !x.IsTruncated {
			return out, nil
		}
		if x.Next == "" || x.Next == marker {
			return nil, fmt.Errorf("S3 ListParts: truncated without a new marker")
		}
		marker = x.Next
	}
}
func (s *S3) Complete(ctx context.Context, key, id string, parts []Part) error {
	sort.Slice(parts, func(i, j int) bool { return parts[i].Number < parts[j].Number })
	var b strings.Builder
	b.WriteString("<CompleteMultipartUpload>")
	for _, p := range parts {
		fmt.Fprintf(&b, "<Part><PartNumber>%d</PartNumber><ETag>\"%s\"</ETag></Part>", p.Number, p.ETag)
	}
	b.WriteString("</CompleteMultipartUpload>")
	q := url.Values{"uploadId": {id}}.Encode()
	r, e := s.request(ctx, "POST", key, q, []byte(b.String()), http.Header{"Content-Type": []string{"application/xml"}})
	if e != nil {
		return e
	}
	defer r.Body.Close()
	// S3 can answer 200 and report the failure in the body.
	var x struct {
		XMLName xml.Name
		Code    string `xml:"Code"`
	}
	if e := xml.NewDecoder(r.Body).Decode(&x); e != nil {
		return fmt.Errorf("S3 CompleteMultipartUpload: %w", e)
	}
	if x.XMLName.Local != "CompleteMultipartUploadResult" {
		return fmt.Errorf("S3 CompleteMultipartUpload: %s %s", x.XMLName.Local, x.Code)
	}
	return nil
}
func (s *S3) Abort(ctx context.Context, key, id string) error {
	q := url.Values{"uploadId": {id}}.Encode()
	r, e := s.request(ctx, "DELETE", key, q, nil, nil)
	if e == nil {
		r.Body.Close()
	}
	return e
}

// DeleteObject removes a completed upload's object. S3 DELETE is idempotent
// for an absent key, so repeated upload DELETE requests remain safe.
func (s *S3) DeleteObject(ctx context.Context, key string) error {
	r, err := s.request(ctx, "DELETE", key, "", nil, nil)
	if err != nil {
		return err
	}
	return r.Body.Close()
}

func (s *S3) ObjectSize(ctx context.Context, key string) (int64, bool, error) {
	r, err := s.request(ctx, "HEAD", key, "", nil, nil)
	if errors.Is(err, ErrNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return r.ContentLength, true, r.Body.Close()
}

func (s *S3) PresignGet(key string, ttl time.Duration) (string, time.Time, error) {
	u, e := s.objectURL(key)
	if e != nil {
		return "", time.Time{}, e
	}
	now := time.Now().UTC()
	expires := now.Add(ttl)
	date := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	scope := day + "/" + s.Region + "/s3/aws4_request"
	q := url.Values{"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Credential": {s.AccessKey + "/" + scope}, "X-Amz-Date": {date}, "X-Amz-Expires": {fmt.Sprint(int(ttl.Seconds()))}, "X-Amz-SignedHeaders": {"host"}}
	canonical := "GET\n" + u.EscapedPath() + "\n" + q.Encode() + "\nhost:" + u.Host + "\n\nhost\nUNSIGNED-PAYLOAD"
	toSign := "AWS4-HMAC-SHA256\n" + date + "\n" + scope + "\n" + shaHex([]byte(canonical))
	kd := hmac256([]byte("AWS4"+s.SecretKey), day)
	kr := hmac256(kd, s.Region)
	ks := hmac256(kr, "s3")
	sig := hex.EncodeToString(hmac256(hmac256(ks, "aws4_request"), toSign))
	q.Set("X-Amz-Signature", sig)
	u.RawQuery = q.Encode()
	return u.String(), expires, nil
}
