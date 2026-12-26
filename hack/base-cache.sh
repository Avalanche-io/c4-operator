#!/usr/bin/env bash
# base-cache.sh: keep a pinned base image between CI runs as an OCI image
# layout, its own bytes under their digests, so a run never asks a registry
# for it once one run has fetched it. A registry that limits anonymous
# pulls (ECR Public: 1 a second and 500 GB a month, read 2026-12-26) can
# refuse the runners' shared addresses for the rest of a month; a pin
# names exact bytes, so the bytes kept from one fetch serve every later
# run until the pin moves.
#
# A Docker daemon whose image store keeps no digest for a loaded image (the
# hosted runners', measured 2026-12-26: after docker load the image no
# longer answers to NAME@sha256:...) cannot vouch for the pin. So the chain
# from the pin to the image is checked here, link by link, each by digest:
#   1. the layout's index blob hashes to the pin's digest
#   2. the index names the platform's manifest, and its blob hashes to that
#   3. the manifest names its config, and the config's blob hashes to that
#   4. the image the daemon holds has that config's digest as its ID
#   5. the daemon's layers are the config's diff_ids
# The check is ours, not the daemon's.
#
#   base-cache.sh fetch DIR IMAGE       copy IMAGE's digest (every platform)
#                                       into the layout DIR/layout from the
#                                       first source that serves it (see
#                                       sources), each tried twice, 15 s
#                                       apart (BASE_CACHE_RETRY); then links
#                                       1 to 3
#   base-cache.sh chain LAYOUT IMAGE [ID LAYERS_JSON]
#                                       the chain, printing each link's two
#                                       values; stops at the first that
#                                       differs (links 4 and 5 only with ID)
#   base-cache.sh context DIR IMAGE     links 1 to 3, then print the build
#                                       context for the pin:
#                                       oci-layout://DIR/layout@sha256:...
#   base-cache.sh load-run DIR IMAGE    links 1 to 3, copy the platform's
#                                       image into the daemon, links 4 and 5;
#                                       print its ID (sha256:<config>), what
#                                       a run by ID names
#   base-cache.sh block IMAGE           make IMAGE's registry unreachable for
#                                       the rest of the job: a build or pull
#                                       that still asks it fails, saying so
#
# IMAGE is the pinned reference, NAME[:TAG]@sha256:DIGEST. PLATFORM (the
# environment) picks the manifest, linux/amd64 by default.
#
# The digest names the bytes, so who serves them does not matter: the chain
# check makes the layout the pin or fails the job. A fetch asks for the
# digest alone (skopeo refuses a reference with both a tag and a digest),
# from IMAGE's own registry first and then, for Docker's official images on
# ECR Public (public.ecr.aws/docker/library/NAME), from Docker Hub and from
# Google's Docker Hub mirror (mirror.gcr.io; both served alpine's digests
# to a HEAD on 2026-12-26). It says which source answered.
set -euo pipefail
PLATFORM=${PLATFORM:-linux/amd64}

