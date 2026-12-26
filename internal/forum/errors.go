package forum

import (
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coe-dsai-tilp/api/internal/web"
)

var (
	// ServiceUnavailable is returned when a required dependency (Core, DB, or
	// attachment storage) cannot confirm a request. The forum fails closed.
	ServiceUnavailable = web.Kind{Suffix: "service-unavailable", Status: http.StatusServiceUnavailable, Title: "Service unavailable"}

	uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	refRe  = regexp.MustCompile(`^[A-Z]{2,5}-\d{4}-\d{6}$`)
	hex64  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func isUUID(s string) bool { return uuidRe.MatchString(s) }
func isRef(s string) bool  { return refRe.MatchString(s) }

// isThreadIdent accepts either a UUID or a thread ref such as DIS-2026-000001.
func isThreadIdent(s string) bool { return isUUID(s) || isRef(s) }

// mapDBError translates PostgreSQL errors from forum/migrations into documented
// HTTP problem responses without ever exposing SQL, constraint names, or the
// existence of private threads.
func mapDBError(err error) error {
	if err == nil {
		return nil
	}
	var we *web.Error
	if errors.As(err, &we) {
		return we
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return web.Problem(web.NotFound, "Not found.")
	}
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err
	}
	msg := strings.ToLower(pe.Message)
	constraint := strings.ToLower(pe.ConstraintName)
	switch pe.Code {
	case "22P02":
		return web.InvalidField("", "Invalid identifier format.")
	case "23505":
		return web.Problem(web.InvalidTransition, "A conflicting record already exists.")
	case "23503":
		return web.InvalidField("", "Referenced resource does not exist.")
	case "42501":
		// RLS refusal or insufficient privilege.
		return web.Problem(web.Forbidden, "You may not perform this action.")
	case "23514":
		switch {
		case strings.Contains(msg, "only a handler may change the status"):
			return web.Problem(web.Forbidden, "Only a handler may change the thread status.")
		case strings.Contains(msg, "only a handler may change this"):
			return web.Problem(web.Forbidden, "Only a handler may change this field.")
		case strings.Contains(msg, "this thread can no longer be edited"):
			return web.Problem(web.Forbidden, "This thread can no longer be edited.")
		case strings.Contains(msg, "this reply can no longer be edited"):
			return web.Problem(web.Forbidden, "This reply can no longer be edited.")
		case strings.Contains(msg, "a removed thread stays removed"):
			return web.Problem(web.InvalidTransition, "A removed thread stays removed.")
		case strings.Contains(msg, "a removed reply stays removed"):
			return web.Problem(web.InvalidTransition, "A removed reply stays removed.")
		case strings.Contains(msg, "the reported post is not in this run"):
			return web.InvalidField("/target", "The reported post is not visible in this run.")
		case strings.Contains(msg, "needs a run"):
			return web.InvalidField("/run", "A run is required for this thread type.")
		case strings.Contains(msg, "has a fixed field"):
			return web.InvalidField("", "One or more fields cannot be changed.")
		case strings.Contains(msg, "has no status"):
			return web.InvalidField("/status", "Status is not allowed for this thread type.")
		case strings.Contains(constraint, "thread_resolution"):
			return web.InvalidField("/resolution", "A resolution is required when marking a thread resolved or dismissed.")
		case strings.Contains(constraint, "thread_audience"):
			return web.InvalidField("/audience", "Audience is required for staff notes and disallowed for other types.")
		case strings.Contains(constraint, "thread_target"):
			return web.InvalidField("/target", "A target is required for post reports and disallowed for other types.")
		case strings.Contains(constraint, "thread_subject"):
			return web.InvalidField("/subject", "Subject type and ref must be given together.")
		case strings.Contains(constraint, "thread_scope"):
			return web.InvalidField("/run", "Run, course, and org scope are incomplete.")
		case strings.Contains(constraint, "participants"):
			return web.InvalidField("/users", "At most 10 participants are allowed.")
		case strings.Contains(msg, "append-only"):
			return web.Problem(web.Forbidden, "This record is append-only.")
		default:
			return web.InvalidField("", "The request violates a forum rule.")
		}
	default:
		return err
	}
}
