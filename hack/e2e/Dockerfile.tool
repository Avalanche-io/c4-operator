# The e2e tool image: c4e2e (test trees, mount checks, workloads) on Alpine.
# Built by hack/e2e/up.sh from a host-compiled binary.
# Pinned by digest (a multi-arch index: alpine 3.25), so the build never
# takes whatever "latest" is that day. hack/e2e/up.sh pulls it by its digest
# from whoever serves it (hack/pull-pinned.sh, as make test-linux does) and
# passes the reference that answered as BASE; the same bytes either way.
ARG BASE=public.ecr.aws/docker/library/alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
FROM ${BASE}
ARG TARGETARCH
COPY bin/linux_${TARGETARCH}/c4e2e /usr/local/bin/c4e2e
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/c4e2e"]
