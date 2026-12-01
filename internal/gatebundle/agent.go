package gatebundle

import (
	"errors"
	"io/fs"
	"strconv"

	"github.com/keepia/mail/internal/privatefile"
)

// MaxGeneration is the local writer counter bound, independent of logical G's
// signed-int64 range. Existing control Write keeps its historical recovery.
const MaxGeneration uint64 = maxGenerationValue

// NextGeneration computes max(file+1, reserved+1, logical G), refusing overflow
// before any write. G=0 is not a published desired state.
func NextGeneration(file, reserved uint64, generation int64) (uint64, error) {
	if generation < 1 || file >= MaxGeneration || reserved >= MaxGeneration {
		return 0, ErrRefused
	}
	return max(file+1, reserved+1, uint64(generation)), nil
}

// WriteWithFloor is the agent's single-writer publication entry point. reserve
// must durably record N in the agent journal before returning nil. On any error
// the agent must reserve a fresh number on retry, including after restart.
// Unlike control Write, corrupt/missing existing counters never use wall time.
func WriteWithFloor(dir string, b *Bundle, reserved uint64, generation int64, reserve func(uint64) error) (uint64, error) {
	content, err := encode(b)
	if err != nil {
		return 0, err
	}
	return PublishWithFloor(dir, BundleFile, content, reserved, generation, reserve)
}

// PublishWithFloor publishes a validated bundle or egress routes, with generation
// last. Callers must validate the complete role object before calling; names are
// a closed set. The durable pending marker retains the control-writer contract.
func PublishWithFloor(dir, name string, content []byte, reserved uint64, generation int64, reserve func(uint64) error) (uint64, error) {
	if (name != BundleFile && name != "egress.json") || len(content) == 0 || len(content) > maxBundle || reserve == nil {
		return 0, ErrRefused
	}
	d, err := privatefile.Open(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = d.Close() }()
	if err := d.Lock(); err != nil {
		return 0, err
	}
	if err := d.CheckNames([]string{name, name + ".tmp", GenerationFile, GenerationFile + ".tmp", pendingFile, pendingFile + ".tmp"}); err != nil {
		return 0, err
	}
	raw, err := d.Read(GenerationFile, maxGeneration, 0o444)
	var cur uint64
	if errors.Is(err, fs.ErrNotExist) {
		// A pristine volume is the only safe missing-counter case. A durable
		// reservation alone also proves this is no longer a first publication.
		if reserved != 0 {
			return 0, ErrRefused
		}
		for _, n := range []string{BundleFile, "egress.json", pendingFile, BundleFile + ".tmp", "egress.json.tmp", GenerationFile + ".tmp"} {
			mode := fs.FileMode(0o400)
			if n == GenerationFile+".tmp" {
				mode = 0o444
			}
			if e := d.Check(n, mode); !errors.Is(e, fs.ErrNotExist) {
				return 0, ErrRefused
			}
		}
	} else if err != nil {
		return 0, ErrRefused
	} else {
		if !generationPattern.Match(raw) {
			return 0, ErrRefused
		}
		cur, err = strconv.ParseUint(string(raw[:len(raw)-trailingNewline(raw)]), 10, 64)
		if err != nil {
			return 0, ErrRefused
		}
	}
	n, err := NextGeneration(cur, reserved, generation)
	if err != nil {
		return 0, err
	}
	if err := reserve(n); err != nil {
		return 0, err
	}
	if err := writeStep("reserved"); err != nil {
		return 0, err
	}
	// Every stage is recoverable by a higher reservation; a missing initial
	// counter after interruption is an explicit operator recovery refusal.
	if err := d.Write(pendingFile, nil, 0o400); err != nil {
		return 0, err
	}
	if err := writeStep("marker-durable"); err != nil {
		return 0, err
	}
	if err := d.Write(name, content, 0o400); err != nil {
		return 0, err
	}
	if err := writeStep("bundle-renamed"); err != nil {
		return 0, err
	}
	if err := d.Write(GenerationFile, []byte(strconv.FormatUint(n, 10)+"\n"), 0o444); err != nil {
		return 0, err
	}
	if err := writeStep("generation-renamed"); err != nil {
		return 0, err
	}
	if err := d.Remove(pendingFile, 0o400); err != nil {
		return 0, err
	}
	if err := writeStep("marker-removed"); err != nil {
		return 0, err
	}
	return n, nil
}
