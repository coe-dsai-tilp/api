package enrolments

import (
	"context"
	"net/http"
	"time"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/ist"
	"github.com/coe-dsai-tilp/api/internal/settings"
	"github.com/coe-dsai-tilp/api/internal/web"
)

const certificateDownloadTTL = 5 * time.Minute

type certificateJSON struct {
	ID        string            `json:"id"`
	Serial    string            `json:"serial"`
	Enrolment string            `json:"enrolment_id"`
	Run       certificateRun    `json:"run"`
	Course    certificateCourse `json:"course"`
	IssuedAt  ist.Time          `json:"issued_at"`
	Download  *signedDownload   `json:"download,omitempty"`
	issuedAt  time.Time
	s3Key     string
}

type certificateRun struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Name  string `json:"name"`
}
type certificateCourse struct {
	ID    string `json:"id"`
	Short string `json:"short"`
	Title string `json:"title"`
}

type signedDownload struct {
	URL       string   `json:"url"`
	ExpiresAt ist.Time `json:"expires_at"`
}

// Certificate returns an issued certificate to its enrolment owner. It does
// not depend on the current enrolment or run status, so withdrawal and run
// takedown do not revoke an already issued certificate.
func (h *Handlers) Certificate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	e, err := owned(ctx, h.Pool, r.PathValue("id"), caller.ID)
	if err != nil {
		return err
	}
	c, err := h.certificate(ctx, `WHERE cert.enrolment_id=$1`, e.ID)
	if db.NotFound(err) {
		return web.Problem(web.NotFound, "No certificate has been issued for this enrolment.")
	}
	if err != nil {
		return err
	}
	if h.UploadStore == nil {
		return web.Problem(web.Internal, "Certificate storage is not configured.")
	}
	url, expires, err := h.UploadStore.PresignGet(c.s3Key, certificateDownloadTTL)
	if err != nil {
		return err
	}
	c.Download = &signedDownload{URL: url, ExpiresAt: ist.Of(expires)}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, c)
}

// ListCertificates is a caller-scoped, newest-first certificate list.
func (h *Handlers) ListCertificates(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := auth.Caller(ctx).User
	max, err := settings.Int(ctx, h.Pool, "page_size_max", web.HardCeiling)
	if err != nil {
		return err
	}
	pg, err := h.Pager.Parse(r, "my-certificates|"+caller.ID, max)
	if err != nil {
		return err
	}
	args := []any{caller.ID, pg.Limit + 1}
	cond := ""
	if pg.After != nil {
		at, err := time.Parse(time.RFC3339Nano, pg.After[0])
		if err != nil {
			return web.InvalidField("?cursor", "The cursor is not valid for this list.")
		}
		args = append(args, at, pg.After[1])
		cond = " AND (cert.issued_at,cert.id::text)<($3,$4)"
	}
	rows, err := h.Pool.Query(ctx, `SELECT cert.id,cert.serial,cert.enrolment_id,ru.id,c.code||'-'||ru.code,ru.name,c.id,c.slug,c.title,cert.issued_at,cert.storage_key
		FROM certificate cert JOIN enrolment e ON e.id=cert.enrolment_id JOIN run ru ON ru.id=e.run_id JOIN course c ON c.id=ru.course_id
		WHERE e.user_id=$1`+cond+` ORDER BY cert.issued_at DESC,cert.id::text DESC LIMIT $2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := []*certificateJSON{}
	for rows.Next() {
		c := &certificateJSON{}
		if err := rows.Scan(&c.ID, &c.Serial, &c.Enrolment, &c.Run.ID, &c.Run.Short, &c.Run.Name, &c.Course.ID, &c.Course.Short, &c.Course.Title, &c.issuedAt, &c.s3Key); err != nil {
			return err
		}
		c.IssuedAt = ist.Of(c.issuedAt)
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return web.WriteJSON(w, http.StatusOK, web.Finish(h.Pager, pg, items, func(c *certificateJSON) []string { return []string{c.issuedAt.Format(time.RFC3339Nano), c.ID} }))
}

func (h *Handlers) certificate(ctx context.Context, where string, value any) (*certificateJSON, error) {
	var c certificateJSON
	err := h.Pool.QueryRow(ctx, `SELECT cert.id,cert.serial,cert.enrolment_id,ru.id,c.code||'-'||ru.code,ru.name,c.id,c.slug,c.title,cert.issued_at,cert.storage_key
		FROM certificate cert JOIN enrolment e ON e.id=cert.enrolment_id JOIN run ru ON ru.id=e.run_id JOIN course c ON c.id=ru.course_id `+where, value).
		Scan(&c.ID, &c.Serial, &c.Enrolment, &c.Run.ID, &c.Run.Short, &c.Run.Name, &c.Course.ID, &c.Course.Short, &c.Course.Title, &c.issuedAt, &c.s3Key)
	if err == nil {
		c.IssuedAt = ist.Of(c.issuedAt)
	}
	return &c, err
}
