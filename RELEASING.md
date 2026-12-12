# Releasing c4-operator

A release is a pushed tag `vX.Y.Z`. The `release` workflow then tests,
builds the job images on a native runner per architecture and joins them
into multi-arch tags, runs the prebuilt tools' own tests against those
images (`make tool-tests`; a tool that fails stops the release), writes each
prebuilt tool's `tool.lock` pinning those images by digest (`make
tool-locks`), and runs GoReleaser (`.goreleaser.yaml`): the CLI for Linux
and macOS (amd64 and arm64), with the locked tools embedded in `c4-farm`,
the image `ghcr.io/avalanche-io/c4-operator:vX.Y.Z` for linux/amd64 and
linux/arm64, `install.yaml`, checksums, the Homebrew formulas (generated
for reference, not pushed), and a draft GitHub release to review and
publish by hand. Last it builds the sample set with the release's images
and attaches it. If that step fails, the `samples` workflow (Actions,
samples, Run workflow, with the tag) builds the tag's tree with main's
build script and replaces the set's assets, so it can run again safely.
`make release-snapshot` runs GoReleaser locally and publishes nothing; its
`c4-farm` has no tool locks, so its farm pins the images when it publishes.

**Before any tag, build the job and runtime images and see each pass:**
`make job-images runtime-images` (OCI archives in `bin/`, nothing pushed;
`JOBS=2` caps the long compiles). No pull request's checks build them: CI
and the kind e2e build the operator and tool images only, and the guard
test (`images/images_test.go`) reads each Dockerfile without building it.
So a Dockerfile that no longer builds is otherwise found by the release
workflow, after the tag is pushed.

## Upgrade notes

What a farm running an earlier build must do, or will notice, on upgrade.

- **Units have no network unless a tool declares one.** The queue now
  writes `c4-units-deny-egress` in every namespace with units: every unit
  pod, egress, no rule. Jobs that name no tool lose all network, DNS
  included: a plain `POST /jobs` job, MCP's raw image form, a tracker's job
  and any unit not naming a tool in `reasoning.tools`. Such a job says "this
  job names no tool, so it has no network: name a tool that declares one".
  Whatever a unit must reach goes in a tool's `needs.network`, as a network
  the farm admin defines in `c4-networks` (internal/hud/API.md, Networks).
- **Re-apply the egress proxy's manifest**, `config/egress/egress.yaml`
  (part of `install.yaml`): its ClusterRole now lists nodes and
  `servicecidrs`, which the proxy reads to refuse the cluster's own
  addresses. Without it the proxy keeps only its fixed list.
- **Apply the CRDs.** A WorkJob's `spec.tool` now carries the version's
  tree (`view`) and cannot change after the job is made.
- **Tool jobs made before the upgrade** that claim a network name no
  version, so their units not yet released are held ("names no version of
  it"). Submit them again through the tool (`c4 farm submit`).
- **An S3 store URL's prefix must end in "/".** Objects are stored as
  prefix + ID, as the c4 CLI stores them, so `s3://bucket/c4` put them
  beside the folder (`c4c4...`), not in it. Such a URL is now refused when a
  Project is applied (the CRD says why) and when a store opens. A Project
  also has at most 64 shards, and a shard URL at most 2,048 characters:
  bounds the API server needs to accept the rule. Apply the
  CRDs. A store already filled under a prefix without "/" is not opened by
  this build until its objects are moved under `prefix/`, once, with
  docs/install.md's recipe (Moving a store to a prefix ending in "/").
- **`ingest` and `import-git` accept temporary AWS credentials:**
  `AWS_SESSION_TOKEN` beside the keys, or a pod's web identity
  (`AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_ARN`). A machine's instance role
  is used only with `--aws-instance-role`. Projects' stores still use only
  their Secret's keys.
- **Add a lifecycle rule to S3 buckets** that aborts incomplete multipart
  uploads (`AbortIncompleteMultipartUpload`, a day is plenty). Uploads are
  aborted when they fail, but one whose start was lost in transit can't be.

### Changes since the commit before #41 (landed 2026-12-11 and 12)

What changed for a farm operator, one line per pull request, grouped by what the operator must do. **⚑ marks a change in how something already stored behaves**: an object, a record or a running job, as opposed to only new writes.

#### Read first: what can stop working at upgrade

Apply the CRDs and the admission policies (`install.yaml`). Then check these:

