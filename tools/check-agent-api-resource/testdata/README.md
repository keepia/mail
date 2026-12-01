# Native output regression fixtures

The stdout sections are from completed native resource workloads in CI44505834170
at `8616a5f566f23ee358a298e13e6e9cf3d91ea3f7`, AMD64 and ARM64. Transport timestamps
and GitHub job/step prefixes are removed; workload measurements are unchanged.
The overall CI run was red in an unrelated ARM protection-gate fixture.

The two `native_control_complete` lines in each fixture are **projected from the
new source contract**, inserted after the real native resource acceptance lines.
They were not emitted by that old run. These fixtures test output parsing and
shell control flow; they do not establish native acceptance of the new harness.
Root must run the corrected head, the TLS-only peak refusal and the omission
negative separately on both architectures, then restore and rerun the exact tree.
