package uploads

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/audit"
	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/authz"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type Handlers struct {
	Pool  *pgxpool.Pool
	Store Store
}

type userRef struct {
	ID string `json:"id"`
}
type uploadJSON struct {
	ID                     string               `json:"id"`
	Run                    *catalogue.RunRef    `json:"run"`
	Course                 *catalogue.CourseRef `json:"course"`
	SizeBytes              int64                `json:"size_bytes"`
	SHA256                 string               `json:"sha256"`
	PartSize               int                  `json:"part_size"`
	PartsTotal             int                  `json:"parts_total"`
	PartsReceived          []int                `json:"parts_received"`
	Status                 string               `json:"status"`
	ExpiresAt              ist.Time             `json:"expires_at"`
	Job                    *jobRef              `json:"job"`
	CreatedBy              userRef              `json:"created_by"`
	S3Key                  string               `json:"-"`
	S3UploadID             string               `json:"-"`
	RunID, CourseID, OrgID string               `json:"-"`
}
type jobRef struct {
	ID   string `json:"id"`
	Href string `json:"href"`
}

func (h *Handlers) missingStore() error {
	if h.Store == nil {
		return fmt.Errorf("upload object storage is not configured")
	}
	return nil
}

func (h *Handlers) createRunUpload(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var req struct {
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if req.SizeBytes < 1 {
		return web.InvalidField("/size_bytes", "size_bytes must be greater than zero.")
	}
	if len(req.SHA256) != 64 {
		return web.InvalidField("/sha256", "sha256 must be 64 lowercase hexadecimal characters.")
	}
	if _, err := hex.DecodeString(req.SHA256); err != nil || strings.ToLower(req.SHA256) != req.SHA256 {
		return web.InvalidField("/sha256", "sha256 must be 64 lowercase hexadecimal characters.")
	}
	run, err := catalogue.VisibleRun(ctx, h.Pool, caller.ID, r.PathValue("run"), false)
	if err != nil {
		return err
	}
	allowed, err := authz.Allowed(ctx, h.Pool, caller.ID, "revision.append", run.Chain())
	if err != nil {
		return err
	}
	if !allowed {
		return web.Problem(web.Forbidden, "revision.append is required.")
	}
	max, err := settings.Int(ctx, h.Pool, "upload_max_bytes", 2<<30)
	if err != nil {
		return err
	}
	if req.SizeBytes > int64(max) {
		return web.Problem(web.UploadTooLarge, "The declared file size exceeds upload_max_bytes.")
	}
	part, err := settings.Int(ctx, h.Pool, "upload_part_size", 8<<20)
	if err != nil {
		return err
	}
	if part < 5<<20 {
		return web.InvalidField("", "upload_part_size must be at least 5 MiB.")
	}
	if err := h.missingStore(); err != nil {
		return err
	}
	expiry, err := uploadExpiry(ctx, h.Pool)
	if err != nil {
		return err
	}
	id := newID()
	key := "uploads/" + id
	uploadID, err := h.Store.CreateMultipart(ctx, key)
	if err != nil {
		return err
	}
	total := int((req.SizeBytes + int64(part) - 1) / int64(part))
	var expires time.Time
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO upload (id,created_by,run_id,s3_key,s3_upload_id,size_bytes,sha256,part_size,parts_total,expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now()+$10::interval) RETURNING expires_at`, id, caller.ID, run.ID, key, uploadID, req.SizeBytes, req.SHA256, part, total, expiry).Scan(&expires); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "upload.create", ObjectType: "upload", ObjectID: id, OrgID: run.OrgID, RunID: run.ID, Detail: map[string]any{"size_bytes": req.SizeBytes}})
	})
	if err != nil {
		_ = h.Store.Abort(ctx, key, uploadID)
		return err
	}
	u := &uploadJSON{ID: id, Run: &catalogue.RunRef{ID: run.ID, Short: run.Short(), Name: run.Name}, SizeBytes: req.SizeBytes, SHA256: req.SHA256, PartSize: part, PartsTotal: total, PartsReceived: []int{}, Status: "open", ExpiresAt: ist.Of(expires), CreatedBy: userRef{ID: caller.ID}, S3Key: key, S3UploadID: uploadID, RunID: run.ID, OrgID: run.OrgID}
	w.Header().Set("Location", "/api/v1/uploads/"+id)
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, u)
}

func (h *Handlers) CreateRunUpload(w http.ResponseWriter, r *http.Request) error {
	return h.createRunUpload(w, r)
}

// CreateBankUpload opens a Course question-bank multipart upload.
func (h *Handlers) CreateBankUpload(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	var req struct {
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
	}
	if _, err := web.ReadBody(r, &req, false, web.MediaJSON); err != nil {
		return err
	}
	if req.SizeBytes < 1 {
		return web.InvalidField("/size_bytes", "size_bytes must be greater than zero.")
	}
	if len(req.SHA256) != 64 {
		return web.InvalidField("/sha256", "sha256 must be 64 lowercase hexadecimal characters.")
	}
	if _, err := hex.DecodeString(req.SHA256); err != nil || strings.ToLower(req.SHA256) != req.SHA256 {
		return web.InvalidField("/sha256", "sha256 must be 64 lowercase hexadecimal characters.")
	}
	var c catalogue.CourseRef
	var orgID string
	err := h.Pool.QueryRow(ctx, `SELECT id,slug,code,title,org_id FROM course WHERE id::text=$1 OR slug=$1`, r.PathValue("course")).Scan(&c.ID, &c.Short, &c.Code, &c.Title, &orgID)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No such course.")
	}
	if err != nil {
		return err
	}
	allowed, err := authz.QuestionBankWrite(ctx, h.Pool, caller.ID, c.ID, orgID)
	if err != nil {
		return err
	}
	if !allowed {
		return web.Problem(web.Forbidden, "qb.write is required.")
	}
	max, err := settings.Int(ctx, h.Pool, "upload_max_bytes", 2<<30)
	if err != nil {
		return err
	}
	if req.SizeBytes > int64(max) {
		return web.Problem(web.UploadTooLarge, "The declared file size exceeds upload_max_bytes.")
	}
	part, err := settings.Int(ctx, h.Pool, "upload_part_size", 8<<20)
	if err != nil {
		return err
	}
	if part < 5<<20 {
		return web.InvalidField("", "upload_part_size must be at least 5 MiB.")
	}
	if err := h.missingStore(); err != nil {
		return err
	}
	expiry, err := uploadExpiry(ctx, h.Pool)
	if err != nil {
		return err
	}
	id := newID()
	key := "uploads/" + id
	uploadID, err := h.Store.CreateMultipart(ctx, key)
	if err != nil {
		return err
	}
	total := int((req.SizeBytes + int64(part) - 1) / int64(part))
	var expires time.Time
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO upload (id,created_by,course_id,s3_key,s3_upload_id,size_bytes,sha256,part_size,parts_total,expires_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now()+$10::interval) RETURNING expires_at`, id, caller.ID, c.ID, key, uploadID, req.SizeBytes, req.SHA256, part, total, expiry).Scan(&expires); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "upload.create", ObjectType: "upload", ObjectID: id, OrgID: orgID, Detail: map[string]any{"size_bytes": req.SizeBytes, "course": c.ID}})
	})
	if err != nil {
		_ = h.Store.Abort(ctx, key, uploadID)
		return err
	}
	u := &uploadJSON{ID: id, Course: &c, SizeBytes: req.SizeBytes, SHA256: req.SHA256, PartSize: part, PartsTotal: total, PartsReceived: []int{}, Status: "open", ExpiresAt: ist.Of(expires), CreatedBy: userRef{ID: caller.ID}, S3Key: key, S3UploadID: uploadID, CourseID: c.ID, OrgID: orgID}
	w.Header().Set("Location", "/api/v1/uploads/"+id)
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusCreated, u)
}

