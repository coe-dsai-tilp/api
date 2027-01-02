package forum

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/coe-dsai-tilp/api/internal/web"
)

type createInternalNoteRequest struct {
	Run      string   `json:"run"`
	Author   string   `json:"author"`
	Audience []string `json:"audience"`
	Title    string   `json:"title"`
	Body     string   `json:"body"`
}

// createInternalNote handles POST /forum/api/v1/internal/notes from Core when a
// Run is rejected. Requires a valid callback service credential and a UUID
// Idempotency-Key header so retries never create duplicate staff notes.
func (s *Server) createInternalNote(w http.ResponseWriter, r *http.Request) error {
	key := strings.TrimSpace(r.Header.Get(IdempotencyHeader))
	if !isUUID(key) {
		return web.Problem(web.MalformedRequest, "Idempotency-Key must be a UUID.")
	}
	if s.Core == nil {
		return web.Problem(ServiceUnavailable, "Core client is not configured.")
	}
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, web.MaxBodyBytes))
	if err != nil {
		return web.Problem(web.MalformedRequest, "The body could not be read.")
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))

	var req createInternalNoteRequest
	if err := readJSON(r, &req); err != nil {
		return err
	}
	req.Run = strings.TrimSpace(req.Run)
	req.Author = strings.ToLower(strings.TrimSpace(req.Author))
	req.Title = strings.TrimSpace(req.Title)
	req.Body = strings.TrimSpace(req.Body)

	var errs []web.FieldError
	if req.Run == "" {
		errs = append(errs, web.FieldError{Pointer: "/run", Message: "A run is required."})
	}
	if !isUUID(req.Author) {
		errs = append(errs, web.FieldError{Pointer: "/author", Message: "Author must be a UUID."})
	}
	seen := map[string]bool{}
	cleanAudience := make([]string, 0, len(req.Audience))
	for _, id := range req.Audience {
		id = strings.ToLower(strings.TrimSpace(id))
		if !isUUID(id) {
			errs = append(errs, web.FieldError{Pointer: "/audience", Message: "Every audience member must be a valid UUID."})
			break
		}
		if !seen[id] {
			seen[id] = true
			cleanAudience = append(cleanAudience, id)
		}
	}
	if len(cleanAudience) < 1 || len(cleanAudience) > 50 {
		errs = append(errs, web.FieldError{Pointer: "/audience", Message: "Audience must contain 1 to 50 user UUIDs."})
	}
	if n := utf8.RuneCountInString(req.Title); n < 1 || n > 200 {
		errs = append(errs, web.FieldError{Pointer: "/title", Message: "Title must have 1 to 200 characters."})
	}
	if n := utf8.RuneCountInString(req.Body); n < 1 || n > 10000 {
		errs = append(errs, web.FieldError{Pointer: "/body", Message: "Body must have 1 to 10000 characters."})
	}
	if len(errs) > 0 {
		return web.Invalid(errs...)
	}

	// Restore raw body so withIdempotency hashes the exact request bytes.
	r.Body = io.NopCloser(bytes.NewReader(raw))

	return s.withIdempotency(req.Author, w, r, func(rw http.ResponseWriter, ir *http.Request) error {
		scope, err := s.Core.RunScope(ir.Context(), req.Run, web.RequestID(ir.Context()))
		if err != nil {
			return coreProblem(err)
		}
		displayName := "Moderator"
		if names, err := s.Core.LookupNames(ir.Context(), []string{req.Author}); err == nil {
			for _, u := range names {
				if strings.EqualFold(u.ID, req.Author) && strings.TrimSpace(u.DisplayName) != "" {
					displayName = strings.TrimSpace(u.DisplayName)
					break
				}
			}
		}
		if len([]rune(displayName)) > 64 {
			displayName = string([]rune(displayName)[:64])
		}
		grants := []Grant{{Permission: "note.create", ScopeType: "run", ScopeID: &scope.Run.ID}}
		return s.store().WithTx(ir.Context(), req.Author, grants, func(tx Tx) error {
			if err := tx.UpsertUser(ir.Context(), req.Author, displayName); err != nil {
				return mapDBError(err)
			}
			subjType, subjRef := "run", scope.Run.ID
			out, err := tx.CreateThread(ir.Context(), NewThread{
				Type:        "staff_note",
				RunID:       &scope.Run.ID,
				CourseID:    &scope.Course.ID,
				OrgID:       &scope.Org.ID,
				SubjectType: &subjType,
				SubjectRef:  &subjRef,
				Audience:    cleanAudience,
				AuthorID:    req.Author,
				Title:       req.Title,
				Body:        req.Body,
			})
			if err != nil {
				return mapDBError(err)
			}
			out.AuthorName = displayName
			rw.Header().Set("Location", "/forum/api/v1/threads/"+out.ID)
			rw.Header().Set("ETag", web.ETag(out.ID, out.UpdatedAt))
			rw.Header().Set("Cache-Control", "private, no-store")
			return web.WriteJSON(rw, http.StatusCreated, out.view())
		})
	})
}
