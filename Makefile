GOBIN ?= $(shell go env GOBIN)
ifeq ($(GOBIN),)
GOBIN := $(shell go env GOPATH)/bin
endif
CONTROLLER_GEN ?= $(GOBIN)/controller-gen
SETUP_ENVTEST ?= $(GOBIN)/setup-envtest
KIND ?= $(GOBIN)/kind
ENVTEST_K8S_VERSION ?= 1.37.0
# envtest gives its API server 20 s to start, and on a loaded machine (a
# full suite starts many at once) it can take longer: config/policy failed
# so ("timeout waiting for process kube-apiserver to start"). A slow start
# is not the test's fault, so every envtest here waits up to 2 minutes.
export KUBEBUILDER_CONTROLPLANE_START_TIMEOUT ?= 2m
IMG ?= c4-operator:dev
ARCH ?= $(shell go env GOARCH)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
REGISTRY ?= ghcr.io/avalanche-io
RELEASE_IMG ?= $(REGISTRY)/c4-operator:$(VERSION)
PLATFORMS ?= linux/amd64,linux/arm64
LDFLAGS := -s -w -X main.version=$(VERSION)
comma := ,
# The prebuilt job images (images/<name>/Dockerfile), named c4-job-<name>.
JOB_IMAGES ?= oiio media usd ci train infer sim hydra
# The runtimes a tool runs on (images/runtime-<name>/Dockerfile), named
# c4-runtime-<name>: TOOL.md section 2.3.
RUNTIME_IMAGES ?= base python oiio torch
LINUX_TEST_PKGS ?= ./internal/capture ./internal/checkout ./internal/layer ./internal/overlay ./internal/node

.PHONY: all generate manifests test test-race test-linux envtest build image images image-sync image-block sync-yaml demo-dailies demo-github demo-kitsu job-images job-images-dev runtime-images runtime-images-dev job-image-names runtime-image-names tool-locks tool-tests tested-tools job-image-hydra-blender install-yaml release-snapshot verify cross e2e e2e-down tools tutorials stress stress-quick

all: generate manifests test build

tools:
	go install sigs.k8s.io/controller-tools/cmd/controller-gen@v0.23.0
	go install sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.2
	go install sigs.k8s.io/kind@v0.33.0

# What CI checks besides the tests: formatting, vet, generated code and
# manifests in step with the API, and the manifests render.
verify:
	@test -z "$$(gofmt -l $$(git ls-files '*.go'))" || { gofmt -l $$(git ls-files '*.go'); exit 1; }
	go vet ./...
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) crd:allowDangerousTypes=false paths=./api/... output:crd:artifacts:config=config/crd
	git diff --exit-code -- api config/crd
	kubectl kustomize config/default >/dev/null
	kubectl kustomize config/release >/dev/null
	$(MAKE) cross

# The binaries that ship for other platforms than this machine's, built for
# them: c4-farm for Windows, and what runs on Linux (the operator, the host
# runner, the unit runner). A Unix-only package pulled into c4-farm breaks
# the release, and only another platform's build shows it.
cross:
	GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/c4-farm
	GOOS=linux GOARCH=amd64 go build -o /dev/null ./cmd/c4-farm ./cmd/c4-unit ./cmd/c4-agent ./cmd/c4-operator

generate:
	$(CONTROLLER_GEN) object paths=./api/...


manifests:
	$(CONTROLLER_GEN) crd:allowDangerousTypes=false paths=./api/... output:crd:artifacts:config=config/crd

envtest:
	$(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(CURDIR)/bin/k8s -p path

# The envtest binaries a suite runs with: KUBEBUILDER_ASSETS when it is
# set (a checkout without bin/k8s names another's), else setup-envtest's
# in bin/k8s, fetched there when they are missing.
ENVTEST_ASSETS = $${KUBEBUILDER_ASSETS:-$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(CURDIR)/bin/k8s -p path)}
# A suite names the c4 and the envtest binaries it runs with, before it
# starts: tests call the c4 on PATH, and a result can depend on its
# release (2026-12-15: a chain test passed and then failed, the code
# unchanged, when the c4 on PATH moved to 1.0.27 between two runs).
# $$a is the envtest folder, set by the recipe.
SUITE_TOOLS = echo "c4: $$(command -v c4 || echo 'not on PATH') $$(c4 version </dev/null 2>/dev/null | head -1)"; echo "envtest: $$a"