func (h *Handlers) owned(ctx context.Context, id, userID string) (*uploadJSON, error) {
	if !catalogue.IsUUID(id) {
		return nil, web.Problem(web.NotFound, "No such upload.")
	}
	var u uploadJSON
	var created, expires time.Time
	var runID, courseID *string
	err := h.Pool.QueryRow(ctx, `SELECT id,created_by,run_id,course_id,s3_key,s3_upload_id,size_bytes,sha256,part_size,parts_total,status,expires_at,created_at
		FROM upload WHERE id=$1`, id).Scan(&u.ID, &u.CreatedBy.ID, &runID, &courseID, &u.S3Key, &u.S3UploadID, &u.SizeBytes, &u.SHA256, &u.PartSize, &u.PartsTotal, &u.Status, &expires, &created)
	if db.NotFound(err) || err == nil && u.CreatedBy.ID != userID {
		return nil, web.Problem(web.NotFound, "No such upload.")
	}
	if err != nil {
		return nil, err
	}
	u.ExpiresAt = ist.Of(expires)
	u.PartsReceived = []int{}
	if runID != nil {
		u.RunID = *runID
		var run catalogue.RunRef
		err = h.Pool.QueryRow(ctx, `SELECT ru.id,c.code||'-'||ru.code,ru.name,ru.org_id FROM run ru JOIN course c ON c.id=ru.course_id WHERE ru.id=$1`, *runID).Scan(&run.ID, &run.Short, &run.Name, &u.OrgID)
		if err != nil {
			return nil, err
		}
		u.Run = &run
	}
	if courseID != nil {
		u.CourseID = *courseID
		var c catalogue.CourseRef
		err = h.Pool.QueryRow(ctx, `SELECT id,slug,code,title,org_id FROM course WHERE id=$1`, *courseID).Scan(&c.ID, &c.Short, &c.Code, &c.Title, &u.OrgID)
		if err != nil {
			return nil, err
		}
		u.Course = &c
	}
	return &u, nil
}

