package forum

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/web"
)

const (
	DefaultAttachmentMaxBytes int64 = 10 << 20 // 10 MiB
	AttachmentUploadTTL             = 5 * time.Minute
	AttachmentDownloadTTL           = 5 * time.Minute
)

var defaultAllowedAttachmentTypes = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/webp":      true,
	"application/pdf": true,
	"text/plain":      true,
}

// AttachmentStore abstracts short-lived signed upload/download URLs and purge
// deletion for forum attachments. Kept separate from Core's content upload store.
type AttachmentStore interface {
	PresignPut(ctx context.Context, key, contentType string, sizeBytes int64, sha256Hex string, ttl time.Duration) (url string, expiresAt time.Time, headers map[string]string, err error)
	PresignGet(ctx context.Context, key, filename, contentType string, ttl time.Duration) (url string, expiresAt time.Time, err error)
	DeleteObject(ctx context.Context, key string) error
}

// S3AttachmentStore generates AWS SigV4 path-style presigned URLs compatible
// with MinIO and AWS S3.
type S3AttachmentStore struct {
	Endpoint  string
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
	Client    *http.Client
	Now       func() time.Time
}

func NewS3AttachmentStore(endpoint, region, bucket, accessKey, secretKey string) *S3AttachmentStore {
	return &S3AttachmentStore{
		Endpoint:  strings.TrimRight(endpoint, "/"),
		Region:    region,
		Bucket:    bucket,
		AccessKey: accessKey,
		SecretKey: secretKey,
		Client:    &http.Client{Timeout: 30 * time.Second},
		Now:       time.Now,
	}
}

func (s *S3AttachmentStore) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *S3AttachmentStore) objectURL(key string) (*url.URL, error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(key, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	escaped := strings.TrimRight(u.EscapedPath(), "/") + "/" + url.PathEscape(s.Bucket) + "/" + strings.Join(parts, "/")
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return nil, err
	}
	u.Path, u.RawPath = decoded, escaped
	return u, nil
}

func (s *S3AttachmentStore) presign(method, key string, ttl time.Duration, extraQuery url.Values) (string, time.Time, error) {
	u, err := s.objectURL(key)
	if err != nil {
		return "", time.Time{}, err
	}
	now := s.now()
	expires := now.Add(ttl)
	date := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	scope := day + "/" + s.Region + "/s3/aws4_request"
	q := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {s.AccessKey + "/" + scope},
		"X-Amz-Date":          {date},
		"X-Amz-Expires":       {fmt.Sprint(int(ttl.Seconds()))},
		"X-Amz-SignedHeaders": {"host"},
	}
	for k, vs := range extraQuery {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	canonical := method + "\n" + u.EscapedPath() + "\n" + s3Query(q) + "\nhost:" + u.Host + "\n\nhost\nUNSIGNED-PAYLOAD"
	toSign := "AWS4-HMAC-SHA256\n" + date + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	kd := hmacSHA256([]byte("AWS4"+s.SecretKey), day)
	kr := hmacSHA256(kd, s.Region)
	ks := hmacSHA256(kr, "s3")
	sig := hex.EncodeToString(hmacSHA256(hmacSHA256(ks, "aws4_request"), toSign))
	q.Set("X-Amz-Signature", sig)
	u.RawQuery = s3Query(q)
	return u.String(), expires, nil
}

// s3Query writes the query as S3 signs it, with %20 for a space. url.Values writes a +
// there, and %2B for a real plus.
func s3Query(q url.Values) string { return strings.ReplaceAll(q.Encode(), "+", "%20") }

func (s *S3AttachmentStore) PresignPut(_ context.Context, key, contentType string, _ int64, _ string, ttl time.Duration) (string, time.Time, map[string]string, error) {
	u, exp, err := s.presign(http.MethodPut, key, ttl, nil)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	headers := map[string]string{"Content-Type": contentType}
	return u, exp, headers, nil
}

func (s *S3AttachmentStore) PresignGet(_ context.Context, key, filename, contentType string, ttl time.Duration) (string, time.Time, error) {
	extra := url.Values{
		// Encodes a name that is not ASCII, as headers cannot hold it.
		"response-content-disposition": {mime.FormatMediaType("attachment", map[string]string{"filename": sanitizeFilename(filename)})},
		"response-content-type":        {contentType},
	}
	return s.presign(http.MethodGet, key, ttl, extra)
}

