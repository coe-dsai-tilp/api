package db

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coe-dsai-tilp/api/internal/web"
)

// Core's SECURITY DEFINER functions (pgdb src/core/migrations 20261225*)
// refuse with a fixed message as the error text, and these SQLSTATEs:
// 42501 for who the caller is, P0002 for a missing row, 23514 for the state
// of the row, 22023 for a bad argument.
var raisedCodes = map[string]bool{"42501": true, "P0002": true, "23514": true, "22023": true}

// Raised returns the message and DETAIL of a refusal raised by one of Core's
// functions, or ok false for any other error.
func Raised(err error) (msg, detail string, ok bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && raisedCodes[pe.Code] {
		return pe.Message, pe.Detail, true
	}
	return "", "", false
}

// raisedKinds are the refusals that mean the same on every route. A handler
// that has a better detail, or a refusal of its own (user-not-ready), maps
// it before returning; MapError catches the rest.
var raisedKinds = map[string]web.Kind{
	"unauthenticated":     web.Unauthenticated,
	"user-suspended":      web.UserSuspended,
	"onboarding-required": web.OnboardingRequired,
	"forbidden":           web.Forbidden,
	"not-found":           web.NotFound,
	"invalid-transition":  web.InvalidTransition,
	"enrolment-closed":    web.EnrolmentClosed,
	"run-full":            web.RunFull,
	"already-enrolled":    web.AlreadyEnrolled,
}

func mapRaised(err error) error {
	msg, _, ok := Raised(err)
	if !ok {
		return nil
	}
	if k, found := raisedKinds[msg]; found {
		return web.Problem(k, k.Title+".")
	}
	return nil
}
