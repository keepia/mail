package agent

import (
	"errors"
	"io/fs"
)

// checkStaging validates the whole finite directory before removing any entry.
// Even obsolete files must satisfy the same private type/owner/mode/link rules.
func (a *Agent) checkStaging() error {
	if a.staging.CheckNames(stageNames()) != nil {
		return ErrRecovery
	}
	for _, name := range stageNames() {
		if e := a.staging.Check(name, 0600); e != nil && !errors.Is(e, fs.ErrNotExist) {
			return ErrRecovery
		}
	}
	return nil
}

// clearStaging starts a fresh candidate from its exact manifest. Partial fetches
// stay observable until this next attempt; no state or active output lives here.
func (a *Agent) clearStaging() error {
	if e := a.checkStaging(); e != nil {
		return e
	}
	for _, name := range stageNames() {
		if e := a.staging.Remove(name, 0600); e != nil && !errors.Is(e, fs.ErrNotExist) {
			return ErrRecovery
		}
	}
	return nil
}

// retireStage is used only with a compiled name after its final file read/copy.
// A failed unlink/fsync is a recovery refusal, never publication completion.
func (a *Agent) retireStage(name string) error {
	if a.staging.Remove(name, 0600) != nil {
		return ErrRecovery
	}
	return nil
}
