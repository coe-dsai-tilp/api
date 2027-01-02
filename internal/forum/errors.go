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

	// ThreadClosed is for a reply to a thread that is not open or in progress.
	ThreadClosed = web.Kind{Suffix: "thread-closed", Status: http.StatusConflict, Title: "The thread is closed"}

	uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	refRe  = regexp.MustCompile(`^[A-Z]{2,5}-\d{4}-\d{6,}$`)
	hex64  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func isUUID(s string) bool { return uuidRe.MatchString(s) }
func isRef(s string) bool  { return refRe.MatchString(s) }

// isThreadIdent accepts either a UUID or a thread ref such as DIS-2026-000001.
func isThreadIdent(s string) bool { return isUUID(s) || isRef(s) }

// mapDBError translates PostgreSQL errors from pgdb/src/forum/migrations into
// documented HTTP problem responses without ever exposing SQL, constraint names,
// or the existence of private threads.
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
		if strings.Contains(constraint, "thread_one_appeal") || strings.Contains(msg, "thread_one_appeal") {
			return web.Problem(web.InvalidTransition, "This infraction already has an open appeal.")
		}
		return web.Problem(web.InvalidTransition, "A conflicting record already exists.")
	case "23503":
		return web.InvalidField("", "Referenced resource does not exist.")
	case "42501":
		// RLS refusal or insufficient privilege.
		return web.Problem(web.Forbidden, "You may not perform this action.")
	case "23514":
		switch {
		case msg == "target-not-found":
			return web.InvalidField("/target", "The referenced post, report, or infraction was not found.")
		case msg == "invalid-transition":
			return web.Problem(web.InvalidTransition, "This status transition is not allowed.")
		case msg == "not-editable":
			return web.Problem(web.Forbidden, "This record can no longer be edited.")
		case msg == "thread-closed":
			return web.Problem(ThreadClosed, "This thread is closed for replies.")
		case msg == "run-required":
			return web.InvalidField("/run", "A run is required for this thread type.")
		case msg == "user-erased":
			return web.Problem(web.UserErased, "This account was erased.")
		case strings.Contains(constraint, "thread_excluded") || strings.Contains(msg, "thread_excluded"):
			return web.InvalidField("", "This person cannot be invited to or assigned this thread.")
		case strings.Contains(constraint, "thread_assignee_not_author") || strings.Contains(msg, "thread_assignee_not_author"):
			return web.InvalidField("/assignee", "The person who filed this thread cannot be assigned to it.")
		case strings.Contains(constraint, "thread_audience_subject") || strings.Contains(msg, "thread_audience_subject"):
			return web.InvalidField("/audience", "The person a note is about cannot be picked as a reader.")
		case strings.Contains(constraint, "thread_resolution"):
			return web.InvalidField("/resolution", "A resolution is required when marking a thread resolved or dismissed.")
		case strings.Contains(constraint, "thread_reason"):
			return web.InvalidField("/reason", "A valid reason is required for post reports and disallowed for other types.")
		case strings.Contains(constraint, "thread_audience"):
			return web.InvalidField("/audience", "Audience is required for staff notes (1 to 50 users) and disallowed for other types.")
		case strings.Contains(constraint, "thread_target"):
			return web.InvalidField("/target", "A target is required for post reports and disallowed for other types.")
		case strings.Contains(constraint, "thread_subject"):
			return web.InvalidField("/subject", "Subject type and ref must be given together.")
		case strings.Contains(constraint, "thread_scope"):
			return web.InvalidField("/run", "Run, course, and org scope are incomplete.")
		case strings.Contains(constraint, "thread_worked"):
			return web.InvalidField("", "Discussions and staff notes cannot have participants or an assignee.")
		case strings.Contains(constraint, "thread_appeal"):
			return web.InvalidField("/infraction_id", "Only grievances can appeal an infraction.")
		case strings.Contains(constraint, "infraction_not_own"):
			return web.InvalidField("/user_id", "You cannot record an infraction against yourself.")
		case strings.Contains(constraint, "infraction_overturned"):
			return web.Problem(web.Forbidden, "The person who recorded an infraction cannot overturn it.")
		case strings.Contains(constraint, "infraction_reason"):
			return web.InvalidField("/reason", "Reason must be abuse, copyright, privacy, or other.")
		case strings.Contains(constraint, "participants"):
			return web.InvalidField("/users", "At most 10 participants are allowed.")
		case strings.Contains(msg, "never change"):
			return web.Problem(web.Forbidden, "This record is append-only.")
		default:
			return web.InvalidField("", "The request violates a forum rule.")
		}
	default:
		return err
	}
}
