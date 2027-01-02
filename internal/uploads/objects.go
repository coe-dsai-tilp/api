package uploads

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// What the worker needs of a bucket: whole objects, and all below a prefix. Each call is
// tried again after a fault of the network or the store.

// Object is one entry of List.
type Object struct {
	Key  string `xml:"Key"`
	Size int64  `xml:"Size"`
}

// Meta is what the store says with an object when someone reads it.
type Meta struct {
	ContentType, CacheControl string
}

func (m Meta) header() http.Header {
	h := http.Header{"Content-Type": {m.ContentType}}
	if m.CacheControl != "" {
		h.Set("Cache-Control", m.CacheControl)
	}
	return h
}

// Opener returns the bytes of an object from their start.
type Opener func() (io.ReadCloser, error)

const (
	tries = 4
	// chunk is how much Read asks for at a time, so that no request takes long.
	chunk = 16 << 20
	// slowest is the least that a connection to the store must do, in bytes each second
	// _(assumed)_.
	slowest = 1 << 20
)

// pause is how long again waits after the first try. Then four times longer each time.
var pause = 200 * time.Millisecond

// long is for bodies of any size. Their context has the limit.
var long = &http.Client{}

// again calls f until it works, or trying again is no use.
func again(ctx context.Context, f func() error) error {
	wait := pause
	for try := 1; ; try++ {
		err := f()
		var s *StatusError
		refused := errors.As(err, &s) && s.Status < 500 && s.Status != http.StatusTooManyRequests && s.Status != http.StatusRequestTimeout
		if err == nil || refused || try == tries || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		wait *= 4
	}
}

