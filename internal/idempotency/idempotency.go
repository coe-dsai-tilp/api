// Package idempotency stores optional POST responses for safe retries.
package idempotency

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/auth"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/web"
)

var keyPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Wrap applies Idempotency-Key support to a signed-in POST handler. It is
// placed inside auth.Guard so keys are scoped to the resolved User.
func Wrap(pool *pgxpool.Pool, next web.HandlerFunc) web.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" {
			return next(w, r)
		}
		caller := auth.Caller(r.Context())
		if caller == nil {
			return next(w, r)
		}
		if !keyPattern.MatchString(key) {
			return web.InvalidField("?Idempotency-Key", "Idempotency-Key must be a lowercase UUID.")
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
		if err != nil {
			return web.Problem(web.MalformedRequest, "The request body is too large or could not be read.")
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		hash := sha256.Sum256(append([]byte(r.Method+"\n"+r.URL.Path+"\n"), body...))
		var state string
		var oldHash []byte
		var status *int
		var headersRaw, respBody []byte
		var expires time.Time
		created := false
		err = db.Tx(r.Context(), pool, func(tx pgx.Tx) error {
			var id string
			if err := tx.QueryRow(r.Context(), `INSERT INTO api_idempotency(user_id,key,request_hash,state,expires_at) VALUES($1,$2,$3,'processing',now()+$4::interval) ON CONFLICT(user_id,key) DO NOTHING RETURNING key`, caller.User.ID, key, hash, "24 hours").Scan(&id); err == nil {
				created = true
				return nil
			} else if !db.NotFound(err) {
				return err
			}
			if err := tx.QueryRow(r.Context(), `SELECT request_hash,state,response_status,response_headers,response_body,expires_at FROM api_idempotency WHERE user_id=$1 AND key=$2 FOR UPDATE`, caller.User.ID, key).Scan(&oldHash, &state, &status, &headersRaw, &respBody, &expires); err != nil {
				return err
			}
			if !time.Now().Before(expires) {
				if _, err := tx.Exec(r.Context(), `DELETE FROM api_idempotency WHERE user_id=$1 AND key=$2`, caller.User.ID, key); err != nil {
					return err
				}
				if err := tx.QueryRow(r.Context(), `INSERT INTO api_idempotency(user_id,key,request_hash,state,expires_at) VALUES($1,$2,$3,'processing',now()+$4::interval) RETURNING key`, caller.User.ID, key, hash, "24 hours").Scan(&id); err != nil {
					return err
				}
				created = true
				return nil
			}
			if !bytes.Equal(oldHash, hash[:]) {
				return web.Problem(web.IdempotencyKeyReuse, "This Idempotency-Key was already used with a different request.")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !created {
			if state != "completed" {
				return web.Problem(web.IdempotencyInProgress, "A request with this Idempotency-Key is still running.")
			}
			var hs map[string][]string
			if json.Unmarshal(headersRaw, &hs) != nil {
				hs = map[string][]string{}
			}
			for name, values := range hs {
				if strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Transfer-Encoding") {
					continue
				}
				w.Header()[name] = append([]string(nil), values...)
			}
			w.WriteHeader(*status)
			_, err = w.Write(respBody)
			return err
		}
		cap := &capture{header: make(http.Header)}
		next.ServeHTTP(cap, r)
		if cap.status == 0 {
			cap.status = http.StatusOK
		}
		storedHeaders := map[string][]string{}
		for name, values := range cap.header {
			if strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Transfer-Encoding") {
				continue
			}
			storedHeaders[name] = append([]string(nil), values...)
		}
		hb, _ := json.Marshal(storedHeaders)
		if _, err := pool.Exec(r.Context(), `UPDATE api_idempotency SET state='completed',response_status=$3,response_headers=$4,response_body=$5 WHERE user_id=$1 AND key=$2`, caller.User.ID, key, cap.status, hb, cap.body.Bytes()); err != nil {
			return err
		}
		for name, values := range cap.header {
			w.Header()[name] = append([]string(nil), values...)
		}
		w.WriteHeader(cap.status)
		_, err = w.Write(cap.body.Bytes())
		return err
	}
}

type capture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *capture) Header() http.Header { return c.header }
func (c *capture) WriteHeader(n int) {
	if c.status == 0 {
		c.status = n
	}
}
func (c *capture) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(b)
}
