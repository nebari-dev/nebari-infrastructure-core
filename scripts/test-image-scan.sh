#!/usr/bin/env bash
# Offline tests for scripts/image-scan.sh.
#
# image-scan.sh decides what the nightly image report says: which images
# count as scanned, which are platform gaps, which are failures, and which
# can't be read as clean. A regression there shows up as a shorter or
# greener report, not as an error, so this pins those decisions.
#
# `trivy` is replaced with a stub (written below) that plays back canned
# behaviour per image reference, so nothing here touches a registry or the
# vulnerability database and it runs in the checkout-only Test job. The stub
# records every call so the tests can check how the script calls Trivy.
#
# Deliberately NOT covered:
#   - Real Trivy behaviour. The stub reproduces the outputs image-scan.sh
#     relies on, as Trivy 0.76.1 produces them: the "no child with platform"
#     error, .Metadata.ImageConfig, .Metadata.OS.EOSL, an absent .Results,
#     and the aquasecurity:trivy:ImageID SBOM property. A Trivy upgrade that
#     changes any of them needs a real run (make images-scan) to confirm.
#   - The workflow around the script (caching, artifacts). image-security.yml
#     runs the real thing on every PR that touches the script.
#
# Run: ./scripts/test-image-scan.sh   (needs bash and jq)
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
scan="$root/scripts/image-scan.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

pass=0
fail=0
ok() {
  pass=$((pass + 1))
  echo "ok   $1"
}
not_ok() {
  fail=$((fail + 1))
  echo "FAIL $1" >&2
}
check() { # check <description> <command...>
  local d="$1"
  shift
  if "$@"; then ok "$d"; else not_ok "$d"; fi
}
has() { grep -qF -- "$2" "$1"; }
lacks() { ! grep -qF -- "$2" "$1"; }
lines() { [[ "$(grep -c . "$1" || true)" -eq "$2" ]]; }

# --- the trivy stub ---------------------------------------------------------
#
# Behaviour is chosen by the image name (the part before ':'):
#   example.com/vulns          multi-platform, one finding per severity
#   example.com/nopkgs         no packages: findings have no .Results
#   example.com/eol            OS packages on an end-of-life distro
#   example.com/indexgap       index without linux/arm64
#   example.com/single         single-platform amd64 image (same ID everywhere)
#   example.com/broken         every pull fails
#   example.com/flaky          the first pull fails, then succeeds
#   example.com/flakyarch      single-platform; the first os/arch lookup fails
# Touch $STUB/db-fail to make the database download fail.
mkdir -p "$work/bin"
cat >"$work/bin/trivy" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
echo "$*" >>"$STUB/calls"
sub="" platform="" format="" output="" ref="" dbonly=0 jdbonly=0
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
  a="${args[$i]}"
  case "$a" in
    image | sbom) [[ -z "$sub" ]] && sub="$a" ;;
    --platform | --format | --output | --image-src | --scanners)
      i=$((i + 1))
      case "$a" in
        --platform) platform="${args[$i]}" ;;
        --format) format="${args[$i]}" ;;
        --output) output="${args[$i]}" ;;
      esac
      ;;
    --download-db-only) dbonly=1 ;;
    --download-java-db-only) jdbonly=1 ;;
    -*) ;;
    *) ref="$a" ;;
  esac
done

if ((dbonly || jdbonly)); then
  if [[ -e "$STUB/db-fail" ]]; then
    echo "FATAL	Fatal error	init error: DB error: failed to download vulnerability DB: 429 Too Many Requests" >&2
    exit 1
  fi
  exit 0
fi

# Counts calls per key, for "fails the first time" behaviours.
nth() {
  local n=0
  set -- "${1//\//_}"
  [[ -f "$STUB/count-$1" ]] && n="$(cat "$STUB/count-$1")"
  n=$((n + 1))
  echo "$n" >"$STUB/count-$1"
  echo "$n"
}

if [[ "$sub" == sbom ]]; then
  name="$(jq -r '.metadata.component.name' "$ref")"
  case "$name" in
    example.com/vulns)
      jq -n '{Metadata: {OS: {Family: "debian", Name: "12.8"}}, Results: [{Target: "x", Class: "os-pkgs",
        Vulnerabilities: (["CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN"] | map({
          VulnerabilityID: "CVE-0000-\(.)", Severity: ., PkgName: "pkg", InstalledVersion: "1"}))}]}' ;;
    example.com/nopkgs) jq -n '{Metadata: {}}' ;;
    example.com/eol)
      jq -n '{Metadata: {OS: {Family: "alpine", Name: "3.17.10", EOSL: true}},
        Results: [{Target: "x", Class: "os-pkgs", Vulnerabilities: [{VulnerabilityID: "CVE-0000-1", Severity: "HIGH", PkgName: "p", InstalledVersion: "1"}]}]}' ;;
    *) jq -n '{Metadata: {OS: {Family: "debian", Name: "12.8"}}, Results: [{Target: "x", Class: "os-pkgs"}]}' ;;
  esac >"$output"
  exit 0