func (s *S3AttachmentStore) DeleteObject(ctx context.Context, key string) error {
	u, err := s.objectURL(key)
	if err != nil {
		return err
	}
	now := s.now()
	stamp := now.Format("20060102T150405Z")
	day := now.Format("20060102")
	payload := sha256Hex(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-amz-content-sha256", payload)
	req.Header.Set("x-amz-date", stamp)
	canonHeaders := "host:" + u.Host + "\n" + "x-amz-content-sha256:" + payload + "\n" + "x-amz-date:" + stamp + "\n"
	signed := "host;x-amz-content-sha256;x-amz-date"
	canonical := http.MethodDelete + "\n" + u.EscapedPath() + "\n\n" + canonHeaders + "\n" + signed + "\n" + payload
	scope := day + "/" + s.Region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	kd := hmacSHA256([]byte("AWS4"+s.SecretKey), day)
	kr := hmacSHA256(kd, s.Region)
	ks := hmacSHA256(kr, "s3")
	sig := hex.EncodeToString(hmacSHA256(hmacSHA256(ks, "aws4_request"), toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("attachment delete failed: %s", resp.Status)
	}
	return nil
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(s))
	return m.Sum(nil)
}

func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r == '"' || r == '\\' || r == '\r' || r == '\n' || r < 0x20 || r == 0x7f {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return "attachment"
	}
	return b.String()
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func (s *Server) attachmentMaxBytes() int64 {
	if s.MaxAttachmentBytes > 0 {
		return s.MaxAttachmentBytes
	}
	return DefaultAttachmentMaxBytes
}

func (s *Server) allowedContentType(ct string) bool {
	if len(s.AllowedContentTypes) > 0 {
		return s.AllowedContentTypes[ct]
	}
	return defaultAllowedAttachmentTypes[ct]
}

func validAttachmentName(name string) bool {
	if len(name) < 1 || len(name) > 255 {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

type createAttachmentRequest struct {
	ReplyID     *string `json:"reply_id"`
	Reply       *string `json:"reply"` // the name in docs/forum/api.md
	Name        string  `json:"name"`
	ContentType string  `json:"content_type"`
	SizeBytes   int64   `json:"size_bytes"`
	SHA256      string  `json:"sha256"`
}

func (s *Server) createAttachment(w http.ResponseWriter, r *http.Request, tx Tx) error {
	if s.Attachments == nil {
		return web.Problem(ServiceUnavailable, "Attachment storage is not configured.")
	}
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	var req createAttachmentRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	if req.ReplyID == nil {
		req.ReplyID = req.Reply
	}
	req.Name = strings.TrimSpace(req.Name)
	req.ContentType = strings.ToLower(strings.TrimSpace(req.ContentType))
	req.SHA256 = strings.ToLower(strings.TrimSpace(req.SHA256))

	var errs []web.FieldError
	if !validAttachmentName(req.Name) {
		errs = append(errs, web.FieldError{Pointer: "/name", Message: "Name must be 1 to 255 characters without path separators."})
	}
	if !s.allowedContentType(req.ContentType) {
		errs = append(errs, web.FieldError{Pointer: "/content_type", Message: "This content type is not allowed for forum attachments."})
	}
	if req.SizeBytes <= 0 || req.SizeBytes > s.attachmentMaxBytes() {
		errs = append(errs, web.FieldError{Pointer: "/size_bytes", Message: fmt.Sprintf("Size must be between 1 and %d bytes.", s.attachmentMaxBytes())})
	}
	if !hex64.MatchString(req.SHA256) {
		errs = append(errs, web.FieldError{Pointer: "/sha256", Message: "SHA-256 must be 64 lowercase hexadecimal characters."})
	}
	if req.ReplyID != nil {
		if !isUUID(*req.ReplyID) {
			errs = append(errs, web.FieldError{Pointer: "/reply_id", Message: "Reply id must be a UUID."})
		}
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	th, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return mapDBError(err)
	}
	state := callerState(r.Context())
	if state.Caller.Suspended && (th.Type != "grievance" || th.AuthorID != state.Caller.ID) {
		return web.Problem(web.UserSuspended, "Suspended users may only attach files to their own grievances.")
	}
	if th.Status != "open" && th.Status != "in_progress" {
		return web.Problem(web.InvalidTransition, "Files can only be added while the thread is open.")
	}
	if req.ReplyID == nil {
		if th.AuthorID != state.Caller.ID {
			return web.Problem(web.Forbidden, "Only the thread author may attach files to the thread.")
		}
	} else {
		rep, err := tx.GetReply(r.Context(), *req.ReplyID)
		if err != nil {
			return mapDBError(err)
		}
		if rep.ThreadID != th.ID {
			return web.InvalidField("/reply_id", "Reply does not belong to this thread.")
		}
		if rep.AuthorID != state.Caller.ID {
			return web.Problem(web.Forbidden, "Only the reply author may attach files to the reply.")
		}
		if rep.Status != "visible" {
			return web.Problem(web.InvalidTransition, "Files cannot be added to a hidden or removed reply.")
		}
	}

	id, err := newUUIDv4()
	if err != nil {
		return err
	}
	storageKey := "forum/" + th.ID + "/" + id
	uploadURL, expiresAt, headers, err := s.Attachments.PresignPut(r.Context(), storageKey, req.ContentType, req.SizeBytes, req.SHA256, AttachmentUploadTTL)
	if err != nil {
		return web.Problem(ServiceUnavailable, "Could not prepare attachment upload.")
	}
	rec, err := tx.CreateAttachment(r.Context(), NewAttachment{
		ID:          id,
		ThreadID:    th.ID,
		ReplyID:     req.ReplyID,
		UploadedBy:  state.Caller.ID,
		Name:        req.Name,
		ContentType: req.ContentType,
		SizeBytes:   req.SizeBytes,
		StorageKey:  storageKey,
		SHA256:      req.SHA256,
	})
	if err != nil {
		return mapDBError(err)
	}

	w.Header().Set("Location", "/forum/api/v1/attachments/"+rec.ID)
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusCreated, map[string]any{
		"attachment": rec.view(nil, nil),
		"upload": map[string]any{
			"url":        uploadURL,
			"method":     http.MethodPut,
			"headers":    headers,
			"expires_at": ist.Of(expiresAt),
		},
	})
}

func (s *Server) listAttachments(w http.ResponseWriter, r *http.Request, tx Tx) error {
	ident := r.PathValue("thread")
	if !isThreadIdent(ident) {
		return web.Problem(web.NotFound, "No such thread.")
	}
	th, err := tx.GetThread(r.Context(), ident)
	if err != nil {
		return mapDBError(err)
	}
	state := callerState(r.Context())
	if state.Caller.Suspended && (th.Type != "grievance" || th.AuthorID != state.Caller.ID) {
		return web.Problem(web.UserSuspended, "Suspended users may only view attachments on their own grievances.")
	}
	recs, err := tx.ListAttachments(r.Context(), th.ID)
	if err != nil {
		return mapDBError(err)
	}
	items := make([]AttachmentView, 0, len(recs))
	for _, rec := range recs {
		items = append(items, rec.view(nil, nil))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getAttachment(w http.ResponseWriter, r *http.Request, tx Tx) error {
	id := r.PathValue("id")
	if !isUUID(id) {
		return web.Problem(web.NotFound, "No such attachment.")
	}
	rec, err := tx.GetAttachment(r.Context(), id)
	if err != nil {
		return mapDBError(err)
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		th, err := tx.GetThread(r.Context(), rec.ThreadID)
		if err != nil {
			return mapDBError(err)
		}
		if th.Type != "grievance" || th.AuthorID != state.Caller.ID {
			return web.Problem(web.UserSuspended, "Suspended users may only view attachments on their own grievances.")
		}
	}
	var dlURL *string
	var exp *time.Time
	if rec.ScanStatus == "clean" && s.Attachments != nil {
		u, expiresAt, err := s.Attachments.PresignGet(r.Context(), rec.StorageKey, rec.Name, rec.ContentType, AttachmentDownloadTTL)
		if err != nil {
			return web.Problem(ServiceUnavailable, "Could not prepare attachment download.")
		}
		dlURL = &u
		exp = &expiresAt
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, rec.view(dlURL, exp))
}

func (s *Server) downloadAttachment(w http.ResponseWriter, r *http.Request, tx Tx) error {
	if s.Attachments == nil {
		return web.Problem(ServiceUnavailable, "Attachment storage is not configured.")
	}
	id := r.PathValue("id")
	if !isUUID(id) {
		return web.Problem(web.NotFound, "No such attachment.")
	}
	rec, err := tx.GetAttachment(r.Context(), id)
	if err != nil {
		return mapDBError(err)
	}
	state := callerState(r.Context())
	if state.Caller.Suspended {
		th, err := tx.GetThread(r.Context(), rec.ThreadID)
		if err != nil {
			return mapDBError(err)
		}
		if th.Type != "grievance" || th.AuthorID != state.Caller.ID {
			return web.Problem(web.UserSuspended, "Suspended users may only download attachments on their own grievances.")
		}
	}
	switch rec.ScanStatus {
	case "pending":
		return web.Problem(web.InvalidTransition, "This attachment is still being scanned.")
	case "blocked":
		return web.Problem(web.Forbidden, "This attachment was blocked by scanning.")
	case "clean":
		u, exp, err := s.Attachments.PresignGet(r.Context(), rec.StorageKey, rec.Name, rec.ContentType, AttachmentDownloadTTL)
		if err != nil {
			return web.Problem(ServiceUnavailable, "Could not prepare attachment download.")
		}
		w.Header().Set("Cache-Control", "private, no-store")
		return web.WriteJSON(w, http.StatusOK, map[string]any{
			"id":         rec.ID,
			"name":       rec.Name,
			"url":        u,
			"expires_at": ist.Of(exp),
		})
	default:
		return web.Problem(ServiceUnavailable, "Attachment scan state is unknown.")
	}
}