- **#45: a namespace listed by two Projects belongs to neither.** It stops placing jobs, and both Projects' people lose dev rights in it, until one Project drops it from `spec.namespaces`. Units already running there finish. To check beforehand: `kubectl get projects -o json | jq -r '[.items[] | .metadata.name as $p | .spec.namespaces[] | {ns: ., p: $p}] | group_by(.ns)[] | select(length > 1) | "\(.[0].ns): \(map(.p) | join(", "))"'`. No output means nothing changes.
- **#41: ⚑ jobs on a host pool with a writable input become not schedulable.** Give them a pool whose nodes run the node daemon, or mark the input `readOnly`. Units of such jobs that finished there before the upgrade wait for a capture report that c4-agent never writes. Marking the input `readOnly` lets them count as done, as before; their writes were never kept.
- **#43: a store URL with user info, in a Project or a flag, now fails to open.** Before, the user info was dropped. Move the credentials to the store's Secret. With no endpoint, a region AWS doesn't know (`US-EAST-1`) now fails at the first request, not when the store opens.
- **#53: `c4-operator import-git --listen` with no webhook secret stops at start.** An unset secret used to mean "no check": anyone who could reach the listener could make it fetch into the project's store.
- **#56: the listener's reads (`GET /refs`, `/commits/SHA`, `/chains/REF`) now need the secret too,** for example `Authorization: Bearer <secret>`. Without it they get 401.
- **#57: seven flags nothing passed are removed.** They are node and regional `--insecure-no-auth`, manager `--work`, `tree-id --expect` and `--hold`, `c4-operator mcp --agent`, and import-git `--store` (use `--shard`). A command still passing one stops with `flag provided but not defined`. `--insecure-no-auth` started the node's peer server and the regional store with no authorizer.
- **#52: re-apply the admission policies** (part of `install.yaml`). A node daemon or host runner may now write `c4.avalanche.io/unit-acts`. Without the new policies those writes are refused silently, on every pass, and a unit's signed controls are never seen as signed.

#### API changes, and how stored objects meet them

**Measured:** the API server ratchets CRD validation (envtest 1.37 and 1.32, 2026-12-12). An object stored under the old CRD meets a new rule only when a write changes the value the rule sits on. Metadata-only writes (a label) and status writes never do. So none of these rules breaks a stored object until someone edits the part the rule is on.

- **#50: a Shared Project with no `sharingGroup` is refused when written.** ⚑ A stored one behaves as Strict, as before, and is refused at its next change to `spec`; the rule sits on the whole spec. Also: `kubectl get projects` has no Ready column, ⚑ a stored Project's `status.conditions` and `observedGeneration` are pruned, and the manager's ClusterRole no longer has `projects/status`. To list such Projects: `kubectl get projects -o json | jq -r '.items[] | select(.spec.isolation == "Shared" and ((.spec.sharingGroup // "") == "")) | .metadata.name'`.
- **#58: a Materialization with `spec.source.configMapKeyRef.optional: true` is refused when written.** ⚑ A stored one keeps working, and is refused only when its `spec.source` changes.
- **#59: `karpenter` leaves the Pool burst providers.** ⚑ A stored Pool naming it is refused only when its `provider` changes. Meanwhile it never provisions, and #66 says so on the Pool. ⚑ Five fields nothing read or set are removed, and the API server prunes them from stored objects: Materialization `retainOnNode`, Party `document`, Tracker `owner`, TrackerDeadline `field`, TrackerTarget `milestone`. A client asking for strict field validation is refused when it writes one; others get a warning.
- **#65: a Project's typed `spec.work.escalation` is refused on write, and goes on or after 2027-01-12.** ⚑ A stored one keeps working: its values are read where `spec.work.policy.values` doesn't set the key (with both set, `policy.values` wins), and it's refused at its next change to the spec. The queue raises a Warning `TypedEscalation` on such a Project, once per generation, naming the four keys to move its values to.
- **#67: a Project's `spec.work.policy.values` are refused when written** with an unknown key, a value not in its key's form, a value over 1,024 characters, or more than 64 keys. ⚑ A stored bad entry passes every write that leaves `spec.work.policy` alone, and is refused when it changes (measured for the forms; the size bounds follow from the same ratcheting and were not measured separately).

#### Changes in how running work behaves