fi

name="${ref%%:*}"
case "$name" in
  example.com/broken)
    echo "FATAL	Fatal error	unable to find the specified image \"$ref\"" >&2
    exit 1 ;;
  example.com/flaky)
    if [[ "$format" == cyclonedx && "$(nth "flaky-$platform")" -eq 1 ]]; then
      echo "FATAL	Fatal error	GET https://example.com/v2/: TOOMANYREQUESTS: rate limit" >&2
      exit 1
    fi ;;
  example.com/indexgap)
    if [[ "$platform" == linux/arm64 ]]; then
      echo "FATAL	Fatal error	no child with platform linux/arm64 in index $ref" >&2
      exit 1
    fi ;;
esac

# The os/architecture lookup.
if [[ "$format" == json ]]; then
  if [[ "$name" == example.com/flakyarch && "$(nth "arch-$platform")" -eq 1 ]]; then
    echo "FATAL	Fatal error	TOOMANYREQUESTS: rate limit" >&2
    exit 1
  fi
  arch="${platform#linux/}"
  case "$name" in example.com/single | example.com/flakyarch) arch=amd64 ;; esac
  jq -n --arg a "$arch" '{Metadata: {ImageConfig: {os: "linux", architecture: $a}}}'
  exit 0
fi

# SBOM generation. A single-platform image has one image ID whatever the
# platform; an index has one per platform.
id="sha256:$name-$platform"
case "$name" in example.com/single | example.com/flakyarch) id="sha256:$name" ;; esac
jq -n --arg n "$name" --arg id "$id" '{metadata: {component: {name: $n,
  properties: [{name: "aquasecurity:trivy:ImageID", value: $id}]}}}' >"$output"
STUB
chmod +x "$work/bin/trivy"

# run <case> <inventory-json>: runs image-scan.sh with the stub, leaves the
# exit code in $rc and the output under $work/<case>/out.
run() {
  local c="$work/$1"
  mkdir -p "$c/stub"
  printf '%s' "$2" >"$c/inventory.json"
  export STUB="$c/stub"
  [[ -n "${DB_FAIL:-}" ]] && touch "$STUB/db-fail"
  rc=0
  PATH="$work/bin:$PATH" RETRY_DELAY=0 bash "$scan" "$c/inventory.json" "$c/out" >"$c/stdout" 2>"$c/stderr" || rc=$?
  out="$c/out"
  calls="$STUB/calls"
}

inv() { # inv <ref>...: an inventory with these refs and one note
  local refs=("$@")
  jq -n --args '{images: ($ARGS.positional | map({ref: ., status: "tag", setBy: "chart", sources: ["test"]})),
    notes: ["EnvoyProxy sets no proxy image (test note)"]}' "${refs[@]}"
}

# --- inventory checks: exit 1 before any scan ---------------------------------

mkdir -p "$work/missing-inventory/stub"
export STUB="$work/missing-inventory/stub"
rc=0
PATH="$work/bin:$PATH" bash "$scan" "$work/missing-inventory/inventory.json" "$work/missing-inventory/out" \
  >/dev/null 2>"$work/missing-inventory/stderr" || rc=$?
check "missing inventory exits 1" test "$rc" -eq 1
check "missing inventory: no trivy call" test ! -e "$STUB/calls"

# A zero-byte file: jq 1.6 accepts it even with -e, so the script checks size.
run zero-byte-inventory ''
check "zero-byte inventory exits 1" test "$rc" -eq 1
check "zero-byte inventory: names the cause" has "$work/zero-byte-inventory/stderr" "inventory is empty"
check "zero-byte inventory: no trivy call" test ! -e "$calls"

run empty-inventory '{"images": []}'
check "empty inventory exits 1" test "$rc" -eq 1
check "empty inventory: names the cause" has "$work/empty-inventory/stderr" "inventory has no images"
check "empty inventory: no trivy call" test ! -e "$calls"

run truncated-inventory '{"images": [{"ref": "example.com/vulns:1"'
check "truncated inventory exits 1" test "$rc" -eq 1
check "truncated inventory: no trivy call" test ! -e "$calls"

# --- database download ---------------------------------------------------------