# sources IMAGE: the references by digest a fetch tries, in order.
sources() {
  local name=${1%@*} pin
  pin=$(pin_of "$1")
  # The repository without its tag: a tag after the last slash.
  local repo=$name
  case "${name##*/}" in
  *:*) repo=${name%:*} ;;
  esac
  printf '%s@%s\n' "$repo" "$pin"
  case "$repo" in
  public.ecr.aws/docker/library/*)
    printf 'docker.io/library/%s@%s\n' "${repo#public.ecr.aws/docker/library/}" "$pin"
    printf 'mirror.gcr.io/library/%s@%s\n' "${repo#public.ecr.aws/docker/library/}" "$pin"
    ;;
  esac
}

pin_of() {
  case "$1" in
  *@sha256:*) printf '%s\n' "${1##*@}" ;;
  *) echo "base-cache: $1 is not pinned by digest" >&2; exit 1 ;;
  esac
}

# chain LAYOUT PIN [ID LAYERS_JSON]: prints "manifest <digest>" and
# "config <digest>" last, for the caller, when every link holds.
chain() {
  python3 -I - "$PLATFORM" "$@" <<'PY'
import hashlib, json, os, sys
platform, layout, pin = sys.argv[1], sys.argv[2], sys.argv[3]
daemon_id = sys.argv[4] if len(sys.argv) > 4 else None
daemon_layers = json.loads(sys.argv[5]) if len(sys.argv) > 5 else None

def blob(d):
    algo, hexd = d.split(":", 1)
    path = os.path.join(layout, "blobs", algo, hexd)
    try:
        data = open(path, "rb").read()
    except OSError as e:
        sys.exit(f"base-cache: no blob {d} in {layout}: {e.strerror}")
    return data, "sha256:" + hashlib.sha256(data).hexdigest()

def link(n, what, want, got):
    print(f"link {n} {what}: want {want}, got {got}")
    if want != got:
        sys.exit(f"base-cache: link {n} ({what}) does not hold")

data, got = blob(pin)
link(1, "the index hashes to the pin", pin, got)
index = json.loads(data)
os_, arch = platform.split("/", 1)
mans = [m for m in index.get("manifests", [])
        if m.get("platform", {}).get("os") == os_ and m.get("platform", {}).get("architecture") == arch]
if len(mans) != 1:
    sys.exit(f"base-cache: the index names {len(mans)} manifests for {platform}, not one")
mdig = mans[0]["digest"]
data, got = blob(mdig)
link(2, f"the {platform} manifest hashes to what the index names", mdig, got)
cdig = json.loads(data)["config"]["digest"]
data, got = blob(cdig)
link(3, "the config hashes to what the manifest names", cdig, got)
config = json.loads(data)
if daemon_id is not None:
    link(4, "the daemon's image is that config", cdig, daemon_id)
if daemon_layers is not None:
    link(5, "the daemon's layers are the config's diff_ids", config["rootfs"]["diff_ids"], daemon_layers)
print(f"manifest {mdig}")
print(f"config {cdig}")
PY
}

cmd=${1:?usage: base-cache.sh fetch|chain|context|load-run|block ...}
shift
case "$cmd" in
fetch)
  dir=${1:?usage: base-cache.sh fetch DIR IMAGE}; image=${2:?usage: base-cache.sh fetch DIR IMAGE}
  pin=$(pin_of "$image")
  mkdir -p "$dir"
  got=""
  for src in $(sources "$image"); do
    w=${BASE_CACHE_RETRY:-15}
    for try in 1 2; do
      if skopeo copy --all --quiet "docker://$src" "oci:$dir/layout:base"; then got=$src; break 2; fi
      [ "$try" = 2 ] && break
      echo "base-cache: fetching $src failed; trying it again in ${w}s" >&2; sleep "$w"
    done
    echo "base-cache: $src did not serve it; trying the next source" >&2
  done
  if [ -z "$got" ]; then
    echo "base-cache: no source served $pin (tried: $(sources "$image" | tr '\n' ' ')); not a test failure" >&2
    exit 1
  fi
  chain "$dir/layout" "$pin" >&2
  echo "base-cache: $image fetched from $got into $dir/layout ($(du -sh "$dir/layout" | cut -f1))" >&2
  ;;
chain)
  layout=${1:?usage: base-cache.sh chain LAYOUT IMAGE [ID LAYERS_JSON]}; image=${2:?usage: base-cache.sh chain LAYOUT IMAGE [ID LAYERS_JSON]}
  shift 2
  chain "$layout" "$(pin_of "$image")" "$@"
  ;;
context)
  dir=${1:?usage: base-cache.sh context DIR IMAGE}; image=${2:?usage: base-cache.sh context DIR IMAGE}
  pin=$(pin_of "$image")
  chain "$dir/layout" "$pin" >&2
  printf 'oci-layout://%s/layout@%s\n' "$dir" "$pin"
  ;;
load-run)
  dir=${1:?usage: base-cache.sh load-run DIR IMAGE}; image=${2:?usage: base-cache.sh load-run DIR IMAGE}
  pin=$(pin_of "$image")
  out=$(chain "$dir/layout" "$pin")
  printf '%s\n' "$out" >&2
  cfg=$(printf '%s\n' "$out" | sed -n 's/^config //p')
  tag="c4-base-cache:${pin#sha256:}"; tag=${tag:0:30}
  skopeo --override-os "${PLATFORM%%/*}" --override-arch "${PLATFORM##*/}" copy --quiet "oci:$dir/layout:base" "docker-daemon:$tag" >&2
  id=$(docker image inspect -f '{{.Id}}' "$tag")
  layers=$(docker image inspect -f '{{json .RootFS.Layers}}' "$tag")
  chain "$dir/layout" "$pin" "$id" "$layers" >&2
  printf '%s\n' "$cfg"
  ;;
block)
  image=${1:?usage: base-cache.sh block IMAGE}
  pin_of "$image" >/dev/null
  registry=${image%%/*}
  echo "0.0.0.0 $registry" | sudo tee -a /etc/hosts >/dev/null
  echo "base-cache: $registry is unreachable for the rest of this job" >&2
  ;;
*)
  echo "usage: base-cache.sh fetch|chain|context|load-run|block ..." >&2
  exit 2
  ;;
esac
