package publish

import "testing"

func TestFolderOfTry(t *testing.T) {
	const run, job = "0198c0de-0000-7000-8000-000000000001", "0198c0de-0000-7000-8000-000000000002"
	for prefix, want := range map[string]bool{
		"runs/" + run + "/" + job + "-1/": true, "runs/" + run + "/" + job + "-12/": true,
		"": false, "/": false, "runs/": false, "runs/" + run + "/": false, "runs/" + run + "/" + job: false,
		"runs/" + run + "/" + job + "-1": false, "runs/" + run + "/" + job + "-0/": false,
		"runs/" + run + "/3/": false, "public/runs/" + run + "/" + job + "-1/": false, "runs//" + job + "-1/": false,
	} {
		if folderOfTry.MatchString(prefix) != want {
			t.Errorf("%q: want %v", prefix, want)
		}
	}
}
