package publicationfixture

// ControlGoMemoryLimit is the real Compose control process's soft Go budget.
// It leaves room within the unchanged 256 MiB cgroup for a separate CLI's
// serialized Argon allocation and non-Go memory. The configuration test binds
// this expectation to the production template; native probes check the runtime.
const ControlGoMemoryLimit = 128 << 20