- **#46: ⚑ `status.allowed` records the last allow-node request carried out,** so a restart never repeats one. A job written before the field carries out its allow-node requests once more on its first load after the upgrade, as every restart did before, and never again (measured).
- **#47: a new leader rebuilds the scheduling policy's state** from decisions and pods before its first decision. A failover no longer starts the policy from nothing.
- **#44: the policy's trade between jobs takes a unit at most twice** (`MaxPreemptionsPerUnit`). Before, the cap never bound, and a unit could be preempted without end.
- **#49: publishing a farm tool grants it to every Project whose workloads read only granted trees.** That includes a Project with scope Store and a grant listed, whose Materialization of a newly offered tool was refused NotGranted before.
- **#42: a failed capture shows where people look:** NeedsPerson, reason `Capture`, with the node's error, on the job. Before, it was only in a pod annotation.
- **#69: ⚑ a volume whose node record won't read, or is missing while its upper holds output, is kept, never unmounted over and called done.** The node raises a Warning `CaptureStranded` on its Node with the pod named, and the queue raises NeedsCapture on the job. Nothing is captured, moved or deleted.
- **#72: ⚑ a unit's usage file is never written over when it can't be read.** The unit stores a note beside it, and the job's spend says "incomplete" (`status.spend.incomplete`; the tracker carries it beside the number).
- **#70: ⚑ a unit whose list of signed acts can't be read is refused when it signs,** "nothing was changed". The list is never signed over.
- **#74: a unit's notes (asks, answers) reach its pod only after its signed acts,** so a control the unit signed can no longer be booked "relayed, unsigned". This applies on the node and on a host runner.
- **#52: a unit's signed acts reach its pod** (with the policy above), so its controls are seen as signed.
- **#77: ⚑ a stopped unit that ran is recorded only after its node's capture report, however it ended,** as a succeeded unit always was. A model unit stopped as it ran has its tokens counted, where they were taken for none. Cost: a stopped unit is recorded, and so run again, only after its node's capture report, which for a unit with a large output is its upload time.
- **#79: one pod-annotation write, carrying the pod's UID.** A host runner can no longer write to a pod that took its pod's name.

#### Durability and safety, with no action needed

- **#68, #70, #71, #76: records are written durably,** synced with their directory, and each writer takes a temp name of its own. The records are the node's volume record, a unit's acts list, a unit's key, a checkout's git index, layer records, a session view's copy, c4-agent's usage files, c4-edges' output and the power slots file. A volume record that can't be saved fails the publish before any mount (#68). #71: a unit is given only a key that reads.
- **#76: modes are as they were, but now set exactly.** A file stated 0644 is 0644 under a stricter umask, where it was narrower before. A c4-unit preview, made with `os.Create`, is now 0644.
- **#54: a file that can't be read has no C4 ID.** The agent's workspace seal and the tree scan now fail naming it, where before it got the zero ID or was silently left out. Capture already refused it.
- **#55: the object cache removes a refused copy only if its bytes are not its ID's.** Before, a right copy committed after a wrong one could be evicted by a late refusal; that was an intermittent Linux test failure, now explained.
- **#66: a burst Pool whose provider this manager runs no actuator for gets a Warning `NoActuator`,** once per generation.
- **#78: a capture whose pod is gone raises a Warning `CaptureUnrecorded` on the Node,** naming the pod and the output's C4 ID, and counts in `c4_node_capture_total{result="unrecorded"}`, not as a capture.
- **#80: two notices.** A Project naming `sharingGroup` without `isolation: Shared` gets a Warning `SharingGroupNotUsed`: the group is not used. A Materialization whose include holds `**` gets a Warning `IncludeDoubleStar`: here `**` matches one path component, like `*`. Neither is refused.
- **#80: a patch writing a sequence is refused,** naming it, where before the range became a file named like it. Nothing the operator writes carries one.

#### No change for an operator
CI, tests, the simulator and internal moves: #48 (pin-move tests on their own API server), #51 (CI images pinned by digest), #60 (the simulator's Manual baseline state leaves the stored state document and the exported telemetry bundle; the policy stays), #61, #62, #63 (the e2e agent-interface phase prints its answer table on a mismatch), #64 (duplicate helpers removed, three PROGRESS rows corrected), #73 (the e2e fixture decides which training run yields).

Nothing in these notes depends on a question held for the maintainer.

## v0.1.0 checklist

Agents prepare the repository; they do not create repositories, push, or
change anything on GitHub. Everything marked **Maintainer** is the maintainer's to do.

### Before publishing