DB_FAIL=1 run db-fail "$(inv example.com/vulns:1 example.com/eol:1)"
check "DB download failure exits 1" test "$rc" -eq 1
check "DB download failure: named once in failures.txt" lines "$out/failures.txt" 1
check "DB download failure: failures.txt names the databases" has "$out/failures.txt" "trivy databases:"
check "DB download failure: no image pulled" lacks "$calls" "cyclonedx"
check "DB download failure: retried 3 times, not per image" test "$(grep -c -- '--download-db-only' "$calls")" -eq 3
check "DB download failure: summary says nothing was scanned" has "$out/summary.md" "No image was scanned"

# --- a full run ----------------------------------------------------------------

run full "$(inv example.com/vulns:1 example.com/nopkgs:1 example.com/eol:1 example.com/indexgap:1 example.com/single:1)"
check "full run exits 0 (findings and gaps don't fail)" test "$rc" -eq 0
check "databases downloaded once" test "$(grep -c -- '--download-db-only' "$calls")" -eq 1
check "Java database downloaded once" test "$(grep -c -- '--download-java-db-only' "$calls")" -eq 1
check "every scan call skips the DB update" \
  test "$(grep -v -- '-only' "$calls" | grep -vc -- '--skip-db-update --skip-java-db-update' || true)" -eq 0
check "no failures" lines "$out/failures.txt" 0
check "summary: totals count unknown findings" has "$out/summary.md" "2 low, 2 unknown."
check "summary: Unknown and Note columns" has "$out/summary.md" "| Unknown | Note |"
check "summary: vulns row counts each severity" \
  has "$out/summary.md" '| `example.com/vulns:1` | linux/amd64 | chart | tag | 1 | 1 | 1 | 1 | 1 |  |'
check "summary: no-packages image is marked, not clean" \
  has "$out/summary.md" '| `example.com/nopkgs:1` | linux/amd64 | chart | tag | 0 | 0 | 0 | 0 | 0 | no packages detected |'
check "summary: EOL image is marked" \
  has "$out/summary.md" '| end-of-life distro (alpine 3.17.10) |'
check "summary: not-assessable count" \
  has "$out/summary.md" "Not assessable: 2 scan(s) with no packages detected, 2 on an end-of-life distro"
check "summary: inventory notes under Not covered" has "$out/summary.md" "- EnvoyProxy sets no proxy image (test note)"
check "index gap recorded" has "$out/platform-gaps.txt" "example.com/indexgap:1  not published for linux/arm64"
check "single-platform gap recorded" \
  has "$out/platform-gaps.txt" "example.com/single:1  not published for linux/arm64 (single-platform image: linux/amd64)"
check "single-platform gap: arm64 results discarded" \
  test ! -e "$out/findings/example.com_single_1__linux_arm64.json"
check "findings.jsonl: one line per finding, gaps excluded" test "$(wc -l <"$out/findings.jsonl")" -eq 12
check "findings.jsonl: unknown severity kept" \
  test "$(jq -s 'map(select(.severity == "UNKNOWN")) | length' "$out/findings.jsonl")" -eq 2
check "summary: 8 of 8 scans completed, 2 gaps" \
  has "$out/summary.md" "8 of 8 image/platform scans completed (2 not published for that platform)"

# --- failures and retries ---------------------------------------------------------

run broken "$(inv example.com/vulns:1 example.com/broken:1)"
check "a pull that keeps failing exits 1" test "$rc" -eq 1
check "broken image: both platforms in failures.txt" test "$(grep -c 'example.com/broken:1' "$out/failures.txt")" -eq 2
check "broken image: 3 attempts per platform" test "$(grep -c 'cyclonedx.*example.com/broken:1' "$calls")" -eq 6
check "broken image: 2 retries per platform recorded" test "$(grep -c 'example.com/broken:1' "$out/retries.txt")" -eq 4
check "broken image: other images still scanned" has "$out/summary.md" '| `example.com/vulns:1` | linux/amd64 | chart | tag | 1 |'
check "broken image: summary still written, with the failure" has "$out/summary.md" "| scan failed |"

run flaky "$(inv example.com/flaky:1)"
check "a pull that recovers exits 0" test "$rc" -eq 0
check "flaky image: no failure" lines "$out/failures.txt" 0
check "flaky image: the retry is recorded" has "$out/retries.txt" "example.com/flaky:1 (linux/amd64) attempt 1 of 3"
check "flaky image: the summary reports retries" has "$out/summary.md" "failed attempt(s) were retried"

run flakyarch "$(inv example.com/flakyarch:1)"
check "an os/arch lookup that recovers exits 0" test "$rc" -eq 0
check "flaky arch lookup: no failure" lines "$out/failures.txt" 0
check "flaky arch lookup: still detected as single-platform" \
  has "$out/platform-gaps.txt" "example.com/flakyarch:1  not published for linux/arm64"
check "flaky arch lookup: the retry is recorded" has "$out/retries.txt" "os/architecture attempt 1 of 3"

echo
echo "$pass passed, $fail failed"
((fail == 0))
