package main

import (
	"bytes"
	"strings"
	"testing"
)

// recordUploadCI is a workflow outside release.yml with one job that
// builds with bake (its job env sets the build record switch, #15) and
// one that does not (it needs no switch).
const recordUploadCI = `on: pull_request
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-24.04
    env:
      BAKE_TARGET: postfix
      DOCKER_BUILD_RECORD_UPLOAD: "false"
    steps:
      - run: ` + bakeCheckRun + `
      - id: build
        uses: docker/bake-action@59cb1203cd42bcefd40a1b6d73b589e48c86040e # v7.5.0
        with:
          source: .
          targets: ${{ env.BAKE_TARGET }}
  other:
    runs-on: ubuntu-24.04
    steps:
      - run: echo other
`

// TestBuildRecordUpload15 (#15): in every workflow, a job that builds with
// bake sets DOCKER_BUILD_RECORD_UPLOAD in its job env, to exactly the
// literal string "false", so docker/bake-action uploads no build record
// (*.dockerbuild) as a public artifact. Not in the workflow env, not on
// the bake step, not an expression, not the boolean. rule 7's side, for
// release.yml's four bake jobs, is in releaseCases (fail-15-*).
func TestBuildRecordUpload15(t *testing.T) {
	const line = "      DOCKER_BUILD_RECORD_UPLOAD: \"false\"\n"
	value := func(v string) string {
		return strings.Replace(recordUploadCI, line, "      DOCKER_BUILD_RECORD_UPLOAD: "+v+"\n", 1)
	}
	const (
		missing = "ci.yml:5: job build: a job that builds with bake sets DOCKER_BUILD_RECORD_UPLOAD: \"false\" in its job env, so docker/bake-action uploads no build record (#15)"
		wrong   = "ci.yml:5: job build: job env DOCKER_BUILD_RECORD_UPLOAD must be exactly the string \"false\" (#15), got "
	)
	cases := []struct {
		name string
		wf   string
		want []string
	}{
		{"pass", recordUploadCI, nil},
		{"pass-single-quoted", value("'false'"), nil},
		{"fail-missing", strings.Replace(recordUploadCI, line, "", 1), []string{missing}},
		{"fail-true", value(`"true"`), []string{wrong + "true"}},
		{"fail-empty", value(`""`), []string{strings.TrimSpace(wrong)}},
		{"fail-capital", value(`"FALSE"`), []string{wrong + "FALSE"}},
		{"fail-boolean", value("false"), []string{wrong + "false"}},
		{"fail-number", value("0"), []string{wrong + "0"}},
		{"fail-expression", value("${{ 'false' }}"), []string{wrong + "${{ 'false' }}"}},
		{"fail-expression-in-string", value(`"${{ github.event_name == 'push' && 'true' || 'false' }}"`), []string{wrong + "${{ github.event_name == 'push'"}},
		{"fail-workflow-env", strings.Replace(strings.Replace(recordUploadCI, line, "", 1), "jobs:\n", "env:\n  DOCKER_BUILD_RECORD_UPLOAD: \"false\"\njobs:\n", 1),
			// Two lines down: the workflow env stands before the jobs.
			[]string{"ci.yml:7: job build: workflow env DOCKER_BUILD_RECORD_UPLOAD is not allowed in a job that builds with bake", strings.Replace(missing, "ci.yml:5:", "ci.yml:7:", 1)}},
		{"fail-bake-step-env", strings.Replace(strings.Replace(recordUploadCI, line, "", 1), "          targets: ${{ env.BAKE_TARGET }}\n", "          targets: ${{ env.BAKE_TARGET }}\n        env:\n          DOCKER_BUILD_RECORD_UPLOAD: \"false\"\n", 1),
			[]string{"ci.yml:5: job build: the docker/bake-action step has its own env", missing}},
		// An env that is not a mapping is reported as such (D2 and rule 5),
		// not again as lacking the switch.
		{"fail-env-expression", strings.Replace(recordUploadCI, "    env:\n      BAKE_TARGET: postfix\n"+line, "    env: ${{ fromJSON('{}') }}\n", 1),
			[]string{"ci.yml:5: job build: job env is not a mapping", "ci.yml:5: job build: the job env is not a mapping"}},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if seen[c.name] {
				t.Fatal("duplicate case name")
			}
			seen[c.name] = true
			if c.name != "pass" && c.wf == recordUploadCI {
				t.Fatal("the case changes nothing")
			}
			root := t.TempDir()
			write(t, root, "Dockerfile", pinnedSyntaxLine+pinnedFrom)
			write(t, root, ".github/workflows/ci.yml", c.wf)
			var out, errOut bytes.Buffer
			code := run([]string{root}, &out, &errOut)
			if want := min(len(c.want), 1); code != want {
				t.Fatalf("exit %d, want %d:\n%s%s", code, want, out.String(), errOut.String())
			}
			if len(c.want) == 0 {
				return
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output lacks %q", w)
				}
			}
			if n := strings.Count(out.String(), "\n") - 1; n != len(c.want) {
				t.Errorf("%d findings, want %d", n, len(c.want))
			}
			if t.Failed() {
				t.Logf("output:\n%s%s", out.String(), errOut.String())
			}
		})
	}
}