1. **Maintainer: approve how the history is published** (see
   [History](#history)). Recommended: option B.
2. **Maintainer: approve the image path** `ghcr.io/avalanche-io/c4-operator`. A
   different path means editing `config/release/kustomization.yaml`,
   `.goreleaser.yaml`, `Makefile` (`REGISTRY`) and the docs.
3. **Maintainer: confirm the license and contacts**: Apache-2.0, "Copyright 2026
   Joshua Ian Kolden" (as in c4 and c4git), and `c4dev@avalanche.io` for
   security reports and conduct (as in c4).
4. Agent: follow `docs/quickstart.md` word for word with `c4 farm up` on a
   machine with only Docker (`--image-archive` for the locally built
   operator image), run `hack/e2e/p7.sh` (provenance with a signer per entity),
   and `make release-snapshot` (builds the images; publishes nothing).

### On GitHub

5. The tap is `github.com/mrjoshuak/homebrew-tap` (`mrjoshuak/tap`), which
   exists already, until Avalanche-io is part of the service offering. It
   holds one formula, the C4 suite's `Formula/c4.rb`, which carries the
   farm tools, so `brew install mrjoshuak/tap/c4` brings c4, `c4 farm`,
   c4-agent and c4-unit. The C4 lead writes it from the suite's release.
   This release pushes nothing to the tap and generates no formula.
6. Done already: `github.com/Avalanche-io/c4-operator` is public, with
   `main` pushed.
7. **Maintainer: settings.**
   - Security: enable private vulnerability reporting (SECURITY.md points
     to it).
   - Actions: allow GitHub Actions; under Workflow permissions, allow
     workflows to write packages (the release workflow pushes to GHCR with
     `GITHUB_TOKEN`).
   - Branches: protect `main`, requiring the `ci` checks.
8. Wait for the `ci` workflow on `main` to pass: verify, unit and envtest,
   privileged Linux tests, build.

### The release

9. **Maintainer: tag and push.**
   ```sh
   git tag -a v0.1.0 -m "c4-operator v0.1.0"
   git push origin v0.1.0
   ```
   The `release` workflow builds and pushes the images and drafts the
   release.
10. **Maintainer: check the GHCR packages are public**: Packages, `c4-operator`,
    each `c4-job-*` and each `c4-runtime-*`. GHCR gives a new package its
    own visibility, private unless the organization's default is public,
    even when the repository is public; set any private one Public under
    Package settings, Change visibility, and connect each to the repository
    if GitHub has not. This is needed once, for the first release.
11. **Maintainer: review and publish the draft release** (notes, `install.yaml`,
    archives, checksums).
12. **The C4 lead: the tap.** Once the draft is published, it builds the
    C4 suite on this release and writes the suite's `c4.rb` to the tap;
    `brew install` works from then on (the repository is public already).
13. Smoke test from a clean machine with the published images: `brew
    install mrjoshuak/tap/c4`, then `c4 farm` (help, exit 0), `c4-agent
    help`, `c4-unit` (its usage, exit 2) and `c4 farm agents`; the
    quickstart; and `kubectl apply -f
    https://github.com/Avalanche-io/c4-operator/releases/download/v0.1.0/install.yaml`.
14. **Maintainer, optional:** the repository description and topics (kubernetes,
    operator, csi, vfx, render-farm, content-addressed-storage, provenance,
    mcp), the cccc.io link, and pinning it on his profile.

## History

The history was audited on 2026-10-16 (60 commits, branches `mvp` and `v2`;
`mvp` is an ancestor of `v2`):

- gitleaks over every commit and the working tree: no secrets. The MinIO
  credentials in `hack/e2e` and `config/samples/quickstart` are for local
  kind clusters only.
- No personal paths, machine names, network addresses, Sphere references or
  client names. Studios named in the docs are public references (Netflix's
  published guidance for partners, Sony's C2PA cameras, Pixar's render queue
  as a UI reference).
- No large files: the largest blob is 1.4 MiB; the packed repository is
  26 MiB.
- Every commit is by the maintainer's own Git identity.
- One internal working note from the development sessions,
  `HANDOFF-v2.md`, is in the history from its introduction (be24446) to
  157703c. It was not written for publication. The public history was made
  with option B on 2026-10-16, so the note is in no published commit.

Options:

- **A. Publish as is.** The handoff note stays readable in the history.
- **B. Drop the note from the history (recommended).** In a fresh clone,
  so the local repository keeps everything:
  ```sh
  git clone --no-local --branch v2 /path/to/c4-operator /tmp/c4-operator-publish
  cd /tmp/c4-operator-publish
  git branch -m v2 main
  git filter-repo --invert-paths --path HANDOFF-v2.md --refs main
  ```
  Commits from be24446 on get new IDs. Three IDs that the docs cite
  (`hack/e2e/out/results.md`, `REPORT-v2.md`: 1f0a287, afd7741, 46ea151) are
  then updated from `.git/filter-repo/commit-map` in one more commit. The
  story of the work, 60 one-line commits, is kept.
- **C. One squashed commit.** The simplest public history; the commit
  history is lost, and the docs' commit IDs must be reworded.
