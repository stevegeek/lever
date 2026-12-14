#!/usr/bin/env bash
# Build the generic lever-claude agent image: first lever's base
# (image/lever-agent) as lever-agent-base:<arch>, then the lever layer
# (this directory's Dockerfile) FROM it, tagged under lever's agent image
# registry name (lever.local). No registry by that name exists: lever loads
# the image into the jail, so podman runs it with no pull.
#
# The bin/ and toolshell/ build-context dirs must be staged first;
# `make lever-image` does that, then runs this script.
#
# Images are tagged by arch, never :latest, so a host that builds both arches
# never clobbers one with the other. lever resolves a tagless `manager.image`
# to the jail's arch tag at apply time (internal/config archImage).
#
# Env:
#   LEVER_IMAGE_REGISTRY  registry prefix of the output tag (default: lever.local)
#   LEVER_IMAGE_ARCH      arch the staged binaries were built for (default: arm64);
#                         selects the base's platform and the output tag
#   LEVER_IMAGE_FORCE=1   overwrite an existing <registry>/lever-claude:<arch>
#   LEVER_IMAGE_VERSION   lever version the staged binaries were built from, baked
#                         as the lever_version label (`make lever-image` sets it;
#                         unset leaves the label empty and `lever doctor` skips
#                         its host-vs-image version check)
#   LEVER_JAIL_ABI        in-jail compatibility version of the staged binaries
#                         (internal/jailabi), baked as the lever_jail_abi label
#                         (`make lever-image` sets it; unset leaves it empty and
#                         `lever doctor` compares lever_version instead)
set -euo pipefail

CTX="$(cd "$(dirname "$0")" && pwd)"
BASE_CTX="$(cd "${CTX}/../lever-agent" && pwd)"
REGISTRY="${LEVER_IMAGE_REGISTRY:-lever.local}"
ARCH="${LEVER_IMAGE_ARCH:-arm64}"
# Must be Go/docker arch naming — lever appends runtime.GOARCH (arm64/amd64) to a
# tagless image ref, so a base tagged :aarch64/:x86_64 would never be found.
case "${ARCH}" in
  arm64 | amd64) ;;
  *)
    echo "LEVER_IMAGE_ARCH must be 'arm64' or 'amd64' (Go/docker naming), got '${ARCH}'." >&2
    exit 1
    ;;
esac
BASE="lever-agent-base:${ARCH}"
NAME="lever-claude"
TARGET="${REGISTRY}/${NAME}:${ARCH}"

for d in bin toolshell; do
  [ -d "${CTX}/${d}" ] || {
    echo "build context ${CTX}/${d} is missing — run \`make lever-image\` (it stages the binaries and the tool shell)." >&2
    exit 1
  }
done

# docker build does not check the ELF arch of the COPYed binaries, so a
# mismatch would only die at boot with `exec format error` on lever-agent
# init. Byte 18 of an ELF header is e_machine: 62 x86-64, 183 aarch64.
for b in lever-agent lever-tool-db lever-manager; do
  case "$(od -An -tu1 -j18 -N1 "${CTX}/bin/${b}" 2>/dev/null | tr -d ' ')" in
    62) bin_arch=amd64 ;;
    183) bin_arch=arm64 ;;
    *) bin_arch=unknown ;;
  esac
  [ "${bin_arch}" = "${ARCH}" ] || {
    echo "${CTX}/bin/${b} is ${bin_arch}, not ${ARCH} — re-run \`make lever-image LEVER_IMAGE_ARCH=${ARCH}\`." >&2
    exit 1
  }
done

# This tag is also what a customized instance image uses: refuse to silently
# overwrite one with the generic image.
if [ "${LEVER_IMAGE_FORCE:-}" != "1" ] && docker image inspect "${TARGET}" >/dev/null 2>&1; then
  cat >&2 <<MSG
${TARGET} already exists. Building would overwrite it with the generic image.
If that tag belongs to a customized instance image, DON'T — point manager.image at a
different name, or extend the generic image (FROM ${NAME}:${ARCH}). To overwrite anyway,
re-run with LEVER_IMAGE_FORCE=1.
MSG
  exit 1
fi

# --platform: the base starts from a multi-arch node image, so the arch is
# chosen here rather than by an arch-tagged local base.
docker build --platform "linux/${ARCH}" -t "${BASE}" -f "${BASE_CTX}/Dockerfile" "${BASE_CTX}"

docker build --platform "linux/${ARCH}" --build-arg "LEVER_BASE=${BASE}" \
  --build-arg "LEVER_VERSION=${LEVER_IMAGE_VERSION:-}" --build-arg "LEVER_JAIL_ABI=${LEVER_JAIL_ABI:-}" \
  -t "${NAME}:${ARCH}" -t "${TARGET}" -f "${CTX}/Dockerfile" "${CTX}"

echo "Built ${NAME}:${ARCH} (+ ${TARGET})."
