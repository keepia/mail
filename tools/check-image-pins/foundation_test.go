package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The foundation adds an artifact; it must not move the production password
// fixture onto an image which has not yet implemented the lifetime contract.
func TestFoundationCIInventory(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct{ Image, Arch []string }
			}
			Env   map[string]string
			Steps []struct {
				ID, Run string
				Env     map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	build := wf.Jobs["docker-build"]
	if !slices.Equal(build.Strategy.Matrix.Image, []string{"keepia", "postfix", "unbound", "olefy", "sogo", "dovecot"}) ||
		!slices.Equal(build.Strategy.Matrix.Arch, []string{"amd64", "arm64"}) {
		t.Fatal("CI must build all six images on both native architectures")
	}
	if !strings.Contains(build.Env["BAKE_SET"], "(matrix.image == 'sogo' || matrix.image == 'dovecot') && 'min' || 'max'") {
		t.Fatal("native source builds must use mode=min")
	}
	interop, load, verify, bundle := -1, -1, -1, -1
	for i, step := range wf.Jobs["compose"].Steps {
		if step.Run == "sh scripts/edge-password-test.sh" {
			interop = i
		}
		if strings.Contains(step.Run, "for name in keepia postfix unbound olefy sogo dovecot; do") &&
			strings.Contains(step.Run, `docker load -i "$RUNNER_TEMP/images/image-$name-${{ matrix.arch }}/image.tar"`) {
			load = i
		}
		if step.ID == "dovecot" && step.Run == `BAKE_METADATA=$(cat "$RUNNER_TEMP/images/image-dovecot-${{ matrix.arch }}/metadata.json") GOENV=off GOFLAGS=-mod=readonly GOWORK=off go run ./tools/check-image-pins -verify-built` {
			verify = i
		}
		if strings.Contains(step.Run, "sh scripts/release-bundle.sh 99.0.0") &&
			strings.Contains(step.Run, "for n in mail mail-postfix mail-unbound mail-olefy mail-sogo mail-dovecot; do") {
			bundle = i
		}
		if _, ok := step.Env["KEEPIA_DOVECOT_IMAGE"]; ok {
			t.Fatal("#156 must not switch production consumers")
		}
	}
	if interop < 0 || load <= interop || verify <= load || bundle <= verify {
		t.Fatalf("keep vendor interop before loading and verifying the isolated artifact: interop=%d load=%d verify=%d bundle=%d", interop, load, verify, bundle)
	}
}

// Check resolved build policy, including wrong modes, rather than merely the
// workflow expression. The other four images retain their existing max cache.
func TestReleaseNativeCacheModes(t *testing.T) {
	for _, target := range []string{"keepia", "postfix", "unbound", "olefy", "sogo", "dovecot"} {
		for _, arch := range []string{"amd64", "arm64"} {
			for _, mode := range []string{"min", "max"} {
				t.Run(target+"/"+arch+"/"+mode, func(t *testing.T) {
					scope := "release-" + target + "-" + arch
					var findings []string
					checkReleaseTarget(func(f string, args ...any) { findings = append(findings, fmt.Sprintf(f, args...)) }, target,
						bakeTarget{Tags: []string{imageRepo(target) + ":0.2.0"}, CacheTo: []map[string]string{{"type": "gha", "mode": mode, "scope": scope}}},
						targetPolicy{cacheScope: scope, release: &releaseBuild{version: "0.2.0"}})
					wantMin := target == "sogo" || target == "dovecot"
					if (len(findings) == 0) != ((mode == "min") == wantMin) {
						t.Fatalf("cache mode policy: %v", findings)
					}
				})
			}
		}
	}
}
