#!/usr/bin/env bash
# A guided demo of the Core API, one step at a time. Run the server first:
#   DEV_AUTH=1 go run ./cmd/api
# and load the seed (APP_ENV=development go run ./cmd/migrate seed). Then: bash scripts/demo.sh
#
# Each run uses fresh users (dev:asha_<n>), so it can be repeated.

B=${API:-http://localhost:8080}/api/v1
N=$RANDOM
ASHA="Authorization: Bearer dev:asha_$N"
RAVI="Authorization: Bearer dev:ravi_$N"
JSON='Content-Type: application/json'
PATCH='Content-Type: application/merge-patch+json'

# Pick a Python that really runs: on Windows "python3" may be the Store stub.
PY=
for c in python3 python py; do
  if "$c" -c "print(1)" >/dev/null 2>&1; then PY=$c; break; fi
done
[ -n "$PY" ] || { echo "Python is needed to read JSON in this script."; exit 1; }
pretty() { $PY -m json.tool --no-ensure-ascii 2>/dev/null || cat; }

step() {
  echo
  echo "================================================================"
  echo "  $1"
  echo "================================================================"
  [ -n "$NOPAUSE" ] || read -r -p "  (press Enter) " _
}

show() { # show METHOD PATH [curl args...]: status line, then the body
  local m=$1 p=$2; shift 2
  echo "> $m $p"
  local out code
  out=$(curl -s -X "$m" -w '\n%{http_code}' "$@" "$B$p")
  code=${out##*$'\n'}
  echo "< HTTP $code"
  echo "${out%$'\n'*}" | pretty
}

field() { $PY -c "import sys,json; print(json.load(sys.stdin)$1)" | tr -d '\r'; }

curl -s "$B/../healthz" >/dev/null 2>&1 || curl -s "${API:-http://localhost:8080}/healthz" >/dev/null || {
  echo "The API is not running on ${API:-http://localhost:8080}."; exit 1; }

step "1. A visitor browses the catalogue. No sign-in. Times are always +05:30."
show GET "/courses?limit=2"

step "2. A draft course is hidden from the public: 404, not 403."
show GET /courses/ml-foundations

step "3. No token: 401 with a stable problem type clients can branch on."
show GET /users/me

step "4. Asha signs in for the first time. The API makes her User, a friendly display name, and the run_auditor grant."
show GET /users/me -H "$ASHA"

step "5. She tries to enrol before on-boarding: refused."
show POST /runs/a3f-0b2/enrolments -H "$ASHA"

step "6. On-boarding without the required consent: 422, with the field at fault."
show POST /users/me/onboarding -H "$ASHA" -H "$JSON" -d '{"date_of_birth": "2004-05-17", "consents": []}'

CONSENT='{"date_of_birth": "2004-05-17", "consents": [{"purpose": "platform_use", "action": "grant",
  "notice_version": "https://github.com/coe-dsai-tilp/commons/blob/demo/notices/platform.md",
  "notice_sha256": "1f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a7988"}]}'

step "7. On-boarding with consent. Legal name from the token, is_minor from the date of birth."
show POST /users/me/onboarding -H "$ASHA" -H "$JSON" -d "$CONSENT"

step "8. She enrols in Introduction to Signals: 201 and a Location header."
show POST /runs/a3f-0b2/enrolments -H "$ASHA"

step "9. Enrolling twice: 409 already-enrolled."
show POST /runs/a3f-0b2/enrolments -H "$ASHA"

step "10. Data Structures does not open enrolment for 10 days: 409 enrolment-closed."
show POST /runs/c42-001/enrolments -H "$ASHA"

step "11. Her enrolments, with a progress summary."
show GET /users/me/enrolments -H "$ASHA"
EID=$(curl -s -H "$ASHA" "$B/users/me/enrolments" | field "['items'][0]['id']")

step "12. Ravi cannot see Asha's enrolment: 404, so its existence is not revealed."
curl -s -o /dev/null -X POST -H "$RAVI" -H "$JSON" -d "$CONSENT" "$B/users/me/onboarding"
show GET "/enrolments/$EID" -H "$RAVI"

step "13. Asha withdraws. Her learner grant ends; progress is kept."
show POST "/enrolments/$EID/withdraw" -H "$ASHA"

step "14. Authorization: Priya is the author of the draft run d09-001. Anonymous: 404."
show GET /runs/d09-001

step "15. Priya sees it, with the staff-only fields."
show GET /runs/d09-001 -H "Authorization: Bearer dev:priya"

step "16. Editing the profile needs If-Match: without it, 428."
show PATCH /users/me -H "$ASHA" -H "$PATCH" -d '{"display_name": "Asha R"}'

ETAG=$(curl -s -D - -o /dev/null -H "$ASHA" "$B/users/me" | tr -d '\r' | awk -F': ' 'tolower($1)=="etag"{print $2}')
step "17. With the current ETag ($ETAG): 200."
show PATCH /users/me -H "$ASHA" -H "$PATCH" -H "If-Match: $ETAG" -d '{"display_name": "Asha R"}'

step "18. The same, now stale, ETag again: 412. No lost updates."
show PATCH /users/me -H "$ASHA" -H "$PATCH" -H "If-Match: $ETAG" -d '{"display_name": "Someone Else"}'

echo
echo "Done. Every write above left a row in audit_event, with the actor, the client IP and the request id."