# Every skip is reported, and one hack/skips/allowed.txt does not name
# fails the run: a test that runs nowhere is noticed. The JSON stays in
# bin/test.json for a closer look.
# The suite's timeout, and a package's budget: half of it, in whole
# seconds, set by hand like RACE_BUDGET (overriding TEST_TIMEOUT does not
# move it). One past its budget is named in a warning, read from each
# package's last event in bin/test.json. go test's default (10m) once
# ended the queue's package under a loaded machine (2026-11-12, a land
# check's full suite: "test timed out after 10m0s", TestReplayLibraryPort
# at 3m54s inside it). Rerun alone on that machine, still loaded, the queue
# took 1342 s, the operator's commands 600 and hack/sim 534: 20m was not
# enough either, so the timeout is 30m (2026-11-13).
TEST_TIMEOUT ?= 30m
TEST_BUDGET ?= 900
test:
	@mkdir -p bin
	a="$(ENVTEST_ASSETS)"; $(SUITE_TOOLS); \
	  KUBEBUILDER_ASSETS="$$a" go test -json ./... -count=1 -timeout $(TEST_TIMEOUT) > bin/test.json; s=$$?; \
	  awk '!/"Test":/ && /"Action":"(pass|fail)"/ { p = $$0; sub(/.*"Package":"/, "", p); sub(/".*/, "", p); t = $$0; sub(/.*"Elapsed":/, "", t); sub(/[^0-9.].*/, "", t); if (t + 0 > $(TEST_BUDGET)) printf "::warning::%s took %ss, past its %ss budget\n", p, t, $(TEST_BUDGET) }' bin/test.json; \
	  go run ./hack/skips -allow hack/skips/allowed.txt < bin/test.json || exit 1; exit $$s

# The packages with the most concurrency under the race detector: cache
# tiers, views, git imports and the import service, the queue, capture.
# The queue and the operator's commands run against envtest too.
RACE_PKGS ?= ./internal/tier/... ./internal/fill/... ./internal/objcache/... ./internal/view/... ./internal/gitimport/... ./cmd/c4-operator/ ./internal/work/queue/... ./internal/capture/...
# The race detector multiplies a package's time, and go test's default
# timeout (10m) once ended the queue's run 4 s past it. Measured in CI's
# race step before TestReplayLibraryPort skipped under race (4 runs, both
# Linux legs of each, 2026-11-11, seconds): the queue 368 to 604, gitimport 75 to
# 98, views 26 to 45, the operator's commands 20 to 28, tiers 11 to 13,
# fill, objcache and capture 1. With the replay skipped under race, the
# queue's race run took 222 s on a Mac where it took 367, every block of
# the package still reached. A package's budget is RACE_BUDGET, half the
# timeout: one past it is named in a warning, so it is looked at before
# it reaches the timeout. Both are set by hand: RACE_BUDGET is whole
# seconds, and overriding RACE_TIMEOUT does not move it. On a loaded Mac
# (2026-11-16) the queue's race run reached 20m twice with its code
# unchanged from a run of 359 s: once ended at 1203 s, at load 20 to 33,
# and once passing alone in 1524 s, at load 8 to 13. So the timeout is
# 30m, as make test's is.
RACE_TIMEOUT ?= 30m
RACE_BUDGET ?= 900
test-race:
	@mkdir -p bin; rm -f bin/test-race.status
	{ a="$(ENVTEST_ASSETS)"; $(SUITE_TOOLS); KUBEBUILDER_ASSETS="$$a" go test -race -count=1 -timeout $(RACE_TIMEOUT) $(RACE_PKGS) 2>&1; echo $$? > bin/test-race.status; } | tee bin/test-race.txt
	@awk '/^(ok|FAIL)[ \t]/ { t = $$3; sub(/s$$/, "", t); if (t + 0 > $(RACE_BUDGET)) printf "::warning::%s took %ss under the race detector, past its %ss budget\n", $$2, t, $(RACE_BUDGET) }' bin/test-race.txt
	@s=$$(cat bin/test-race.status 2>/dev/null); exit $${s:-1}

