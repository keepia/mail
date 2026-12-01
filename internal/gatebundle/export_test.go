package gatebundle

// SetWriteStepHook injects an error after an actual filesystem step. Tests
// using this process-wide seam must not run in parallel and must restore it.
func SetWriteStepHook(h func(string) error) { afterWriteStep = h }
