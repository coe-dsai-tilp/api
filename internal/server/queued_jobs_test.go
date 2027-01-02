package server

import (
	"strconv"
	"testing"
	"time"
)

// certificate.issue (api.md section 3, Job): queued when an enrolment
// completes and the Run has certificate_rules.
func TestCompletionQueuesCertificateJob(t *testing.T) {
	cases := []struct {
		name, rules, method, path, body string
		want                            int
	}{
		{"explicit, with rules", `{"pass_mark": 50}`, "POST", "/complete", `{"mark_items_done":false}`, 1},
		{"explicit, no rules", ``, "POST", "/complete", `{"mark_items_done":false}`, 0},
		{"last item done, with rules", `{}`, "PUT", "/progress/", `{"state":"done"}`, 1},
		{"last item done, no rules", ``, "PUT", "/progress/", `{"state":"done"}`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			_, run, _, _ := e.fixtures()
			user := e.user("learner")
			e.onboardMemberC(user)
			r := e.do("POST", "/runs/"+run+"/enrolments", user, "", "")
			e.expect(r, 201, "")
			eid := r.body["id"].(string)
			e.exec(`UPDATE run SET starts_at = now() - interval '1 hour',
				certificate_rules = nullif($2, '')::jsonb
				WHERE id = (SELECT run_id FROM enrolment WHERE id = $1)`, eid, c.rules)
			// The fixture Run has two items. One is done already.
			e.exec(`INSERT INTO progress (enrolment_id, item_id, state) VALUES ($1, $2, 'done')`, eid, run+"-02")
			path := "/enrolments/" + eid + c.path
			if c.method == "PUT" {
				path += run + "-01"
			}
			e.expect(e.do(c.method, path, user, "application/json", c.body), 200, "")
			if s := e.scalar(`SELECT status FROM enrolment WHERE id = $1`, eid); s != "completed" {
				t.Fatalf("enrolment status = %v", s)
			}
			got := e.scalar(`SELECT count(*)::text FROM job j JOIN enrolment en ON en.run_id = j.run_id
				WHERE j.kind = 'certificate.issue' AND j.status = 'queued' AND j.created_by IS NULL
				  AND en.id = $1 AND j.params->>'enrolment_id' = $1::text`, eid)
			if got != strconv.Itoa(c.want) {
				t.Fatalf("certificate.issue jobs = %s, want %d", got, c.want)
			}
		})
	}
}

// erasure_grace_period (data-model.md, default P7D) is fixed at the request
// and carried in the user.erasure Job.
func TestErasureJobCarriesGracePeriod(t *testing.T) {
	for _, c := range []struct {
		name, setting string
		want          time.Duration
	}{
		{"default", ``, 7 * 24 * time.Hour},
		{"set", `"P2D"`, 48 * time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			e.exec(`DELETE FROM platform_setting WHERE key = 'erasure_grace_period'`)
			if c.setting != "" {
				e.exec(`INSERT INTO platform_setting (key, value) VALUES ('erasure_grace_period', $1)`, c.setting)
				t.Cleanup(func() { e.exec(`DELETE FROM platform_setting WHERE key = 'erasure_grace_period'`) })
			}
			user := e.user("leaver")
			e.onboardMemberC(user)
			r := e.do("POST", "/users/me/erasure", user, "application/json", `{"confirm_irreversible":true}`)
			e.expect(r, 202, "")
			s := e.scalar(`SELECT coalesce(params->>'not_before', '') FROM job WHERE id = $1`, r.body["id"])
			at, err := time.Parse(time.RFC3339, s)
			if err != nil {
				t.Fatalf("not_before %q: %v", s, err)
			}
			if d := time.Until(at) - c.want; d > time.Minute || d < -time.Minute {
				t.Fatalf("not_before %s is not %s from now", s, c.want)
			}
		})
	}
}