func (h *Handlers) Get(w http.ResponseWriter, r *http.Request) error {
	if err := h.missingStore(); err != nil {
		return err
	}
	ctx := r.Context()
	u, err := h.owned(ctx, r.PathValue("id"), auth.Caller(ctx).User.ID)
	if err != nil {
		return err
	}
	if u.Status == "open" && !time.Now().Before(u.ExpiresAt.Time) {
		_, _ = h.Pool.Exec(ctx, `UPDATE upload SET status='expired' WHERE id=$1 AND status='open'`, u.ID)
		u.Status = "expired"
	}
	if u.Status == "open" {
		parts, err := h.Store.ListParts(ctx, u.S3Key, u.S3UploadID)
		if err != nil {
			if err := h.stored(ctx, u, err); err != nil {
				return err
			}
			u.PartsReceived = allParts(u.PartsTotal)
		} else {
			u.PartsReceived = partNumbers(parts)
		}
	}
	if u.Status == "complete" {
		u.PartsReceived = allParts(u.PartsTotal)
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, u)
}

const partTimeout = 10 * time.Minute

func (h *Handlers) PutPart(w http.ResponseWriter, r *http.Request) error {
	if err := h.missingStore(); err != nil {
		return err
	}
	ctx := r.Context()
	u, err := h.owned(ctx, r.PathValue("id"), auth.Caller(ctx).User.ID)
	if err != nil {
		return err
	}
	if u.Status != "open" || !time.Now().Before(u.ExpiresAt.Time) {
		return web.Problem(web.UploadClosed, "The upload is expired or aborted.")
	}
	media, _, merr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if merr != nil || media != "application/octet-stream" {
		return web.Problem(web.UnsupportedMediaType, "Send Content-Type application/octet-stream.")
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > u.PartsTotal {
		return web.InvalidField("?part", "Part number must be between 1 and parts_total.")
	}
	var max int64 = int64(u.PartSize)
	if n < u.PartsTotal {
		max = int64(u.PartSize)
	} else {
		max = u.SizeBytes - int64(u.PartSize)*(int64(u.PartsTotal)-1)
	}
	digest, err := parseDigest(r.Header.Get("Content-Digest"))
	if err != nil {
		return web.InvalidField("?Content-Digest", "Send Content-Digest: sha-256=:<base64 SHA-256>:.")
	}
	// A part is large, so it gets longer than the server's ReadTimeout and
	// WriteTimeout _(assumed: 10 minutes)_.
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(partTimeout)
	if err := errors.Join(rc.SetReadDeadline(deadline), rc.SetWriteDeadline(deadline)); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(u.PartSize)+1))
	if err != nil {
		return web.Problem(web.MalformedRequest, "The part body could not be read.")
	}
	if int64(len(body)) > int64(u.PartSize) {
		return web.Problem(web.UploadTooLarge, "The part body exceeds upload_part_size.")
	}
	if int64(len(body)) != max {
		return web.InvalidField("", "Part body length does not match its required size.")
	}
	sum := sha256.Sum256(body)
	if !equalBytes(sum[:], digest) {
		return web.Problem(web.DigestMismatch, "The part bytes do not match Content-Digest.")
	}
	etag, err := h.Store.PutPart(ctx, u.S3Key, u.S3UploadID, n, bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handlers) Complete(w http.ResponseWriter, r *http.Request) error {
	if err := h.missingStore(); err != nil {
		return err
	}
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	u, err := h.owned(ctx, r.PathValue("id"), caller.ID)
	if err != nil {
		return err
	}
	if u.Status == "aborted" || u.Status == "expired" {
		return web.Problem(web.UploadClosed, "The upload is expired or aborted.")
	}
	if u.Status == "open" && !time.Now().Before(u.ExpiresAt.Time) {
		_, _ = h.Pool.Exec(ctx, `UPDATE upload SET status='expired' WHERE id=$1 AND status='open'`, u.ID)
		return web.Problem(web.UploadClosed, "The upload is expired or aborted.")
	}
	if u.Status == "open" {
		if err := h.assemble(ctx, u); err != nil {
			return err
		}
		closed := false
		err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE upload SET status='complete' WHERE id=$1 AND status='open'`, u.ID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				// Another call was first: it completed or aborted the upload.
				return tx.QueryRow(ctx, `SELECT status <> 'complete' FROM upload WHERE id=$1`, u.ID).Scan(&closed)
			}
			return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "upload.complete", ObjectType: "upload", ObjectID: u.ID, OrgID: u.OrgID, RunID: u.RunID})
		})
		if err != nil {
			return err
		}
		if closed {
			return web.Problem(web.UploadClosed, "The upload is expired or aborted.")
		}
		u.Status = "complete"
	}
	if u.Status == "complete" {
		u.PartsReceived = allParts(u.PartsTotal)
	}
	w.Header().Set("Cache-Control", "no-store")
	return web.WriteJSON(w, http.StatusOK, u)
}

// assemble makes the object from the parts. It is also fine if an earlier call
// did so, and ended before it could write that down.
func (h *Handlers) assemble(ctx context.Context, u *uploadJSON) error {
	parts, err := h.Store.ListParts(ctx, u.S3Key, u.S3UploadID)
	if err != nil {
		return h.stored(ctx, u, err)
	}
	received := map[int]bool{}
	for _, p := range parts {
		received[p.Number] = true
	}
	missing := []int{}
	for i := 1; i <= u.PartsTotal; i++ {
		if !received[i] {
			missing = append(missing, i)
		}
	}
	if len(missing) > 0 {
		return web.Problem(web.UploadIncomplete, "Some upload parts are missing.").With("missing_parts", missing)
	}
	if err := h.Store.Complete(ctx, u.S3Key, u.S3UploadID, parts); err != nil {
		return h.stored(ctx, u, err)
	}
	return nil
}

// stored returns nil if cause says that the store has no such multipart upload,
// because its object is already there. Else it returns cause. The key belongs
// to this upload only.
func (h *Handlers) stored(ctx context.Context, u *uploadJSON, cause error) error {
	if !errors.Is(cause, ErrNotFound) {
		return cause
	}
	size, ok, err := h.Store.ObjectSize(ctx, u.S3Key)
	if err != nil {
		return errors.Join(cause, err)
	}
	if !ok || size != u.SizeBytes {
		return cause
	}
	return nil
}

func (h *Handlers) Delete(w http.ResponseWriter, r *http.Request) error {
	if err := h.missingStore(); err != nil {
		return err
	}
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	u, err := h.owned(ctx, r.PathValue("id"), caller.ID)
	if err != nil {
		return err
	}
	err = db.Tx(ctx, h.Pool, func(tx pgx.Tx) error {
		// The lock is held until the file is gone. A build locks the row too, so
		// no Job starts to use the upload meanwhile. What was read before may be old.
		if err := tx.QueryRow(ctx, `SELECT status FROM upload WHERE id=$1 FOR UPDATE`, u.ID).Scan(&u.Status); err != nil {
			return err
		}
		if u.Status == "aborted" || u.Status == "expired" {
			return nil
		}
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM job WHERE upload_id=$1)`, u.ID).Scan(&used); err != nil {
			return err
		}
		if used {
			return web.Problem(web.UploadUnusable, "A job already uses this upload.")
		}
		switch u.Status {
		case "open":
			// Not found: an earlier call completed or aborted it, and ended
			// before it could write that down. There may be an object then.
			if err := h.Store.Abort(ctx, u.S3Key, u.S3UploadID); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		case "complete":
		default:
			return web.Problem(web.UploadClosed, "The upload is already closed.")
		}
		if err := h.Store.DeleteObject(ctx, u.S3Key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE upload SET status='aborted' WHERE id=$1`, u.ID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{Actor: caller.ID, Action: "upload.abort", ObjectType: "upload", ObjectID: u.ID, OrgID: u.OrgID, RunID: u.RunID})
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func allParts(total int) []int {
	out := make([]int, 0, total)
	for n := 1; n <= total; n++ {
		out = append(out, n)
	}
	return out
}
func partNumbers(parts []Part) []int {
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		out = append(out, p.Number)
	}
	return out
}
func parseDigest(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "sha-256=:") || !strings.HasSuffix(s, ":") {
		return nil, fmt.Errorf("invalid digest")
	}
	return base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(s, "sha-256=:"), ":"))
}
func equalBytes(a, b []byte) bool { return string(a) == string(b) }
func uploadExpiry(ctx context.Context, q db.Q) (string, error) {
	raw, err := settings.Raw(ctx, q, "upload_expiry")
	if err != nil {
		return "", err
	}
	var d string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	if d == "" {
		d = "P1D"
	}
	if strings.HasPrefix(d, "P") && strings.HasSuffix(d, "D") {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(d, "P"), "D"))
		if err == nil && n > 0 {
			return fmt.Sprintf("%d days", n), nil
		}
	}
	return "24 hours", nil
}
func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
