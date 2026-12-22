package platform

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// validator checks the value of one setting. It returns a message for the
// client, or "".
type validator func(v json.RawMessage) string

// durationPattern is an ISO 8601 duration such as P7D or PT15M. At least
// one component must be present.
var durationPattern = regexp.MustCompile(`^P(\d+Y)?(\d+M)?(\d+W)?(\d+D)?(T(\d+H)?(\d+M)?(\d+S)?)?$`)

func isDuration(s string) bool {
	if !durationPattern.MatchString(s) || s == "P" || s == "PT" || strings.HasSuffix(s, "T") {
		return false
	}
	return true
}

func duration(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) != nil || !isDuration(s) {
		return "An ISO 8601 duration, for example P7D or PT12H."
	}
	return ""
}

func intRange(lo, hi int64) validator {
	return func(v json.RawMessage) string {
		var n int64
		if json.Unmarshal(v, &n) != nil || n < lo || n > hi {
			if hi == 1<<62 {
				return "A whole number of at least " + strconv.FormatInt(lo, 10) + "."
			}
			return "A whole number from " + strconv.FormatInt(lo, 10) + " to " + strconv.FormatInt(hi, 10) + "."
		}
		return ""
	}
}

var slugPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

func reservedSlugs(v json.RawMessage) string {
	var list []string
	if json.Unmarshal(v, &list) != nil {
		return "An array of slugs."
	}
	for _, s := range list {
		if !slugPattern.MatchString(s) || len(s) > 40 {
			return "Each entry must be a slug: lowercase letters, digits and hyphens, starting with a letter."
		}
	}
	return ""
}

func itemIDFormat(v json.RawMessage) string {
	var f struct {
		Widths []int `json:"widths"`
		Radix  int   `json:"radix"`
	}
	dec := json.NewDecoder(strings.NewReader(string(v)))
	dec.DisallowUnknownFields()
	if dec.Decode(&f) != nil || len(f.Widths) != 3 || f.Radix != 16 {
		return `An object {"widths": [w1, w2, w3], "radix": 16}.`
	}
	for _, w := range f.Widths {
		if w < 1 || w > 8 {
			return "Each width is from 1 to 8."
		}
	}
	return ""
}

func emailPattern(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) != nil {
		return "A regular expression, as a string. An empty string allows any verified email."
	}
	if _, err := regexp.Compile(s); err != nil {
		return "Not a valid regular expression: " + err.Error()
	}
	return ""
}

func repoSSHURLBase(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) != nil || !strings.HasPrefix(s, "ssh://") || strings.ContainsAny(s, " \t\n") {
		return "An ssh:// URL, for example ssh://git@forge.example:2222."
	}
	return ""
}

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// consentPurposes are the consent purposes (api.md section 3) _(assumed)_.
var consentPurposes = map[string]bool{"platform_use": true, "marketing": true}

func consentNotices(v json.RawMessage) string {
	var list []struct {
		Purpose       string `json:"purpose"`
		Required      *bool  `json:"required"`
		Language      string `json:"language"`
		NoticeVersion string `json:"notice_version"`
		NoticeSHA256  string `json:"notice_sha256"`
	}
	dec := json.NewDecoder(strings.NewReader(string(v)))
	dec.DisallowUnknownFields()
	if dec.Decode(&list) != nil {
		return "An array of {purpose, required, language, notice_version, notice_sha256}."
	}
	seen := map[string]bool{}
	for i, n := range list {
		at := "Entry " + strconv.Itoa(i) + ": "
		switch {
		case !consentPurposes[n.Purpose]:
			return at + "purpose must be platform_use or marketing."
		case n.Required == nil:
			return at + "required is missing."
		case n.Language == "" || len(n.Language) > 35:
			return at + "language must be a BCP 47 tag."
		case !strings.HasPrefix(n.NoticeVersion, "https://"):
			return at + "notice_version must be an https URL."
		case !sha256Pattern.MatchString(n.NoticeSHA256):
			return at + "notice_sha256 must be 64 lowercase hex digits."
		}
		key := n.Purpose + "|" + n.Language
		if seen[key] {
			return at + "a second notice for the same purpose and language."
		}
		seen[key] = true
	}
	return ""
}

// validators lists every setting the platform knows, by key. A key that is
// not here is 404 _(assumed: settings are a fixed set, not free-form)_.
var validators = map[string]validator{
	"onboarding_window":    duration,
	"upload_expiry":        duration,
	"erasure_grace_period": duration,
	"item_id_format":       itemIDFormat,
	"page_size_max":        intRange(1, 100),
	"anonymous_result_cap": intRange(1, 1<<62),
	"signed_in_result_cap": intRange(1, 1<<62),
	"unbounded_max_age":    intRange(60, 86400),
	"upload_max_bytes":     intRange(1, 1<<62),
	// At least 5 MiB because of S3, and below the edge body limit _(100 MiB assumed)_.
	"upload_part_size":  intRange(5<<20, 100<<20),
	"reserved_slugs":    reservedSlugs,
	"email_pattern":     emailPattern,
	"repo_ssh_url_base": repoSSHURLBase,
	"consent_notices":   consentNotices,
}
