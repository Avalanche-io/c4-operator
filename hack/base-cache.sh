#!/usr/bin/env bash
# base-cache.sh: keep a pinned base image between CI runs, so a run never
# asks a registry for it once one run has pulled it. A registry that limits
# anonymous pulls (ECR Public: 1 a second and 500 GB a month, read
# 2026-12-26) can refuse the runners' shared addresses for the rest of a
# month; a pin names exact bytes, so the bytes kept from one pull serve
# every later run until the pin moves.
#
#   base-cache.sh load DIR IMAGE   load DIR/base.tar (an actions/cache hit),
#                                  check it answers to IMAGE, then make
#                                  IMAGE's registry unreachable for the rest
#                                  of the job: a build or pull that still
#                                  asks it fails, saying so
#   base-cache.sh save DIR IMAGE   save IMAGE, pulled this run, to
#                                  DIR/base.tar for the cache to keep
#
# IMAGE is the pinned reference, NAME[:TAG]@sha256:DIGEST; the cache's key
# is the digest, so a moved pin is a new key and nothing stale is loaded.
set -euo pipefail
cmd=${1:?usage: base-cache.sh load|save DIR IMAGE}
dir=${2:?usage: base-cache.sh load|save DIR IMAGE}
image=${3:?usage: base-cache.sh load|save DIR IMAGE}
case "$image" in
*@sha256:*) ;;
*) echo "base-cache: $image is not pinned by digest" >&2; exit 1 ;;
esac
registry=${image%%/*}

case "$cmd" in
load)
  docker load -i "$dir/base.tar"
  if ! docker image inspect "$image" >/dev/null 2>&1; then
    echo "base-cache: the cached image does not answer to $image after docker load; this daemon does not keep a loaded image's digest" >&2
    exit 1
  fi
  echo "base-cache: $image taken from the cache"
  # The rest of the job must not ask the registry for it: make the registry
  # unreachable, so a build that would pull anyway fails and says so.
  echo "0.0.0.0 $registry" | sudo tee -a /etc/hosts >/dev/null
  echo "base-cache: $registry is unreachable for the rest of this job"
  ;;
save)
  if ! docker image inspect "$image" >/dev/null 2>&1; then
    echo "base-cache: $image is not here to keep (the run did not pull it)" >&2
    exit 0
  fi
  mkdir -p "$dir"
  docker save -o "$dir/base.tar" "$image"
  echo "base-cache: $image kept for the next run ($(du -h "$dir/base.tar" | cut -f1))"
  ;;
*)
  echo "usage: base-cache.sh load|save DIR IMAGE" >&2
  exit 2
  ;;
esac