// Read writes the object to w. It must have size bytes. ErrNotFound if it is not there.
func (s *S3) Read(ctx context.Context, key string, size int64, w io.Writer) error {
	for at := int64(0); at < size; at += chunk {
		n := min(chunk, size-at)
		var part []byte
		err := again(ctx, func() error {
			r, err := s.request(ctx, "GET", key, "", nil, http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", at, at+n-1)}})
			if err != nil {
				return err
			}
			defer r.Body.Close()
			if r.StatusCode != http.StatusPartialContent && (at > 0 || n < size) {
				return errors.New("S3: the store does not send parts of an object")
			}
			part, err = io.ReadAll(io.LimitReader(r.Body, n+1))
			if err == nil && int64(len(part)) != n {
				err = fmt.Errorf("S3: got %d bytes from %d on, wanted %d", len(part), at, n)
			}
			return err
		})
		if err != nil {
			return err
		}
		if _, err := w.Write(part); err != nil {
			return err
		}
	}
	return nil
}

// Put stores what open returns, size bytes with this SHA-256. open is called for each try.
// It takes one request, so the object can have 5 GB at most.
func (s *S3) Put(ctx context.Context, key string, size int64, sha256 string, meta Meta, open Opener) error {
	return again(ctx, func() error {
		ctx, cancel := context.WithTimeout(ctx, time.Minute+time.Duration(size/slowest)*time.Second)
		defer cancel()
		f, err := open()
		if err != nil {
			return err
		}
		defer f.Close()
		r, err := s.send(ctx, long, "PUT", key, "", f, size, sha256, meta.header())
		if err != nil {
			return err
		}
		return r.Body.Close()
	})
}

// Copy copies an object inside of the bucket. The bytes do not come through here.
func (s *S3) Copy(ctx context.Context, from, to string, meta Meta) error {
	h := meta.header()
	h.Set("x-amz-copy-source", "/"+s.Bucket+"/"+EscapeKey(from))
	h.Set("x-amz-metadata-directive", "REPLACE")
	return again(ctx, func() error {
		// A large object takes a while, and nothing comes meanwhile.
		ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		defer cancel()
		r, err := s.send(ctx, long, "PUT", to, "", http.NoBody, 0, shaHex(nil), h)
		if err != nil {
			return err
		}
		defer r.Body.Close()
		// S3 can answer 200 and report the failure in the body.
		var x struct {
			XMLName xml.Name
			Code    string `xml:"Code"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&x); err != nil {
			return fmt.Errorf("S3 CopyObject: %w", err)
		}
		if x.XMLName.Local != "CopyObjectResult" {
			return fmt.Errorf("S3 CopyObject: %s %s", x.XMLName.Local, x.Code)
		}
		return nil
	})
}

// List returns all objects whose key begins with prefix.
func (s *S3) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}, "encoding-type": {"url"}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		var x struct {
			XMLName   xml.Name
			Objects   []Object `xml:"Contents"`
			Encoding  string   `xml:"EncodingType"`
			Truncated bool     `xml:"IsTruncated"`
			Next      string   `xml:"NextContinuationToken"`
		}
		err := again(ctx, func() error {
			r, err := s.request(ctx, "GET", "", q.Encode(), nil, nil)
			if err != nil {
				return err
			}
			defer r.Body.Close()
			x.Objects, x.Truncated, x.Next, x.Encoding = nil, false, "", ""
			if err := xml.NewDecoder(r.Body).Decode(&x); err != nil {
				return fmt.Errorf("S3 ListObjectsV2: %w", err)
			}
			if x.XMLName.Local != "ListBucketResult" {
				return fmt.Errorf("S3 ListObjectsV2: %s", x.XMLName.Local)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		for _, o := range x.Objects {
			if x.Encoding == "url" {
				if o.Key, err = url.QueryUnescape(o.Key); err != nil {
					return nil, err
				}
			}
			if !strings.HasPrefix(o.Key, prefix) {
				return nil, fmt.Errorf("S3 ListObjectsV2: %q is not below %q", o.Key, prefix)
			}
			out = append(out, o)
		}
		if !x.Truncated {
			return out, nil
		}
		if x.Next == "" || x.Next == token {
			return nil, errors.New("S3 ListObjectsV2: truncated without a new token")
		}
		token = x.Next
	}
}

// Delete removes the objects. One that is not there is no error.
func (s *S3) Delete(ctx context.Context, keys []string) error {
	// The encoder would put another character into these, and the store would say that all
	// went well. So they go one by one, after the others. Package bundle lets none in.
	var odd []string
	keys = slices.DeleteFunc(slices.Clone(keys), func(k string) bool {
		if !inXML(k) {
			odd = append(odd, k)
			return true
		}
		return false
	})
	for len(keys) > 0 {
		n := min(len(keys), 1000) // the most that S3 takes
		type object struct {
			Key string
		}
		body, err := xml.Marshal(struct {
			XMLName xml.Name `xml:"Delete"`
			Quiet   bool
			Object  []object
		}{Quiet: true, Object: func() (o []object) {
			for _, k := range keys[:n] {
				o = append(o, object{k})
			}
			return o
		}()})
		if err != nil {
			return err
		}
		sum := md5.Sum(body) // S3 asks for it, against faults on the way
		h := http.Header{"Content-Type": {"application/xml"}, "Content-Md5": {base64.StdEncoding.EncodeToString(sum[:])}}
		err = again(ctx, func() error {
			r, err := s.request(ctx, "POST", "", "delete=", body, h)
			if err != nil {
				return err
			}
			defer r.Body.Close()
			var x struct {
				XMLName xml.Name
				Errors  []struct{ Key, Code string } `xml:"Error"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&x); err != nil {
				return fmt.Errorf("S3 DeleteObjects: %w", err)
			}
			if x.XMLName.Local != "DeleteResult" {
				return fmt.Errorf("S3 DeleteObjects: %s", x.XMLName.Local)
			}
			if len(x.Errors) > 0 {
				return fmt.Errorf("S3 DeleteObjects: %s of %s, the first: %s %s", strconv.Itoa(len(x.Errors)), strconv.Itoa(n), x.Errors[0].Key, x.Errors[0].Code)
			}
			return nil
		})
		if err != nil {
			return err
		}
		keys = keys[n:]
	}
	for _, k := range odd {
		if err := again(ctx, func() error { return s.DeleteObject(ctx, k) }); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// inXML says whether XML can hold the text.
func inXML(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r < ' ' && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff
	})
}
