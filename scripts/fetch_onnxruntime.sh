#!/usr/bin/env bash
set -euo pipefail

version="${1:-1.20.1}"
requested_arch="${2:?target architecture is required, expected amd64 or arm64}"
mirror="${3:-https://github.com/microsoft/onnxruntime/releases/download/v${version}}"

case "${requested_arch}" in
  amd64|x86_64)
    target_arch=amd64
    package_arch=x64
    runtime_arch=x64
    # 67db4dc1: the upstream v1.20.1 release asset as served by
    # github.com/microsoft/onnxruntime today (6,191,581 B). Between 2026-11-29
    # and 2026-12-24 that asset returned 404 from every build network, so the
    # pin was temporarily moved to a repackaged copy of the same
    # libonnxruntime.so.1.20.1 (sha256 a5faaf78…, extracted from the production
    # image). The upstream asset is reachable again and carries the identical
    # .so, so the pin is back on upstream bytes. Both architectures are now
    # verified against the release assets' current size/updated_at from the
    # GitHub API (arm64: 5,366,376 B).
    expected_sha256=67db4dc1561f1e3fd42e619575c82c601ef89849afc7ea85a003abbac1a1a105
    ;;
  arm64|aarch64)
    target_arch=arm64
    package_arch=aarch64
    runtime_arch=aarch64
    # ae4fedbd: the upstream v1.20.1 release asset as served today
    # (5,366,376 B); same libonnxruntime.so.1.20.1 sha256 f8407a59… as the copy
    # the old pin (25dfef4e, 5,232,834 B) unpacked to.
    expected_sha256=ae4fedbdc8c18d688c01306b4b50c63de3445cdf2dbd720e01a2fa3810b8106a
    ;;
  *)
    echo "unsupported target architecture: ${requested_arch}" >&2
    exit 2
    ;;
esac

cache_dir=builder-cache
cache="${cache_dir}/onnxruntime-linux-${target_arch}-${version}.tgz"
expected_member="onnxruntime-linux-${runtime_arch}-${version}/lib/libonnxruntime.so.${version}"

validate_archive() {
  local archive="$1"
  local actual_sha256
  gzip -t "${archive}"
  if command -v sha256sum >/dev/null 2>&1; then
    actual_sha256="$(sha256sum "${archive}" | awk '{print $1}')"
  else
    actual_sha256="$(shasum -a 256 "${archive}" | awk '{print $1}')"
  fi
  if [[ "${actual_sha256}" != "${expected_sha256}" ]]; then
    echo "ONNX Runtime checksum mismatch for ${archive}; refetching" >&2
    return 1
  fi
  # Read the member list into a variable instead of piping tar into
  # `grep -q`. The expected .so sits one line from the end of the
  # archive, so `grep -q` exits while GNU tar still has a few bytes to
  # write: tar dies with "stdout: write error" (SIGPIPE), pipefail turns
  # that into a non-zero validate, and the fetch fails on a perfectly
  # good archive — which is exactly what the v2026.12.24 release build
  # did on ubuntu-24.04. macOS libarchive buffers the whole listing, so
  # this never reproduced locally. Capturing the full listing first lets
  # tar finish; the comparison then runs with no pipe to fail.
  local members
  members="$(tar -tzf "${archive}")"
  printf '%s\n' "${members}" | grep -qx "${expected_member}"
}

if [[ -f "${cache}" ]] && validate_archive "${cache}"; then
  echo "ONNX Runtime ${version} linux/${target_arch} cache is ready: ${cache}"
  exit 0
fi

mkdir -p "${cache_dir}"
download="${cache_dir}/.onnxruntime-linux-${target_arch}-${version}.tmp"
trap 'rm -f "${download}"' EXIT

curl \
  --fail \
  --location \
  --retry 5 \
  --retry-delay 2 \
  --retry-all-errors \
  --output "${download}" \
  "${mirror}/onnxruntime-linux-${package_arch}-${version}.tgz"

validate_archive "${download}"
mv "${download}" "${cache}"
trap - EXIT

echo "fetched ONNX Runtime ${version} linux/${target_arch} to ${cache}"
