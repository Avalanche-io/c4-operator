# The e2e tool image: c4e2e (test trees, mount checks, workloads) on Alpine.
# Built by hack/e2e/up.sh from a host-compiled binary.
# Pinned by digest (a multi-arch index: alpine 3.25), and pulled from ECR
# Public, as make test-linux's image is (the Makefile's LINUX_TEST_IMAGE
# says why), so the build never takes whatever "latest" is that day.
FROM public.ecr.aws/docker/library/alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
ARG TARGETARCH
COPY bin/linux_${TARGETARCH}/c4e2e /usr/local/bin/c4e2e
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/c4e2e"]
