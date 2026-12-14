# A copy from core's `master`, now the operator's own

This folder is a byte-for-byte copy of the vector `c4m/testdata/apply-from-vector`
at c4 commit 5f313dbed7c6ef315da1f7706cdcbf5c9cafae8e (2026-11-09), a
commit on core's `master` only; its own README.md is c4's. Core's release
line carries neither this vector nor `ApplyPatchFrom` (none at the release
line's tip as of 2026-12-13), so it is not a statement of what c4 rules: it
records the operator's own rule for a patch carried onto another target,
which the fold of a job's output depends on.
`TestThePatchReadersMeetTheSharedVector` reads it, projected into view
space: `ApplyPatchFrom` on every case, the resolver on the one whose
target is its base, and `TestThePatchReadersAgree` the two against each
other on all of them.

The restated-entry case (an entry restated with another mode and date is a
write, never a removal) is not in it; the test builds that case for itself.
