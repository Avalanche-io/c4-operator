# schema: the submission and tool formats

Two formats sit above the operator's API, so that nobody who submits work or
wraps a tool writes Kubernetes objects:

- **a submission** (`c4: submit/1`): what to do for one piece of production,
  in the studio's terms: project, shot, the tree to start from, the jobs
  (each a tool over frames), how they follow each other, checks, approvals,
  who answers questions, and when it is due. No priority, no images;
- **a tool** (`c4: tool/1`): how one kind of work runs: the command for one
  unit, its parameters (OpenJD parameter definitions, plus `show`, `from` and
  `affectsOutput`), what it reads and writes, what it needs, how its progress
  and errors are read, and a test.

| file                                | what it is                                                                                                                                                                                                                 |
| ----------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `submit-1.schema.json`              | JSON Schema 2020-12 for a submission, served as `GET /schema/submit`                                                                                                                                                       |
| `tool-1.schema.json`                | JSON Schema 2020-12 for a tool, served as `GET /schema/tool`                                                                                                                                                               |
| `fixtures/farm.yaml`                | the farm the fixtures are checked against: projects, milestones, people, roles, tools                                                                                                                                      |
| `fixtures/submit/pass/`             | every worked submission in the format's design, and every fragment wrapped whole                                                                                                                                           |
| `fixtures/submit/slice1.yaml`       | the passing submissions the farm cannot lower yet, each with its exact refusals; it runs the rest                                                                                                                           |
| `fixtures/submit/fail/`             | submissions that must be refused, each with `<case>.expect.json`                                                                                                                                                           |
| `fixtures/tool/pass/<tool>/`        | every worked tool, the snippets wrapped whole, and the tools the submissions name                                                                                                                                          |
| `fixtures/tool/fail/`               | tools that must be refused, each with `<case>.expect.json`                                                                                                                                                                 |
| `chain-1.schema.json`               | JSON Schema for the accountability chain (`chain/1`) every signed record and book entry carries; `chain.go` has its type, `ParseChain` and `Line`, the chain read aloud                                                    |
| `fixtures/chain/`                   | chains that pass (each with its `.line.txt`, read with `names.yaml`) and chains refused, with their errors                                                                                                                 |
| `lock-1.schema.json`                | JSON Schema for `tool.lock` (`c4: lock/1`): each image a tool names, pinned by digest                                                                                                                                      |
| `card-1.schema.json`                | JSON Schema for a tree's card, `.c4/card.yaml` (`c4: card/1`): what the tree is, its source at a pinned commit or the job that made it, its licence; served as `GET /schema/card`                                          |
| `fixtures/card/`                    | cards that pass (a hub import, a job's output, an upload) and cards refused, with their errors                                                                                                                             |
| `act-1.schema.json`                 | JSON Schema for an act statement (`act/v1`): one act, signed by its actor's own key, which the HUD's control record cites; served as `GET /schema/act`                                                                     |
| `device-1.schema.json`              | JSON Schema for a device record (`device/v1`): one of a person's device keys as the farm enrolled it; served as `GET /schema/device`                                                                                       |
| `fixtures/act/`, `fixtures/device/` | acts that pass (a person's, a confirmed one, an agent's, a unit's, a relayed one, a submission, a device removal) and device records (each with a real P-256 key and proof), and both refused, with their errors           |
| `book-1.schema.json`                | JSON Schema for a farm book segment (`book/v1`): one sealed run of the farm-wide log of farm-level acts, signed by the queue; served as `GET /schema/book`; `book.go` has its type and `ParseBookSegment`                  |
| `fixtures/book/`                    | segments that pass (grants with a flag, the people's index adopted, refusals only) and segments refused, with their errors                                                                                                 |
| `request-1.schema.json`             | JSON Schema for a signed request (`request/v1`): one HTTP request signed by the client that sends it, never an act; served as `GET /schema/request`; `request.go` has its type, `ParseRequest`, `NewRequest` and `Matches` |
| `fixtures/request/`                 | requests that pass (a person's CLI, an agent, a host runner, a unit) and requests refused, with their errors                                                                                                               |
| `act.go`                            | `Act`, `Device`, `ParseAct`, `ParseDevice`, `ParamsID`, `DeviceID`, and `Canonical`, canonical JSON (RFC 8785)                                                                                                             |
| `types.go`                          | `Submission`, `Tool`, `Lock`, `Card` and their parts, as the lowering, the runner and the CLI read them                                                                                                                    |
| `parse.go`                          | `ParseSubmission`, `ParseTool`, `ParseLock`, `ParseCard`, `ToJSON`: the shape checked, errors in the farm's words                                                                                                          |
| `schema.go`                         | the embedded schemas and fixtures: `SubmitSchema()`, `ToolSchema()`, `LockSchema()`, `CardSchema()`, `Fixtures()`, `Cases()`                                                                                               |

## Two checkers, one set of answers

A schema checks a document's shape. The farm's check (`POST /submissions`,
`POST /tools`) adds what needs the farm: that an `after` names a job, that a
tool exists and takes the parameters given, that a format string names a
parameter, that a parameter with no default is given.

Each `expect.json` says which one refuses the case (`by: schema` or
`by: check`) and the exact errors the farm reports, path, message and fix:

```json
{"by": "check", "errors": [{"path": "jobs.movie.after",
  "message": "no job \"comp-v4\" in this submission",
  "fix": "jobs follow jobs by their key in the file; did you mean \"comp\"?"}]}
```

Paths are dotted, with list indexes in brackets (`params[1].type`).
`ParseSubmission` and `ParseTool` give every `by: schema` error in exactly
these words (every error, sorted by path), so the farm, the runner and the
CLI refuse a document alike. They read YAML or JSON, keep jobs in the order
written, keep dates as the text written, and refuse a key written twice.

`go test ./schema` checks that every passing fixture validates and parses,
that the parsers give each `by: schema` case's errors word for word and
agree with a full JSON Schema validator on every case, that every
`by: schema` case is refused for the reason it names (`schemaMentions`), that
every `by: check` case passes the schema (so it really needs the farm), and
that every tool a passing submission names is published in `farm.yaml`. The
farm's check is tested against the same fixtures in its own package.

## Personal keys: act/v1 and device/v1

Every act is signed by its actor's own key: a person's device key, an
agent's or a unit's own key, or, for a decision made in a tracker, the
tracker's relay, naming the person. The HUD carries the act out and signs
its own control record, which cites the act. The schemas check the shape;
this is what they can't say.

**The act** is an in-toto statement in a DSSE envelope, as every C4 record
is (`https://cccc.io/provenance/act/v1`).
- **Its subject** is exactly one: an object by kind, name and UID with the
  SHA-256 of its spec as the farm served it
  (`workjob:saltmarsh/sm0140-comp-v003@<uid>`), or content by its C4 ID (a
  submission, an output, a device). An act that makes something is on what it
  is made in, the project or the farm (`farm:<farm ID>`).
- **`farm`** is the C4 ID of the farm CA's root certificate (DER).
- **`params`** is the request's parameters as JSON, or the C4 ID of their
  canonical form when large. Two sets of parameters match when their
  `ParamsID`s do: the C4 ID of `Canonical` (RFC 8785), so key order, spacing
  and `1012.0` against `1012` never matter. A browser gets the same bytes from
  `JSON.stringify` of a key-sorted value. So that two different values never
  share a form, a number a double can't hold exactly as written (an integer
  past 2^53, more digits than a double keeps) and a lone surrogate escape are
  refused, as I-JSON (RFC 7493) rules them out: send such a number as a
  string. Two keys that differ only in case are refused too, because Go's
  JSON decoder, which the farm reads bodies with, takes them as one.
- **`signedAt`** is when the signer signed, RFC 3339 in UTC, the time every
  C4 record carries. The farm refuses an act more than five minutes from its
  own clock. **`nonce`** is 16 random bytes, base64url.
- **`signer`** is the leaf certificate's identity. It follows `chain.by`: a
  person's act is signed by `user/<person>` and names its `device`; an agent's
  by `agent/<agent>`; a unit's by `unit/<project>/<job>/<unit>@<job UID>/<attempt>`;
  a tracker user's by the relay, `sa/<project>/<account>`, graded `relayed`.
  Only a person's act names a device. An act is never by a deployment's rule.
- **`chain`** is chain/1's `by`, `for`, `under` and `using`, as the actor
  states them. The deployments and whether the act is accountable are the
  control record's.

**Grades.** `signed`: the actor's own key signed the act. `confirmed`:
signed, and a person's touch key signed the same payload too; only a person
confirms. `relayed`: a tracker's relay signed it. `direct` and `claimed` stay
readable, because records made before personal keys keep them.

**A unit's reports.** A unit signs what it reports about itself as acts,
by the unit, for its job's owner, under the job's ownership. Each is on
the unit's own pod, `pod:<namespace>/<pod>@<pod UID>`, with the sha256 of
the job spec the pod was made under (`$C4_SPEC`). c4-unit signs them; the
node daemon or host runner relays them to the pod as
`c4.avalanche.io/unit-acts`; the farm holds each control to its act. The
verbs and their params:

| act        | params                                           | what it says                                                                                                                                                                                                                 |
| ---------- | ------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ask`      | `{seq, to, ask}`                                 | the unit's `seq`th question, `ask`, to `unit:<name>` (`to`), or to the job's answerer when `to` is empty                                                                                                                     |
| `answer`   | `{seq, ask, answer}` or `{seq, ask, cannot}`     | the unit's `seq`th answer: to question `ask` (its id, as `<unit>#<n>`), or why it can't                                                                                                                                      |
| `needs`    | `{what, why, about}`                             | the unit stops for `what` its brief lacks, `why`, and the work (`path:`, `unit:`, `job:`) whose landing may settle it; cut to fit a termination message, a cut field ending ` [cut]`                                         |
| `withdraw` | `{why}`                                          | a re-check withdraws the question its unit stopped for: what settled it                                                                                                                                                      |
| `wait`     | `{seq, server, ask?, choices?, reply?, expect?}` | at its `seq`th safe point the unit waits for `server` (`person:<id>`, `party:<name>` or `clock:<time>`) to decide `ask`, with the decisions besides approve, whether one carries content, and how long it's expected to take |

A unit's report is never a person's act: deciding a person's wait stays a
person's, whatever a unit reports. A safe point that opens no wait is a
report on the node's word, not an act.

**Keys and signatures.**
- **A device's ID** is the C4 ID of its public key's DER
  SubjectPublicKeyInfo (`DeviceID`), the same in the leaf, the act and the
  device record.
- **The leaf** names its identity in a URI SAN, as every C4 leaf does, and a
  person's device or an agent's grant in a further one:
  `urn:c4:device:<device ID>`, `urn:c4:grant:<grant ID>`. A host unit's leaf
  names the host runner its key was issued through and is held by,
  `urn:c4:runner:<node>`: its acts are what that runner vouches for. A
  deployment's leaf names the deployment binding in force for it when it was
  certified, `urn:c4:binding:<the binding record's C4 ID>`, which a verifier
  follows to the binding's owner, and the leaf never outlives the binding's
  end. A leaf certified while no binding was in force names none, and a host
  unit's leaf names none of its own: it is bound through its runner's. A
  tracker sync's leaf names each Tracker that names it as its sync,
  `urn:c4:relay:<namespace>/<tracker>`: it signs only the decisions it relays
  for those, never an import or an ingest.
- **A device key is ECDSA P-256.** Its signature is raw `r||s`, 64 bytes,
  with a low S, so a signature has exactly one form. Farm parts stay Ed25519.
- **A confirmed act has two signatures over its one payload,** the device
  key's and then the touch key's, each with its key ID. The bundle carries
  the touch key's chain as `verificationMaterial.touchCertificateChain`, beside
  `x509CertificateChain`.
- **A browser's touch key is a passkey,** which signs only as WebAuthn. Its
  signature is an assertion: DER over `authenticatorData ||
  SHA-256(clientDataJSON)`, whose challenge is base64url of the SHA-256 of
  the DSSE payload's PAE. The bundle carries the assertion as
  `verificationMaterial.touchWebAuthn` (`authenticatorData`,
  `clientDataJSON`), beside the second signature. The verifier checks that:
  - the client data is a `webauthn.get` with that challenge, not from another
    origin's frame;
  - the person was present and verified (UP and UV);
  - the signature is the touch key's, its S folded to the low form first;
  - the relying party and origin are the ones the passkey's device record
    names.

  The CLI's touch key signs raw, as a device key does.
- **The farm takes each act once,** by the SHA-256 of the DSSE payload as
  signed, never by the envelope's C4 ID.

**The control record** gains `act`: the cited act's payload hash and its
record's C4 ID. It must match the act's subject, `act` and `params`, and no
act is cited twice.

**The device record** (`https://cccc.io/provenance/device/v1`) is signed by
the people's issuer. It holds the key, its protection (`hardware`,
`software-browser` or `software-file`), the kind of device and a label, and
the evidence the key was certified on:
- `id-token`: the studio's sign-in provider. The record keeps the ID token as
  issued, whose nonce is the device ID, and the C4 ID of the provider's key
  that signed it;
- `installer`: a one-person farm's owner, at the terminal, once;
- `owner`: a browser the owner's key enrolled, with the SHA-256 of its
  one-time code;
- `approval`: a confirmed act of the person's from another device.

A touch key is a device of its own, naming the device key it confirms for
(`touchFor`). A passkey's record has `webauthn` in place of `proof`: its
relying party (`rpId`), the HUD's `origin`, its `credentialId`, and its
enrolment assertion over the same request, whose challenge is base64url of
the SHA-256 of `ProofMessage`. A renewal is a record of its own, naming the record it renews.
`proof` is the key's own signature over its enrolment request, the canonical
JSON of `{farm, person, key, touchFor, nonce, requestedAt}`
(`ProofMessage`); `go test ./schema` verifies every fixture's.

## A signed request: request/v1

Every client that isn't a browser signs each request it sends: a person's
CLI, an agent's MCP server, a host runner, a unit, a tracker's relay. A
browser rides the session its device key opens instead.
- **What it proves:** who is calling, for this farm, now, and nothing more.
- **Never an act:** a request that changes something carries its act beside
  it (`X-C4-Act`), and neither stands in for the other. The signer policy
  judges a request as its own kind.

**The statement** (`https://cccc.io/provenance/request/v1`) is an in-toto
statement in a DSSE envelope, sent base64 in the `X-C4-Request` header.
- **Its one subject is the body:** `{name: body, digest: {sha256}}`, the
  SHA-256 of the bytes as sent (`BodyDigest`). A request with no body signs
  the empty body's.
- **`farm`:** the farm's ID, as an act names it. A request signed for one
  farm never verifies at another that trusts the same leaf.
- **`method`:** in capitals.
- **`path`:** the request target exactly as sent, in origin form: the escaped
  path and, with a query, `?` and the raw query. It's compared byte for byte
  with the request line (`http.Request.RequestURI`), so nothing is decoded
  or re-encoded between. A proxy in front of the HUD must pass the target
  through unchanged.
- **`signer`:** the leaf's identity: `user/`, `agent/`, `unit/`,
  `runner/`, or `sa/` for a tracker's relay, whose certificate is bound to its
  Tracker. A person's request also names its `device`, as an act does.
  Nobody else's does.
- **`nonce` and `signedAt`:** as an act's. The farm refuses a request more
  than five minutes from its clock, and takes each once by the SHA-256 of
  its payload.

`Matches` holds a statement to the request it came with: the method, the
target and the body. `NewRequest` makes the statement a client signs.

## The farm book: book/v1

The farm book is the farm-wide, hash-linked log of farm-level acts
(`internal/farmbook`). The HUD and the people's issuer write its entries;
the leader-elected queue checks each against the record it cites and seals
them. **A segment** (`https://cccc.io/provenance/book/v1`) is what the queue
signs, as `component/queue`:
- **its subject** is the book's last entry as the segment leaves it,
  `book:<farm>@<position>` with that entry's C4 ID, or the farm itself,
  `farm:<farm>`, before the book holds any entry;
- **`number`** counts from 1, and **`prev`** is the C4 ID of the segment
  before, as signed, so a rewrite of any past segment shows;
- **`first`, `last` and `entries`** are the positions it seals and each
  entry's C4 ID. Each entry names the one before it (`prev`) too;
- **`refused`** are entries written for the seal that didn't check, each by
  its C4 ID and a reason from a fixed set (`missing`, `malformed`,
  `not-pending`, `other-farm`, `unknown-kind`, `unsigned`, `booked`,
  `record-missing`, `unverified`, `wrong-signer`, `disagrees`,
  `not-in-force`, `over-limit`, `rejected`): nothing a writer wrote is
  copied in, so no input can make a segment that doesn't hold together.
  They never count;
- **`flags`** are sealed entries by position and reason: `window`, whose
  record says it was signed outside the window around when the queue first
  saw it pending; `no-time`, whose record says nothing of when; and
  `unchecked`, an adopted entry today's checks refuse. They count, but an
  `unchecked` one counts for nothing;
- **`adopted`** marks the first segment of a farm whose people's issuer
  kept its own index first: that index's entries, unchanged, in the
  issuer's order.

What the schema can't say: a segment after the first needs `prev`, `last`
is `first` plus the entries less one, and the entries chain. A reader of
the book checks those.