# Overlay mounts, whiteouts and capture need root on Linux. The test
# binaries are cross-compiled here and run in a privileged container on a
# Docker volume (ext4), never on the host. They run verbosely: nothing else
# runs these tests, so what they log (what an overlay's upper really holds)
# is seen in this output or nowhere.
# The image the privileged tests run in, pinned by digest (a multi-arch
# index: alpine 3.25), so a run never takes whatever "latest" is that day.
# It is pulled from Docker's own copy of its official images on ECR Public:
# the digest names the same bytes on either host (the daemon checks it), and
# Docker Hub limits pulls without signing in to 100 per address per 6 hours,
# which runners that share addresses use up.
LINUX_TEST_IMAGE ?= public.ecr.aws/docker/library/alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

test-linux:
	@mkdir -p bin/linux-tests
	@for p in $(LINUX_TEST_PKGS); do \
	  [ -d $$p ] || continue; \
	  n=$$(basename $$p); \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go test -c -o bin/linux-tests/$$n.test $$p || exit 1; \
	done
	docker volume create c4-linux-tests >/dev/null
	@# Pulled once, before any test, and tried again on a registry error, so
	@# an outage fails here with its own message, never as a test failure. An
	@# image already here is not asked for again (CI passes the image's ID,
	@# sha256:<config>, after hack/base-cache.sh has checked it from the pin
	@# link by link); a registry that refuses is waited on, 20, 40, 80 and
	@# 160 s, longer than a short rate-limit window.
	@if docker image inspect $(LINUX_TEST_IMAGE) >/dev/null 2>&1; then \
	  echo "test-linux: $(LINUX_TEST_IMAGE) is here already; not pulled"; \
	else \
	  for w in 20 40 80 160 0; do \
	    docker pull -q $(LINUX_TEST_IMAGE) >/dev/null && break; \
	    if [ $$w = 0 ]; then echo "test-linux: could not pull $(LINUX_TEST_IMAGE) after 5 tries: the registry failed, not a test (a 429 is a registry's limit on this address, not a missing credential)" >&2; exit 1; fi; \
	    echo "test-linux: pulling $(LINUX_TEST_IMAGE) failed; trying again in $${w}s" >&2; sleep $$w; \
	  done; \
	fi
	@for t in bin/linux-tests/*.test; do \
	  echo "== $$t"; \
	  docker run --rm --pull never --privileged -v $(CURDIR)/bin/linux-tests:/t:ro -v c4-linux-tests:/scratch \
	    -e TMPDIR=/scratch -e C4_PRIVILEGED_TESTS=1 $(LINUX_TEST_IMAGE) /t/$$(basename $$t) -test.count=1 -test.v || exit 1; \
	done

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/c4-operator ./cmd/c4-operator
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/c4-farm ./cmd/c4-farm
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/c4-agent ./cmd/c4-agent
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/c4-sync ./cmd/c4-sync

# c4-farm on a Mac keeps a person's keys in the Secure Enclave
# (internal/keystore): CryptoKit through a Swift
# static library, linked by cgo with -tags c4se, so c4-farm stays one binary
# linking only the Swift runtime macOS ships. Built for GOARCH (arm64 or
# amd64), for macOS $(MACOS_MIN) and later. A build without the tag keeps
# key files, and every other platform's build is unchanged.
MACOS_MIN ?= 13.0
GOARCH ?= $(shell go env GOARCH)
SE_ARCH = $(if $(filter amd64,$(GOARCH)),x86_64,arm64)
SE_ENV = CGO_ENABLED=1 GOOS=darwin GOARCH=$(GOARCH) CC="clang -arch $(SE_ARCH)" \
	CGO_CFLAGS=-mmacosx-version-min=$(MACOS_MIN) CGO_LDFLAGS=-mmacosx-version-min=$(MACOS_MIN)
keystore-se:
	swiftc -parse-as-library -emit-library -static -O -module-name c4se \
		-target $(SE_ARCH)-apple-macosx$(MACOS_MIN) internal/keystore/c4se/c4se.swift -o internal/keystore/c4se/libc4se.a

c4-farm-mac: keystore-se
	$(SE_ENV) go build -tags c4se -trimpath -ldflags="$(LDFLAGS)" -o bin/c4-farm ./cmd/c4-farm

# The keystore's Secure Enclave tests: keys made and deleted, silently;
# the touch key is made, never signed with, since that would ask for Touch ID.
test-keystore-se: keystore-se
	$(SE_ENV) go test -tags c4se ./internal/keystore/

# The image is assembled from a binary cross-compiled on the host: Go builds
# for any architecture without emulation, and the image needs no toolchain.
# The image is built from a context holding only what its Dockerfile
# copies, so any builder works: the legacy one ignores .dockerignore's
# re-include of bin/linux_* and would send none of the binary.
image:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -ldflags="$(LDFLAGS)" -o bin/linux_$(ARCH)/c4-operator ./cmd/c4-operator
	@ctx=$$(mktemp -d) && mkdir -p $$ctx/bin/linux_$(ARCH) && cp bin/linux_$(ARCH)/c4-operator $$ctx/bin/linux_$(ARCH)/ && cp Dockerfile $$ctx/ && \
	  docker build --build-arg TARGETARCH=$(ARCH) -t $(IMG) $$ctx; rc=$$?; rm -rf $$ctx; exit $$rc

# c4-sync's image for this machine's architecture (experimental; its own
# image, Dockerfile.c4-sync, with the local farm's stand-in GitHub beside
# it). SYNC_IMG names it.
SYNC_IMG ?= c4-sync:dev
image-sync:
	@mkdir -p bin/sync-context/linux/$(ARCH)
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -ldflags="$(LDFLAGS)" -o bin/sync-context/linux/$(ARCH)/c4-sync ./cmd/c4-sync
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -o bin/sync-context/linux/$(ARCH)/c4-sandbox-github ./cmd/c4-sandbox-github
	docker build -f Dockerfile.c4-sync --build-arg TARGETPLATFORM=linux/$(ARCH) -t $(SYNC_IMG) bin/sync-context

# A block's image for this machine's architecture (images/block): Claude
# Code, bash and git, with linux c4-agent and c4-unit. BLOCK_IMG names it.
BLOCK_IMG ?= c4-block:dev
image-block:
	@mkdir -p bin/block-context
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -ldflags="$(LDFLAGS)" -o bin/block-context/c4-agent ./cmd/c4-agent
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -ldflags="$(LDFLAGS)" -o bin/block-context/c4-unit ./cmd/c4-unit
	docker build -f images/block/Dockerfile -t $(BLOCK_IMG) bin/block-context

# c4-sync's install manifest of a release: its two CRDs and config/sync,
# with the release's c4-sync image.
SYNC_RELEASE_IMG ?= $(REGISTRY)/c4-sync:$(VERSION)
sync-yaml:
	@mkdir -p bin
	{ cat config/crd/c4.avalanche.io_trackers.yaml; echo ---; cat config/crd/c4.avalanche.io_trackerlinks.yaml; echo ---; \
	  kubectl kustomize config/sync | sed 's#image: c4-sync:dev#image: $(SYNC_RELEASE_IMG)#'; } > bin/c4-sync.yaml
	@grep -q 'image: $(SYNC_RELEASE_IMG)' bin/c4-sync.yaml || { echo "sync-yaml: the image was not set"; exit 1; }
	@echo bin/c4-sync.yaml uses $(SYNC_RELEASE_IMG)

# The release image for every platform in PLATFORMS, in one buildx build.
# The Dockerfile only copies the binary, so no platform is emulated.
# Without PUSH=1 the image is written to bin/ as an OCI archive and nothing
# leaves this machine; with PUSH=1 it goes to RELEASE_IMG (log in first).
images:
	@for p in $$(echo $(PLATFORMS) | tr , ' '); do \
	  a=$${p#linux/}; \
	  echo "build linux/$$a"; \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$a go build -trimpath -ldflags="$(LDFLAGS)" -o bin/linux_$$a/c4-operator ./cmd/c4-operator || exit 1; \
	done
	docker buildx build --platform $(PLATFORMS) -t $(RELEASE_IMG) \
	  --label org.opencontainers.image.source=https://github.com/Avalanche-io/c4-operator \
	  --label org.opencontainers.image.version=$(VERSION) \
	  $(if $(PUSH),--push,--output type=oci$(comma)dest=bin/c4-operator-$(VERSION).oci.tar) .

# The prebuilt job images, for every platform in PLATFORMS, from the
# repository root (each copies cmd/c4-unit). Without PUSH=1 each is written
# to bin/ as an OCI archive; with PUSH=1 it goes to
# $(REGISTRY)/c4-job-<name>:$(VERSION)$(TAG_SUFFIX) (the release builds each
# platform on its own runner with TAG_SUFFIX=-<arch>, then joins them). JOB_IMAGES=oiio builds one; JOBS=2 caps
# the compiles (usd, hydra) at two parallel jobs.
job-images:
	@mkdir -p bin
	@for i in $(JOB_IMAGES); do \
	  echo "build c4-job-$$i ($(PLATFORMS))"; \
	  docker buildx build --platform $(PLATFORMS) -f images/$$i/Dockerfile $(if $(JOBS),--build-arg JOBS=$(JOBS)) \
	    -t $(REGISTRY)/c4-job-$$i:$(VERSION)$(TAG_SUFFIX) \
	    --label org.opencontainers.image.version=$(VERSION) \
	    --label org.opencontainers.image.revision=$$(git rev-parse HEAD) \
	    $(if $(PUSH),--push,--output type=oci$(comma)dest=bin/c4-job-$$i-$(VERSION).oci.tar) . || exit 1; \
	done

# The runtime images, as job-images builds the job images: OCI archives in
# bin/, or with PUSH=1 $(REGISTRY)/c4-runtime-<name>:$(VERSION)$(TAG_SUFFIX).
runtime-images:
	@mkdir -p bin
	@for i in $(RUNTIME_IMAGES); do \
	  echo "build c4-runtime-$$i ($(PLATFORMS))"; \
	  docker buildx build --platform $(PLATFORMS) -f images/runtime-$$i/Dockerfile \
	    -t $(REGISTRY)/c4-runtime-$$i:$(VERSION)$(TAG_SUFFIX) \
	    --label org.opencontainers.image.version=$(VERSION) \
	    --label org.opencontainers.image.revision=$$(git rev-parse HEAD) \
	    $(if $(PUSH),--push,--output type=oci$(comma)dest=bin/c4-runtime-$$i-$(VERSION).oci.tar) . || exit 1; \
	done

# The runtime images for this machine, loaded as c4-runtime-<name>:dev.
runtime-images-dev:
	@for i in $(RUNTIME_IMAGES); do \
	  echo "build c4-runtime-$$i:dev (linux/$(ARCH))"; \
	  docker buildx build --platform linux/$(ARCH) -f images/runtime-$$i/Dockerfile \
	    -t c4-runtime-$$i:dev --label org.opencontainers.image.revision=$$(git rev-parse HEAD) --load . || exit 1; \
	done

# The job images for this machine's architecture, loaded into its Docker as
# c4-job-<name>:dev: what a development c4-farm's tool test runs and what
# `c4 farm image load c4-job-<name>:dev` gives a local farm. Rebuild them
# when cmd/c4-unit changes, since each image carries its own c4-unit.
# JOB_IMAGES=oiio builds one.
job-images-dev:
	@for i in $(JOB_IMAGES); do \
	  echo "build c4-job-$$i:dev (linux/$(ARCH))"; \
	  docker buildx build --platform linux/$(ARCH) -f images/$$i/Dockerfile $(if $(JOBS),--build-arg JOBS=$(JOBS)) \
	    -t c4-job-$$i:dev --label org.opencontainers.image.revision=$$(git rev-parse HEAD) --load . || exit 1; \
	done

# The fallback hydra image (Blender's Cycles reading USD), amd64 only.
job-image-hydra-blender:
	@mkdir -p bin
	docker buildx build --platform linux/amd64 -f images/hydra/Dockerfile.blender \
	  -t $(REGISTRY)/c4-job-hydra:$(VERSION)-blender \
	  --label org.opencontainers.image.version=$(VERSION) \
	  $(if $(PUSH),--push,--output type=oci$(comma)dest=bin/c4-job-hydra-blender-$(VERSION).oci.tar) .

# The install manifest of a release: config/release with RELEASE_IMG.
install-yaml:
	@mkdir -p bin
	kubectl kustomize config/release | sed 's#ghcr.io/avalanche-io/c4-operator:v0.1.0#$(RELEASE_IMG)#' > bin/install.yaml
	@echo bin/install.yaml uses $(RELEASE_IMG)

# A local dry run of the release: binaries, archives, checksums and the
# images, into dist/, published nowhere.
release-snapshot:
	goreleaser release --snapshot --clean

e2e:
	hack/e2e/run.sh

# The Flow dailies demo on the running e2e cluster: a fake Flow site,
# c4-sync and a render, with HUD captures in hack/demo/out/dailies; it
# tears down what it made (KEEP=1 keeps it; hack/demo/dailies.sh down).
demo-dailies:
	hack/demo/dailies.sh

demo-kitsu:
	hack/demo/kitsu.sh

demo-github:
	hack/demo/github.sh

e2e-down:
	$(KIND) delete cluster --name c4-operator-e2e

# The scheduler stress grid (hack/stress): a seeded sample of farms and
# workloads run through sched.Decide and the baselines, with invariant
# and metamorphic checks on every decision. Writes hack/stress/out/ and
# fails if an invariant fails for a cause not yet known. stress-quick is
# the CI grid (small farms, short windows); TestQuickGrid runs the same
# grid as a Go test.
STRESS_WORKERS ?= 4

stress-quick:
	go run ./hack/stress -quick -workers $(STRESS_WORKERS)

stress:
	go run ./hack/stress -workers $(STRESS_WORKERS)

# The job images' names, for scripts (the release workflow).
job-image-names:
	@echo $(JOB_IMAGES)

# The runtime images' names, for scripts (the release workflow).
runtime-image-names:
	@echo $(RUNTIME_IMAGES)

# The prebuilt tools' tool.lock files (tools/<name>/tool.lock), pinning
# their images at VERSION by digest, as publishing does. The release build
# writes them once the job images are pushed and before c4-farm is built,
# so the tools c4-farm embeds are the trees c4 farm up publishes, kept as
# they are and booked as the release's (their tests still run on the
# farm). They are not committed: a development build has none, and the
# farm pins the images when it publishes.
tool-locks:
	go run ./hack/toollock -version $(VERSION)

# The prebuilt tools' own tests, run as `c4 farm tool test` runs them (in
# Docker, as an unprivileged unit with no network), against the images of
# VERSION: the release runs them once its images are pushed and joined, so
# the farm can book its own tools tested in that release. A development
# build (VERSION without a v) tests against this machine's c4-job-<name>:dev.
# The tools whose kind the farm runs; ci and lora join when it runs shards
# and training tools. infer fetches its model from Hugging Face, which a
# sealed test cannot reach and which it cannot declare (needs.network) until
# the farm fences a unit's network; it joins then, or once the farm brings
# its model from C4 storage.
TESTED_TOOLS ?= comp render sim transcode usd
# The tools the release links as tested (tools.tested), comma-separated:
# the release job runs only once tool-tests has passed for each of them.
tested-tools:
	@echo $(TESTED_TOOLS) | tr ' ' ,
tool-tests:
	@mkdir -p bin
	go build -trimpath -ldflags="-X main.version=$(VERSION)" -o bin/c4-farm-tools ./cmd/c4-farm
	@for t in $(TESTED_TOOLS); do \
	  echo "== tool test $$t ($(VERSION))"; \
	  bin/c4-farm-tools tool test tools/$$t || exit 1; \
	done
