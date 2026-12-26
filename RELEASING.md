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
- **⚑ Parallel units whose writes don't commute now fail the job.**
  - **What changes:** two units of one job that neither must follow (the unit graph's `After`; between jobs, `dependsOn`) and that leave one path differently used to fold with the later write kept and a line in `status.output.conflicts`. "Differently" means other bytes, another executable bit, a removal against a write, a file against a folder, or a folder removed against a write under it. Now the second fold is refused, that unit fails and isn't retried, and the job fails. Its status names the path, both units, and the refused unit's changeset and task record, which stay in the store for a person to resolve by hand.
  - **Not reported any more:** identical writes, which were listed as conflicts before.
  - **Not affected:** agent bundles on host runners, which are never captured or folded.
  - **Before upgrading,** list jobs whose status shows a conflict: `kubectl get workjobs -A -o json | jq -r '.items[] | select((.status.output.conflicts // []) | length > 0) | "\(.metadata.namespace)/\(.metadata.name)"'`. The list over-reports, since it includes identical writes. Give each such job's units disjoint output paths, or order the units that build on one another.
  - **A job already running** keeps the folds it has taken. Those folds record nothing of what they wrote, so new folds are not checked against them. The job's status says so once ("folds from before this build record no effects"). Folds made after the upgrade are checked against each other.
- **A job submitted through the console with an input from another job (`fromJob`) is stored as written:** its upstream is no longer copied into `spec.dependsOn`, and it waits on it all the same (a `fromJob` is a dependency). Jobs already stored keep the copy. Two submissions of one request, one before and one after the upgrade, give different spec digests.
- **The manager refuses to start unless it runs as `c4-manager` in `c4-system`,** saying who the API server says it is and who the admission policies trust. Installed any other way it already had its own writes refused by those policies, without a word about why; `install.yaml` installs it right. `POD_SERVICE_ACCOUNT` is no longer read.
- **A Materialization's status shows only its latest resolution.** One that ends before Ready, or whose source can't be read, no longer keeps an earlier resolution's view, layers, counts or signed record; one that finds content missing shows the view it reached and no record. `status.rootID` and the `Resolved` and `ContentAvailable` conditions are gone (nothing read them, and `ContentAvailable` could stay true for a resolution that failed); the `Ready` condition's reason says why it isn't ready (`SourceUnavailable` or `ResolveFailed`, `ContentMissing`, and the rest). A stored Materialization loses `rootID` and the two conditions at its next status write. A script that waits on the `Resolved` or `ContentAvailable` condition must wait on `Ready` instead and read its reason (`SourceUnavailable` or `ResolveFailed` where it waited on `Resolved`, `ContentMissing` where it waited on `ContentAvailable`); none in this repository did, but one outside it may. `rootID` is gone and nothing in status replaces it: it was the C4 ID of the source's description (its root listing as stated), not of the view, and `status.viewID` is a different value (the view pods mount, with times null and a mode kept only for the executable bit and links), equal to it only for a whole view named by its C4 ID, where both are `spec.source.id`. A script that compared `rootID` with a c4m's ID must compute that ID from the c4m itself, never read `viewID` in its place.
- **A source record named on a Materialization after it was Ready is now checked.** Adding, changing or removing the `c4.avalanche.io/source-record` annotation resolves it again: a record that doesn't vouch for its source fails it (`SourceRecordInvalid`), as it always did at creation. Before, such a change was never looked at, and the status said nothing of the record.
- **A folder whose C4 ID names a patch over a base is refused.** A Materialization's source that carries a folder by reference under the byte ID of a changeset (an object that opens with a bare C4 ID) used to resolve with the changeset's own entries mounted as the folder's contents, its base never read. It now reads `Ready` false, `ResolveFailed`, "the folder PATH names ID, which is a patch over a base, not a listing". A folder line must carry the C4 ID of the folder's own listing.
- **A source whose patch restates a folder the folder doesn't hold is refused.** A Materialization's source chain or changeset whose folder line (one a section adds or changes, with children under it) states a size or C4 ID its contents don't give now reads `Ready` false, `ResolveFailed`, "the folder PATH states size … and C4 ID …; what it holds after the section gives size … and C4 ID …". This includes a changeset the operator stored before 2026-11-17, when a folder's size was written under the earlier size rule over children whose sizes were null. Import the project again to bring it back.
- **A captured unit that exits 0 having produced nothing now fails** (cause `output`, `NoOutput`), retried within the job's budget. A unit is captured when its job mounts any input writable, which is the default at every door. A job that expects no output should mount its inputs `readOnly: true`; a step that rightly changes nothing should leave its summary (`.c4/done`). Units captured by a node from before this release (no `reused` in `output-changes`) are not judged, so the rule takes effect as nodes are upgraded. To find jobs that succeeded before and would now fail, this lists every succeeded job with a writable input whose output has fewer folds than succeeded units; it over-counts (it includes units with no pod, such as waits, and units whose only output is a summary, verdict or other control file), so read each job's index (`GET /trace`) before acting: `kubectl get workjobs -A -o json | jq -r '.items[] | select(.status.phase=="Succeeded" and ([.spec.inputs[]? | select(.readOnly|not)] | length > 0) and ((.status.output.changesets // 0) < ((.status.units.succeeded // 0) - (.status.units.reused // 0)))) | .metadata.namespace + "/" + .metadata.name'`.
- **A unit that succeeded no longer keeps its resume view.** A view saved at a yield, a question, a usage limit or a rework is spent when the attempt after it succeeds: `status.resume` no longer names it, and a requeue of the finished unit runs from the job's view, where it used to continue from that old checkpoint. A unit that hasn't succeeded keeps it: its retry and a requeue continue from its last safe point, as before. A job stored before this release is read the same way: a finished unit's view is dropped when the job is loaded.
- **Add a lifecycle rule to S3 buckets** that aborts incomplete multipart
  uploads (`AbortIncompleteMultipartUpload`, a day is plenty). Uploads are
  aborted when they fail, but one whose start was lost in transit can't be.

### Changes since the commit before #41 (landed 2026-12-11 to 13)

What changed for a farm operator, one line per pull request, grouped by what the operator must do. **⚑ marks a change in how something already stored behaves**: an object, a record or a running job, as opposed to only new writes.

#### Read first: what can stop working at upgrade

**Apply the CRDs and the admission policies.** `install.yaml` carries the operator's CRDs and policies. The Tracker and TrackerLink CRDs ship in `c4-sync.yaml`, so #59's three tracker fields are pruned only when that file is applied. Then check these:

- **#45: a namespace listed by two Projects belongs to neither.**
  - It stops placing jobs, and both Projects' people lose dev rights in it, until one Project drops it from `spec.namespaces`. Units already running there finish.
  - To check beforehand: `kubectl get projects -o json | jq -r '[.items[] | .metadata.name as $p | .spec.namespaces[] | {ns: ., p: $p}] | unique | group_by(.ns)[] | select(length > 1) | "\(.[0].ns): \(map(.p) | join(", "))"'`. No output means nothing changes; a Project listing a namespace twice doesn't count.
- **#41: ⚑ jobs on a host pool with a writable input become not schedulable.** Give them a pool whose nodes run the node daemon, or mark the input `readOnly`. Units of such jobs that completed there before the upgrade wait for a capture report that c4-agent doesn't write for a completed unit. Marking the input `readOnly` lets them count as done, as before; their writes were never kept.
- **#43: an `s3://` store URL with user info, in a Project or a flag, now fails to open.** Before, the user info was dropped. Move the credentials to the store's Secret. With no endpoint, a region AWS doesn't know (`US-EAST-1`) is no longer refused when the store opens.
- **#52 with #74: re-apply the admission policies** (part of `install.yaml`).
  - Without them, a signing unit's asks and answers are not relayed at all: since #74 a unit's notes go only in a pass whose acts relay held, and the old policies refuse the acts.
  - A host runner's pass then ends before steer, the notes and the safe point.
  - The node logs every such pass ("acts not relayed; the unit's notes wait for the next pass").
  - With them, a node daemon or host runner may write `c4.avalanche.io/unit-acts`.
- **#53: `c4-operator import-git --listen` with no webhook secret stops at start.** An unset secret used to mean "no check": anyone who could reach the listener could make it fetch into the project's store.
- **#56: the listener's reads (`GET /refs`, `/commits/SHA`, `/chains/REF`) now need the secret too,** for example `Authorization: Bearer <secret>`. Without it they get 401.
- **#57: seven flags are removed.**
  - The flags: node and regional `--insecure-no-auth`, manager `--work`, `tree-id --expect` and `--hold`, `c4-operator mcp --agent`, and import-git `--store`.
  - `--store` was import-git's first name for the shard; use `--shard`.
  - A command still passing one stops with `flag provided but not defined`.
  - `--insecure-no-auth` started the node's peer server and the regional store with no authorizer.
- **#82 and #86: ⚑ a stored Shared Project with no `sharingGroup` (#50) is refused at its next change to its spec, the HUD's grant of a farm tool included.**
  - Before #82, one such Project also stopped the tool reaching every Project after it by name.
  - Since #82, the others are granted, and the refused one is said on it (`ToolGrantRefused`).
  - A stored typed `spec.work.escalation` (#65) was refused the same way. Since #86 its rule sits on `spec.work`, so such a Project takes tool grants again.
  - Find either kind with the jq lines under #50 and #65 below, and fix them.

#### API changes, and how stored objects meet them

**The API server ratchets CRD validation:** an object stored under an older CRD meets a new rule only when a write changes the value the rule sits on, and a metadata-only write (a label) never does.
- **In this repository's tests:**
  - `TestAStoredBadPolicyValueMeetsTheRuleOnlyWhenPolicyChanges` measures #67's rule;
  - `TestAStoredProjectANewRuleBreaksIsRefusedAToolGrant` (#82, #86) measures #50's and #65's: a label writes; for #50's a change to `spec.grants` is refused; for #65's, since #86, it's written and a change to `spec.work` is refused.
  - Both run on envtest 1.37.
- **By hand, 2026-12-12, on envtest 1.37 and 1.32:** #50's, #58's and #59's rules, each object stored under the old CRD and then updated, as recorded in those pull requests.
- **What follows from the ratcheting and was not measured here:** the refusals described below for #58 and #59, the pruning of removed fields, and strict field validation refusing a removed field where other clients get a warning.

- **#50: a Shared Project with no `sharingGroup` is refused when written.**
  - ⚑ A stored one behaves as Strict, as before, and is refused at its next change to `spec`; the rule sits on the whole spec. That includes the HUD's tool grant (#82).
  - To list them: `kubectl get projects -o json | jq -r '.items[] | select(.spec.isolation == "Shared" and ((.spec.sharingGroup // "") == "")) | .metadata.name'`.
  - Also: `kubectl get projects` has no Ready column, ⚑ a stored Project's `status.conditions` and `observedGeneration` are pruned, and the manager's ClusterRole no longer has `projects/status`.
- **#58: a Materialization with `spec.source.configMapKeyRef.optional: true` is refused when written.** ⚑ A stored one keeps working, and is refused only when its `spec.source` changes.
- **#59: `karpenter` leaves the Pool burst providers.**
  - ⚑ A stored Pool naming it is refused only when its `provider` changes. Meanwhile it never provisions, and #66 says so on the Pool.
  - ⚑ Five fields nothing read or set are removed, and the API server prunes them from stored objects: Materialization `retainOnNode`, Party `document`, Tracker `owner`, TrackerDeadline `field`, TrackerTarget `milestone`. The three tracker fields need `c4-sync.yaml` applied.
  - A client asking for strict field validation is refused when it writes one; others get a warning.
- **#65: a Project's typed `spec.work.escalation` is refused on write, and goes on or after 2027-01-12.**
  - ⚑ A stored one keeps working: its values are read where `spec.work.policy.values` doesn't set the key, and with both set, `policy.values` wins.
  - Since #86 it's refused only at its next change to `spec.work`: it takes tool grants and other spec edits, and a change to `spec.work` must move the values and remove the field together (measured). Before #86 the rule sat on the whole spec, and any spec change was refused, the HUD's tool grant included (measured, #82).
  - The queue raises a Warning `TypedEscalation` on such a Project, naming the four keys to move its values to.
  - To list them: `kubectl get projects -o json | jq -r '.items[] | select(.spec.work.escalation != null) | .metadata.name'`.
- **#67: a Project's `spec.work.policy.values` are refused when written** with an unknown key, a value not in its key's form, a value over 1,024 characters, or more than 64 keys. ⚑ A stored bad entry passes every write that leaves `spec.work.policy` alone, and is refused when it changes. That was measured for the forms; the size bounds follow from the same ratcheting.

**The queue's and the HUD's Warnings** in these notes (`TypedEscalation`, `NoActuator`, `ToolGrantRefused`, `SharingGroupNotUsed`, `IncludeDoubleStar`) are each said once per generation of their object. The memory is the process's, so a restart or a new leader says them again.

#### Changes in how running work behaves

- **#46: ⚑ `status.allowed` records the last allow-node request carried out,** so a restart never repeats one. A job written before the field carries out its allow-node requests once more on its first load after the upgrade, as every restart did before, and never again (measured).
- **#47: a new leader rebuilds the scheduling policy's state** from decisions and pods before its first decision. A failover no longer starts the policy from nothing.
- **#44: the policy's trade between jobs takes a unit at most twice** (`MaxPreemptionsPerUnit`). Before, the cap never bound, and a unit could be preempted without end. The count is kept per unit in status and carried across a failover (`preempt-count`, below); before that change a failover rebuilt it from a job's newest 16 decisions, and a unit taken twice could be taken a third time (measured).
- **`preempt-count`: ⚑ a unit's preemptions are counted once, per unit, and survive a failover.** `status.unitPreemptions` carries each unit's count and `status.preemptions` its sum. Both count only the trade's requests (reclaim-nominal, restore-feasibility, guard-unit), net of a request withdrawn at the unit's safe point; a hold-stop, a suspend or a pool shrinking no longer counts in `status.preemptions`. A job's status written before this is read once from its kept decisions. The queue's stop of a unit that has not yielded by its deadline is now a signed `stop` decision with reason `yield-deadline`, so the book tells it from a yield in time. **Released v0.2.2 has no working cap:** the policy is told 0 for every unit.
- **#49: ⚑ publishing a farm tool grants it to every Project whose workloads read only granted trees.**
  - That includes a Project with scope Store and a grant listed, whose Materialization of a newly offered tool was refused NotGranted before.
  - On its first pass after the upgrade, the HUD also grants tools already offered to the stored Projects this now covers.
- **#82: one Project that fails no longer stops a farm tool reaching the rest.** That covers a store it can't reach, or a grant the API refuses. Each is tried again on the next pass, and a refused grant raises a Warning `ToolGrantRefused` on that Project with the API's message.
- **#42: a failed capture shows where people look:** NeedsPerson, reason `Capture`, with the node's error, on the job. Before, it was only in a pod annotation.
- **#69: ⚑ a volume whose node record won't read, or is missing while its upper holds output, is kept, never unmounted over and called done.**
  - The node raises a Warning `CaptureStranded` on its Node, relating the pod by UID.
  - The job shows NeedsPerson, reason `Capture`.
  - Nothing is captured, moved or deleted.
- **#72: ⚑ `c4-unit usage` never writes over a usage file it can't read.**
  - It stores a note beside it, and the job's spend says "incomplete" (`status.spend.incomplete`).
  - The tracker syncer logs it once; the HUD snapshot carries it. No tracker adapter shows it yet.
  - c4-agent writes its own session's file whole each turn, as before.
- **#70: ⚑ a unit whose list of signed acts can't be read is refused when it signs,** "nothing was changed". The list is never signed over.
- **#74: a unit's asks and answers reach its pod only after its signed acts,** so a signed ask or answer can no longer be booked "relayed, unsigned". This applies on the node and on a host runner.
- **#84: the same holds for a safe point that opens a wait:** it is read before the acts and relayed only in a pass whose acts relay held, so a signed wait can no longer be booked "relayed, unsigned".
- **#52: a unit's signed acts reach its pod** (with the policies above), so its controls are seen as signed.
- **#77: ⚑ a stopped unit that ran is recorded only after its node's capture report, however it ended,** as a succeeded unit always was.
  - "Ran" means its job has a writable input and one of its containers started.
  - The wait lasts while its node exists; a pod whose node is gone is recorded as before.
  - A model unit stopped as it ran has its tokens counted, where they were taken for none.
  - Cost: a stopped unit is recorded, and so run again, only after its node's capture report, which for a unit with a large output is its upload time.
- **#79: one pod-annotation write, carrying the pod's UID.** A host runner can no longer write to a pod that took its pod's name.

#### Durability and safety, with no action needed

- **#68, #70, #71, #72, #76: records are written durably,** synced with their directory, and each writer takes a temp name of its own.
  - The records: the node's volume record, a unit's acts list, a host unit's key and `unit.json`, the keystore's key and its link, a checkout's git index, c4-unit's `usage.json` and its `usage-incomplete` note, layer records, a session view's copy, c4-agent's usage files, c4-edges' output and the power slots file.
  - A volume record that can't be saved fails the publish before any mount (#68).
  - #71: a unit is given only a key that reads.
- **Modes, #70 and #76:**
  - The acts list went from 0644 to 0600 in #70. It's read by the unit's own account and by the node daemon, which runs as root.
  - Every other file keeps its mode, now set exactly: a file stated 0644 is 0644 under a stricter umask, where it was narrower before.
  - A c4-unit preview, made with `os.Create`, is now 0644.
- **#54: a file that can't be read has no C4 ID.** The agent's workspace seal and the tree scan now fail naming it, where before it got the zero ID or was silently left out. Capture already refused it.
- **#55: the object cache removes a refused copy only if its bytes are not its ID's.** Before, a right copy committed after a wrong one could be evicted by a late refusal; that was an intermittent Linux test failure, now explained.
- **#66: a burst Pool whose provider this manager runs no actuator for gets a Warning `NoActuator`.**
- **#78: a capture that changed something and found its pod gone raises a Warning `CaptureUnrecorded` on the Node,** naming the pod and the output's C4 ID, and counts in `c4_node_capture_total{result="unrecorded"}`, not as a capture. A capture of nothing with its pod gone is logged and counted `empty`.
- **#80: two notices, neither a refusal.** A Project naming `sharingGroup` without `isolation: Shared` gets a Warning `SharingGroupNotUsed`: the group is not used. A Materialization whose include holds `**` gets a Warning `IncludeDoubleStar`: here `**` matches one path component, like `*`.
- **#80: a patch writing a sequence is refused,** naming it, where before the range became a file named like it. Nothing the operator writes carries one.
- **#83: ⚑ every control the HUD recorded on a cluster-scoped object left no Event, since v0.1.0.**
  - The objects: a Node disabled or enrolled, a Party's changes, a deployment binding, a capacity request.
  - The API server refused the Event, which the HUD had put in its own namespace, so the book's view of a Node or a capacity request never showed the control.
  - The signed farm book was unaffected.
  - These Events now go in `default`. Party and deployment-binding control Events are made now, but nothing in the HUD reads them yet.

#### Small changes an operator may notice
- **#60:** the simulator's Manual baseline state leaves the stored state document and the exported telemetry bundle (`ManualCheck`, `ManualBumped`). Those fields never held anything on a farm.
- **#64:** one error message is shorter: "this store does not re-file a wrong object" no longer adds ": it repairs its own".
- **#89: the HUD's Owners tab offers Bind and New owner to the farm binding's owner,** which it never did: `GET /api/v1/bindings` now says `mayBind`, by the rule the bind route decides with. On a HUD with no signer, a person who may write bindings but is not the farm binding's owner is now told 403, where before it was 503.
- **#91: the "could not be signed" message changes its words,** in c4-unit and the host runner's log: "the farm takes it unsigned (strict accountability, not built, would refuse it)", where it named that planned work by a code, as if it were in force.
- **#90: the DCC submitters name a tree holding a symlink, or a folder holding one, by the farm's own ID.** They had differed since 2026-11-17. No submission met it, since the panels never add a link.

#### No change for an operator
CI, tests, the simulator and internal moves: #48 (pin-move tests on their own API server), #51 (CI images pinned by digest), #61, #62, #63 (the e2e agent-interface phase prints its answer table on a mismatch), #73 (the e2e fixture decides which training run yields), #81 (comments, docs and test fixtures name roles and example addresses), #85, #91 and #92 (citations of documents outside the repository, planning codes and wrong section numbers become what they say), and #87 and #88 (the DCC tests run a C4 program only with a home and store of their own, and CI builds `bin/c4-operator` for them in #90).

For anyone who runs the DCC tests by hand (`python -m pytest integrations/dcc`): before #87, `test_identify_against_the_cli` stored 3 MiB of random bytes in the store of the machine running it, wherever a `c4` was installed. Now every test runs with a home and store of its own, and a test that hands a C4 program, or any program, a home or store outside its scratch folder fails before the program runs (#87, #88).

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
