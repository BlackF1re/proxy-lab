#!/usr/bin/env bash
set -Eeuo pipefail
repo="${GITHUB_REPOSITORY:?}"
sha="$(git rev-parse HEAD)"
version="$(tr -d '\r\n' < VERSION)"
tag="v$version"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
fail(){ echo "::error::$*" >&2; exit 1; }
tip="$(gh api "repos/$repo/git/ref/heads/main" --jq .object.sha)"
if [[ "$sha" != "$tip" ]]; then
  echo "::notice::Skipping obsolete build $sha; main is $tip."
  exit 0
fi
cd "${1:?artifact directory required}"
shopt -s nullglob
zips=( *.zip ); apks=( *.apk ); payloads=( *-router.gz )
[[ ${#zips[@]} -eq 11 && ${#apks[@]} -eq 5 && ${#payloads[@]} -eq 5 ]] || fail "Expected 11 ZIP, 5 APK and 5 router payload files"
for target in linux-amd64 linux-arm64 linux-armv7 linux-mipsle linux-mips; do
  test -s "proxy-lab-$version-$target-router.gz" || fail "Missing router payload $target"
done
for target in linux-amd64 linux-arm64 linux-armv7 linux-386 linux-riscv64 linux-mipsle linux-mips windows-amd64 windows-arm64 darwin-amd64 darwin-arm64; do
  test -s "proxy-lab-$version-$target.zip" || fail "Missing $target ZIP"
done
for arch in x86_64 aarch64_cortex-a53 arm_cortex-a7_neon-vfpv4 mipsel_24kc mips_24kc; do
  test -s "proxy-lab-$version-r0_$arch.apk" || fail "Missing $arch APK"
done
sha256sum "${zips[@]}" "${apks[@]}" "${payloads[@]}" > SHA256SUMS
assets=( "${zips[@]}" "${apks[@]}" "${payloads[@]}" SHA256SUMS )
scratch="$(mktemp -d)"
err="$scratch/error"
trap 'rm -rf "$scratch"' EXIT
# Create a lightweight tag explicitly, only from the verified current main commit.
# Never move or overwrite a tag.
if ref="$(gh api "repos/$repo/git/ref/tags/$tag" 2>"$err")"; then
  [[ "$(jq -r .object.type <<<"$ref")" == commit && "$(jq -r .object.sha <<<"$ref")" == "$sha" ]] || fail "Existing tag $tag does not identify $sha"
else
  grep -q 'HTTP 404' "$err" || { cat "$err" >&2; fail "Cannot inspect release tag"; }
  [[ "$(gh api "repos/$repo/git/ref/heads/main" --jq .object.sha)" == "$sha" ]] || { echo "::notice::main advanced; skipping obsolete build"; exit 0; }
  if ! gh api --method POST "repos/$repo/git/refs" -f "ref=refs/tags/$tag" -f "sha=$sha" >/dev/null; then
    fail "Cannot create tag; verify repository policy. If necessary configure a repository-scoped PROXY_LAB_RELEASE_TOKEN."
  fi
fi
# Draft releases are not consumed by the OpenWrt feed. Resume a partial draft safely.
if info="$(gh release view "$tag" --repo "$repo" --json databaseId,isDraft,isPrerelease 2>"$err")"; then
  [[ "$(jq -r .isPrerelease <<<"$info")" == false ]] || fail "Unexpected prerelease for $tag"
else
  grep -Eqi 'release not found|HTTP 404' "$err" || { cat "$err" >&2; fail "Cannot inspect release"; }
  gh release create "$tag" --repo "$repo" --verify-tag --draft --title "Proxy Lab $tag" --generate-notes
  info="$(gh release view "$tag" --repo "$repo" --json databaseId,isDraft,isPrerelease)"
fi
id="$(jq -er .databaseId <<<"$info")"
draft="$(jq -r .isDraft <<<"$info")"
[[ "$draft" == true || "$draft" == false ]] || fail "Invalid release draft state"
verify_assets(){
  local remote expected name digest
  remote="$(gh api "repos/$repo/releases/$id/assets?per_page=100")"
  [[ "$(jq 'length' <<<"$remote")" -eq ${#assets[@]} ]] || fail "Unexpected release asset count"
  for name in "${assets[@]}"; do
    expected="sha256:$(sha256sum "$name" | cut -d ' ' -f1)"
    digest="$(jq -er --arg name "$name" '.[]|select(.name==$name and .state=="uploaded")|.digest' <<<"$remote")" || fail "Missing uploaded asset $name"
    [[ "$digest" == "$expected" ]] || fail "SHA-256 mismatch for $name"
  done
}
if [[ "$draft" == true ]]; then
  gh release upload "$tag" --repo "$repo" --clobber "${assets[@]}"
  verify_assets
  [[ "$(gh api "repos/$repo/git/ref/heads/main" --jq .object.sha)" == "$sha" ]] || { echo "::notice::main advanced; keeping verified draft unpublished"; exit 0; }
  gh release edit "$tag" --repo "$repo" --draft=false --latest
else
  # Rebuilding the same commit can produce different bytes (temporary APK key,
  # timestamps). Verify the published manifest against GitHub asset digests
  # instead of comparing with a new build. Never overwrite published assets.
  remote="$(gh api "repos/$repo/releases/$id/assets?per_page=100")"
  [[ "$(jq 'length' <<<"$remote")" -eq ${#assets[@]} ]] || fail "Unexpected release asset count"
  gh release download "$tag" --repo "$repo" --pattern SHA256SUMS --dir "$scratch"
  manifest="$scratch/SHA256SUMS"
  expected="sha256:$(sha256sum "$manifest" | cut -d ' ' -f1)"
  [[ "$(jq -er '.[]|select(.name=="SHA256SUMS" and .state=="uploaded")|.digest' <<<"$remote")" == "$expected" ]] || fail "Published manifest digest mismatch"
  [[ "$(wc -l < "$manifest")" -eq 21 ]] || fail "Unexpected published manifest length"
  for name in "${zips[@]}" "${apks[@]}" "${payloads[@]}"; do
    digest="$(awk -v name="$name" '$2==name {print $1}' "$manifest")"
    [[ "$digest" =~ ^[0-9a-f]{64}$ ]] || fail "Missing or duplicate manifest entry $name"
    [[ "$(jq -er --arg name "$name" '.[]|select(.name==$name and .state=="uploaded")|.digest' <<<"$remote")" == "sha256:$digest" ]] || fail "Published asset digest mismatch: $name"
  done
  echo "Release $tag already published and verified."
fi
echo "Verified publication: https://github.com/$repo/releases/tag/$tag"
