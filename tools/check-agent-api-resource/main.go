// check-agent-api-resource retains bounded native benchmark output and requires
// completion of both control workloads. Runner/container status is checked by
// the calling shell; a successful Go exit alone does not prove work executed.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const maxOutput = 256 << 10

var logPrefix = regexp.MustCompile(`^\s*resource_test\.go:[0-9]+: `)
var resourceResult = regexp.MustCompile(`^native_api cgroup_peak_bytes=([0-9]+) memory_limit=268435456 go_memory_limit=134217728 pids_limit=128 oom=0$`)

const tlsResult = "public_tls_overlap actual_cli_hash_export_import=3 assigned_edges=64 mode=imported active=1 T=2"

var completions = []string{
	"native_control_complete workload=agent_api assigned_edges=64 operators=20 held_readers=2 retired_lanes=0 actual_cli=0",
	"native_control_complete workload=public_tls assigned_edges=64 operators=20 held_readers=2 retired_lanes=0 actual_cli=3",
}

func validate(raw []byte) error {
	stage := 0
	resource, tls := false, false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(logPrefix.ReplaceAllString(line, ""))
		switch {
		case strings.HasPrefix(line, "--- SKIP:"), strings.HasPrefix(line, "--- FAIL:"), line == "FAIL":
			return errors.New("skipped or failed native workload")
		case strings.HasPrefix(line, "public_tls_overlap"):
			if stage != 1 || tls || line != tlsResult {
				return errors.New("invalid TLS CLI/import completion")
			}
			tls = true
		case strings.HasPrefix(line, "native_api cgroup_"):
			fields := resourceResult.FindStringSubmatch(line)
			if stage >= len(completions) || resource || len(fields) != 2 {
				return errors.New("missing or invalid native resource acceptance")
			}
			peak, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil || peak <= 0 || peak >= 256<<20 {
				return errors.New("native peak outside control budget")
			}
			resource = true
		case strings.HasPrefix(line, "native_control_complete"):
			if stage >= len(completions) || line != completions[stage] || !resource || (stage == 1 && !tls) {
				return errors.New("invalid or incomplete native workload completion")
			}
			stage++
			resource = false
		}
	}
	if stage == 0 {
		return errors.New("missing required original API workload completion")
	}
	if stage == 1 {
		return errors.New("missing required TLS workload completion")
	}
	if resource || !tls || !bytes.HasSuffix(raw, []byte("\n")) || !bytes.HasSuffix(bytes.TrimSpace(raw), []byte("\nPASS")) {
		return errors.New("missing final native acceptance or PASS")
	}
	return nil
}

func run(in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(in, maxOutput+1))
	if _, writeErr := out.Write(raw[:min(len(raw), maxOutput)]); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return errors.New("cannot read native workload output")
	}
	if len(raw) > maxOutput {
		return errors.New("native workload output exceeds 256 KiB")
	}
	return validate(raw)
}

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL agent API resource evidence:", err)
		os.Exit(1)
	}
}
