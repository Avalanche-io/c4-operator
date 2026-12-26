#!/usr/bin/env bash
# pull-pinned.sh IMAGE: pull a pinned image by its digest from whoever
# serves it, and print the reference that answered.
#
# IMAGE is NAME[:TAG]@sha256:DIGEST, as the files pin it. The digest names
# the bytes and the daemon checks them on a pull by digest, so who serves
# them does not matter. The sources, in order:
#   - IMAGE's own registry;
#   - for Docker's official images on ECR Public
#     (public.ecr.aws/docker/library/NAME), Google's mirror of Docker Hub
#     (mirror.gcr.io/library/NAME), then Docker Hub (docker.io/library/NAME).
# Each is asked for NAME@sha256:DIGEST, with no tag, and tried twice,
# PULL_PINNED_RETRY seconds apart (15 by default). A source already in the
# daemon is used without a pull. The reference used goes to stdout, and
# "pulled from SOURCE" to stderr. When no source serves it, every source is
# named and it exits 1: a registry failed, not a test.
#
# Anonymous pulls are limited by address on each: ECR Public 1 a second and
# 500 GB a month, Docker Hub 100 per 6 hours. Three registries refusing one
# run together is the case this accepts.
set -euo pipefail
image=${1:?usage: pull-pinned.sh NAME[:TAG]@sha256:DIGEST}
case "$image" in
*@sha256:*) ;;
*) echo "pull-pinned: $image is not pinned by digest" >&2; exit 1 ;;
esac
pin=${image##*@}
name=${image%@*}
repo=$name
case "${name##*/}" in
*:*) repo=${name%:*} ;;
esac
sources=("$repo@$pin")
case "$repo" in
public.ecr.aws/docker/library/*)
  n=${repo#public.ecr.aws/docker/library/}
  sources+=("mirror.gcr.io/library/$n@$pin" "docker.io/library/$n@$pin")
  ;;
esac

for src in "${sources[@]}"; do
  if docker image inspect "$src" >/dev/null 2>&1; then
    echo "pull-pinned: $src is here already; not pulled" >&2
    echo "$src"
    exit 0
  fi
done
w=${PULL_PINNED_RETRY:-15}
for src in "${sources[@]}"; do
  for try in 1 2; do
    if docker pull -q "$src" >/dev/null; then
      echo "pull-pinned: pulled from $src" >&2
      echo "$src"
      exit 0
    fi
    [ "$try" = 2 ] && break
    echo "pull-pinned: pulling $src failed; trying it again in ${w}s" >&2
    sleep "$w"
  done
  echo "pull-pinned: $src did not serve it; trying the next source" >&2
done
echo "pull-pinned: no source served $pin (tried: ${sources[*]}): a registry failed, not a test" >&2
exit 1
