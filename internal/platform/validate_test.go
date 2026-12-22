package platform

import (
	"encoding/json"
	"testing"
)

func TestValidators(t *testing.T) {
	ok := map[string]string{
		"onboarding_window": `"P7D"`, "upload_expiry": `"PT12H"`, "erasure_grace_period": `"P1W"`,
		"page_size_max": `50`, "upload_part_size": `8388608`, "reserved_slugs": `["help", "about-us"]`,
		"item_id_format": `{"widths": [3, 3, 2], "radix": 16}`, "email_pattern": `"@example\\.ac\\.in$"`,
		"repo_ssh_url_base": `"ssh://git@forge.example:2222"`,
		"consent_notices": `[{"purpose": "platform_use", "required": true, "language": "en",
		  "notice_version": "https://x/notices/p.md", "notice_sha256": "` + sha + `"}]`,
	}
	bad := map[string]string{
		"onboarding_window": `"7 days"`, "upload_expiry": `"PT"`, "page_size_max": `101`,
		"upload_part_size": `1024`, "reserved_slugs": `["Help"]`, "item_id_format": `{"widths": [3, 3], "radix": 16}`,
		"email_pattern": `"("`, "repo_ssh_url_base": `"https://forge"`,
		"consent_notices": `[{"purpose": "other", "required": true, "language": "en", "notice_version": "https://x", "notice_sha256": "` + sha + `"}]`,
	}
	for k, v := range ok {
		if msg := validators[k](json.RawMessage(v)); msg != "" {
			t.Errorf("%s = %s refused: %s", k, v, msg)
		}
	}
	for k, v := range bad {
		if msg := validators[k](json.RawMessage(v)); msg == "" {
			t.Errorf("%s = %s accepted", k, v)
		}
	}
}

const sha = "1f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c5b6a7988"
