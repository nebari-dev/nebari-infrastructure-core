#!/usr/bin/env bash
# Offline tests for scripts/image-scan.sh.
#
# image-scan.sh decides what the nightly image report says and what CI signs:
# which images count as scanned, which are platform gaps, which are failures,
# which can't be read as clean, and which digests the attestation names. A
# regression there shows up as a shorter or greener report, or a signed
# statement about an image that wasn't scanned, not as an error, so this pins
# those decisions.
#
# `trivy` is replaced with a stub (written below) that plays back canned
# behaviour per image name, so nothing here touches a registry or the
# vulnerability database and it runs in the checkout-only Test job. The stub
# records every call so the tests can check how the script calls Trivy.
#
# Deliberately NOT covered:
#   - Real Trivy behaviour. The stub reproduces the outputs image-scan.sh
#     relies on, as Trivy 0.76.1 produces them: .Metadata.OS.EOSL, an absent
#     .Results, and `trivy version --format json`. A Trivy upgrade that changes
#     any of them needs a real run (make images-scan) to confirm.
#   - Resolving digests and platforms: imagepin inventory does that, and its
#     Go tests cover it. The inventories here are written by hand.
#   - The workflow around the script (caching, artifacts, signing).
#     image-security.yml runs the real thing on every PR that touches the
#     script, and signs on scheduled and manual runs on main.
#
# Run: ./scripts/test-image-scan.sh   (needs bash, jq and sha256sum)
set -euo pipefail

# image-scan.sh records the GitHub Actions run (GITHUB_REPOSITORY and the
# rest) in the predicate when those variables are set, as they are in CI.
# Unset them so the tests see a local run wherever they run.
unset GITHUB_REPOSITORY GITHUB_SHA GITHUB_REF GITHUB_RUN_ID GITHUB_SERVER_URL

# GITHUB_EVENT_NAME decides whether a pin whose tag and digest disagree fails
# the scan. Tests that depend on it set it through EVENT (see run); unset, the
# script treats the run as local.
unset GITHUB_EVENT_NAME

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
# Behaviour is chosen by the image name (the part before '@'):
#   example.com/vulns          one finding per severity
#   example.com/nopkgs         no packages: findings have no .Results
#   example.com/eol            OS packages on an end-of-life distro
#   example.com/broken         every pull fails
#   example.com/flaky          the first pull of each digest fails, then succeeds
#   anything else              packages, no findings
# Touch $STUB/db-fail to make the database download fail.
mkdir -p "$work/bin"
cat >"$work/bin/trivy" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
echo "$*" >>"$STUB/calls"
sub="" format="" output="" ref="" dbonly=0 jdbonly=0
args=("$@")
for ((i = 0; i < ${#args[@]}; i++)); do
  a="${args[$i]}"
  case "$a" in
    image | sbom | version) [[ -z "$sub" ]] && sub="$a" ;;
    --platform | --format | --output | --image-src | --scanners)
      i=$((i + 1))
      case "$a" in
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

if [[ "$sub" == version ]]; then
  jq -n '{Version: "0.76.1-stub", VulnerabilityDB: {Version: 2, UpdatedAt: "2026-12-17T00:00:00Z"}}'
  exit 0
fi

if ((dbonly || jdbonly)); then
  if [[ -e "$STUB/db-fail" ]]; then
    echo "FATAL	Fatal error	init error: DB error: failed to download vulnerability DB: 429 Too Many Requests" >&2
    exit 1
  fi
  exit 0
fi

# Counts calls per key, for "fails the first time" behaviours.
nth() {
  local n=0 key
  key="$(printf '%s' "$1" | tr '/:@' '___')"
  [[ -f "$STUB/count-$key" ]] && n="$(cat "$STUB/count-$key")"
  n=$((n + 1))
  echo "$n" >"$STUB/count-$key"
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

name="${ref%%@*}"
case "$name" in
  example.com/broken)
    echo "FATAL	Fatal error	unable to find the specified image \"$ref\"" >&2
    exit 1 ;;
  example.com/flaky)
    if [[ "$format" == cyclonedx && "$(nth "flaky-$ref")" -eq 1 ]]; then
      echo "FATAL	Fatal error	GET https://example.com/v2/: TOOMANYREQUESTS: rate limit" >&2
      exit 1
    fi ;;
esac

# SBOM generation.
jq -n --arg n "$name" --arg ref "$ref" '{metadata: {component: {name: $n,
  properties: [{name: "aquasecurity:trivy:RepoDigest", value: $ref}]}}}' >"$output"
STUB
chmod +x "$work/bin/trivy"

# hex <text>: a stable 64-character hex digest for test data.
hex() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }

# entry <ref> <platforms> [missing] [extra-json]: one inventory image as
# imagepin inventory resolves it. platforms and missing are space-separated
# os/arch lists; each platform gets its own digest, derived from the ref.
entry() {
  local ref="$1" plats="$2" missing="${3:-}" extra="${4:-}" p list="[]"
  [[ -n "$extra" ]] || extra='{}'
  for p in $plats; do
    list="$(jq -c --arg p "$p" --arg d "sha256:$(hex "$ref $p")" '. + [{platform: $p, digest: $d}]' <<<"$list")"
  done
  jq -nc --arg ref "$ref" --arg d "sha256:$(hex "$ref")" --argjson plats "$list" --arg m "$missing" --argjson x "$extra" '
    {ref: $ref, status: "tag", setBy: "chart", mutable: true, sources: ["test"],
     digest: $d, multiArch: true, scanRef: (($ref | sub(":[^:/]*$"; "")) + "@" + $d), platforms: $plats}
    + (if $m == "" then {} else {missingPlatforms: ($m | split(" "))} end) + $x'
}

# unresolved <ref> <error>: an image whose registry lookup failed.
unresolved() {
  jq -nc --arg ref "$1" --arg e "$2" '{ref: $ref, status: "tag", setBy: "chart", mutable: true, sources: ["test"], error: $e}'
}

both="linux/amd64 linux/arm64"

inv() { # inv <entry-json>...: an inventory with these images and one note
  jq -n '{generated: "2026-12-17T00:00:00Z", images: ($ARGS.positional | map(fromjson)),
    notes: ["EnvoyProxy sets no proxy image (test note)"]}' --args "$@"
}

# run <case> <inventory-json>: runs image-scan.sh with the stub, leaves the
# exit code in $rc and the output under $work/<case>/out. EVENT, when set, is
# passed to the script as GITHUB_EVENT_NAME.
run() {
  local c="$work/$1"
  mkdir -p "$c/stub"
  printf '%s' "$2" >"$c/inventory.json"
  export STUB="$c/stub"
  [[ -n "${DB_FAIL:-}" ]] && touch "$STUB/db-fail"
  rc=0
  env ${EVENT:+"GITHUB_EVENT_NAME=$EVENT"} PATH="$work/bin:$PATH" RETRY_DELAY=0 bash "$scan" "$c/inventory.json" "$c/out" \
    >"$c/stdout" 2>"$c/stderr" || rc=$?
  out="$c/out"
  calls="$STUB/calls"
  inventory="$c/inventory.json"
}

bt='`' # a Markdown code span delimiter, for the summary rows below

# short <ref> <platform>: the digest column the summary shows for a target.
short() { printf 'sha256:%s' "$(hex "$1 $2" | cut -c1-12)"; }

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

# An inventory written before digests were resolved: references only.
run tag-only-inventory '{"images": [{"ref": "example.com/vulns:1", "status": "tag", "setBy": "chart", "sources": ["test"]}]}'
check "inventory without digests exits 1" test "$rc" -eq 1
check "inventory without digests: names the cause" has "$work/tag-only-inventory/stderr" "no digest or platform data"
check "inventory without digests: no trivy call" test ! -e "$calls"

# --- database download ---------------------------------------------------------

DB_FAIL=1 run db-fail "$(inv "$(entry example.com/vulns:1 "$both")" "$(entry example.com/eol:1 "$both")")"
check "DB download failure exits 1" test "$rc" -eq 1
check "DB download failure: named once in failures.txt" lines "$out/failures.txt" 1
check "DB download failure: failures.txt names the databases" has "$out/failures.txt" "trivy databases:"
check "DB download failure: no image pulled" lacks "$calls" "cyclonedx"
check "DB download failure: retried 3 times, not per image" test "$(grep -c -- '--download-db-only' "$calls")" -eq 3
check "DB download failure: summary says nothing was scanned" has "$out/summary.md" "No image was scanned"
check "DB download failure: nothing to attest" test ! -e "$out/attestation/predicate.json"

# --- a full run ----------------------------------------------------------------

run full "$(inv "$(entry example.com/vulns:1 "$both")" "$(entry example.com/nopkgs:1 "$both")" \
  "$(entry example.com/eol:1 "$both")" "$(entry example.com/amdonly:1 linux/amd64 linux/arm64)" \
  "$(entry example.com/armonly:1 linux/arm64 linux/amd64)")"
check "full run exits 0 (findings and gaps don't fail)" test "$rc" -eq 0
check "databases downloaded once" test "$(grep -c -- '--download-db-only' "$calls")" -eq 1
check "Java database downloaded once" test "$(grep -c -- '--download-java-db-only' "$calls")" -eq 1
check "every scan call skips the DB update" \
  test "$(grep -v -- '-only' "$calls" | grep -v '^version' | grep -vc -- '--skip-db-update --skip-java-db-update' || true)" -eq 0
check "every image is pulled by a digest" \
  test "$(grep 'cyclonedx' "$calls" | grep -vc '@sha256:[a-f0-9]\{64\}$' || true)" -eq 0
check "each platform is pulled by its own digest" has "$calls" "example.com/vulns@sha256:$(hex "example.com/vulns:1 linux/arm64")"
check "no pull asks Trivy to choose a platform" lacks "$calls" "--platform"
check "8 pulls: one per published platform" test "$(grep -c 'cyclonedx' "$calls")" -eq 8
check "no failures" lines "$out/failures.txt" 0
check "summary: totals count unknown findings" has "$out/summary.md" "2 low, 2 unknown."
check "summary: Digest scanned, Unknown and Note columns" has "$out/summary.md" "| Digest scanned | Critical | High | Medium | Low | Unknown | Note |"
check "summary: vulns row counts each severity, with the digest scanned" \
  has "$out/summary.md" "| ${bt}example.com/vulns:1${bt} | linux/amd64 | chart | tag | ${bt}$(short example.com/vulns:1 linux/amd64)${bt} | 1 | 1 | 1 | 1 | 1 |  |"
check "summary: no-packages image is marked, not clean" \
  has "$out/summary.md" "| ${bt}example.com/nopkgs:1${bt} | linux/amd64 | chart | tag | ${bt}$(short example.com/nopkgs:1 linux/amd64)${bt} | 0 | 0 | 0 | 0 | 0 | no packages detected |"
check "summary: EOL image is marked" \
  has "$out/summary.md" '| end-of-life distro (alpine 3.17.10) |'
check "summary: not-assessable count" \
  has "$out/summary.md" "Not assessable: 2 scan(s) with no packages detected, 2 on an end-of-life distro"
check "summary: says images are scanned by digest" has "$out/summary.md" "_Images are scanned by digest"
check "summary: inventory notes under Not covered" has "$out/summary.md" "- EnvoyProxy sets no proxy image (test note)"
check "summary: gap row" has "$out/summary.md" "| ${bt}example.com/amdonly:1${bt} | linux/arm64 | chart | tag | | not published |"
check "gap from the inventory recorded" has "$out/platform-gaps.txt" "example.com/amdonly:1  not published for linux/arm64"
check "amd64 gap recorded" has "$out/platform-gaps.txt" "example.com/armonly:1  not published for linux/amd64"
check "a gap is not pulled" test "$(grep -c 'cyclonedx.*example.com/amdonly' "$calls")" -eq 1
check "findings.jsonl: one line per finding" test "$(wc -l <"$out/findings.jsonl")" -eq 12
check "findings.jsonl: unknown severity kept" \
  test "$(jq -s 'map(select(.severity == "UNKNOWN")) | length' "$out/findings.jsonl")" -eq 2
check "findings.jsonl: platform digest, index digest and scanRef recorded" \
  test "$(jq -s --arg d "sha256:$(hex "example.com/vulns:1 linux/arm64")" --arg i "sha256:$(hex example.com/vulns:1)" \
    'map(select(.platform == "linux/arm64" and .image == "example.com/vulns:1"
      and .digest == $d and .indexDigest == $i and .scanRef == "example.com/vulns@" + $d)) | length' "$out/findings.jsonl")" -eq 5
check "summary: 8 of 8 scans completed, 2 gaps" \
  has "$out/summary.md" "8 of 8 image/platform scans completed (2 not published for that platform; 0 image(s) not resolved, so not scanned)"

# --- attestation inputs ----------------------------------------------------------

subjects="$out/attestation/subjects.txt"
predicate="$out/attestation/predicate.json"
# vulns, nopkgs, eol: the index and 2 platforms each; amdonly, armonly: the index and 1 platform.
check "subjects: every index and platform digest scanned, once" lines "$subjects" 13
check "subjects: sha256sum format, name without digest" \
  has "$subjects" "$(hex "example.com/vulns:1 linux/amd64")  example.com/vulns"
check "subjects: the index digest" has "$subjects" "$(hex example.com/vulns:1)  example.com/vulns"
check "subjects: a gap's digest is not a subject" \
  test "$(grep -c "example.com/amdonly" "$subjects")" -eq 2
check "predicate: complete" test "$(jq .complete "$predicate")" = true
check "predicate: one entry per completed scan" test "$(jq '.images | length' "$predicate")" -eq 8
check "predicate: counts per scan" \
  test "$(jq -c '.images[] | select(.image == "example.com/vulns:1" and .platform == "linux/amd64") | .counts' "$predicate")" \
  = '{"critical":1,"high":1,"medium":1,"low":1,"unknown":1}'
check "predicate: scanner version" test "$(jq -r .scanner.version "$predicate")" = 0.76.1-stub
check "predicate: platform gaps" test "$(jq '.platformGaps | length' "$predicate")" -eq 2
check "predicate: a local run says so" test "$(jq -r .source.repository "$predicate")" = local
for f in inventory.json findings.jsonl summary.md platform-gaps.txt failures.txt; do
  if [[ "$f" == inventory.json ]]; then p="$inventory"; else p="$out/$f"; fi
  check "predicate: hash of $f" \
    test "$(jq -r --arg f "$f" '.reports[$f]' "$predicate")" = "sha256:$(sha256sum "$p" | cut -d' ' -f1)"
done
f="$(jq -r '.images[] | select(.image == "example.com/eol:1" and .platform == "linux/arm64") | .sbom' "$predicate")"
check "predicate: SBOM hash" test "$f" = "sha256:$(sha256sum "$out/sbom/example.com_eol_1__linux_arm64.cdx.json" | cut -d' ' -f1)"

# --- tag and digest disagree ------------------------------------------------------
#
# A pin whose tag no longer resolves to its digest (tagMismatch), or whose tag
# couldn't be looked up (tagCheckError), fails pull request and local runs and
# is only reported on every other event (scheduled and manual runs).

mismatched='{"status": "digest", "tagMismatch": "tag \"1\" resolves to sha256:e, but the pin records sha256:d"}'
mismatch_line='example.com/pinned:1: tag "1" resolves to sha256:e, but the pin records sha256:d'

run mismatch "$(inv "$(entry example.com/pinned:1 "$both" "" "$mismatched")")"
check "a disagreeing tag fails a local run" test "$rc" -eq 1
check "disagreeing tag: in failures.txt" has "$out/failures.txt" "tag         $mismatch_line"
check "disagreeing tag: the only failure" lines "$out/failures.txt" 1
check "disagreeing tag: still scanned on both platforms" test "$(grep -c 'cyclonedx.*example.com/pinned@' "$calls")" -eq 2
check "the pinned digest is what gets scanned" has "$calls" "example.com/pinned@sha256:$(hex "example.com/pinned:1 linux/amd64")"
check "summary: tag and digest disagree section" has "$out/summary.md" "### Tag and digest disagree"
check "summary: names the pin and the mismatch" has "$out/summary.md" "$mismatch_line"
check "summary: the disagreement is listed under Failures" has "$out/summary.md" "### Failures"
check "disagreeing tag: the FAIL message names it" has "$work/mismatch/stderr" "pins whose tag and digest disagree"
check "disagreeing tag: predicate not complete" test "$(jq .complete "$out/attestation/predicate.json")" = false
check "disagreeing tag: still a subject, since it was scanned" has "$out/attestation/subjects.txt" "example.com/pinned"

EVENT=pull_request run mismatch-pr "$(inv "$(entry example.com/pinned:1 "$both" "" "$mismatched")")"
check "a disagreeing tag fails a pull request run" test "$rc" -eq 1
check "pull request: in failures.txt" has "$out/failures.txt" "tag         $mismatch_line"

EVENT=schedule run mismatch-schedule "$(inv "$(entry example.com/pinned:1 "$both" "" "$mismatched")")"
check "a disagreeing tag doesn't fail a scheduled run" test "$rc" -eq 0
check "scheduled: no failure" lines "$out/failures.txt" 0
check "scheduled: summary still names the pin" has "$out/summary.md" "$mismatch_line"
check "scheduled: no Failures section" lacks "$out/summary.md" "### Failures"
check "scheduled: predicate complete, so it can be signed" test "$(jq .complete "$out/attestation/predicate.json")" = true

EVENT=workflow_dispatch run mismatch-manual "$(inv "$(entry example.com/pinned:1 "$both" "" "$mismatched")")"
check "a disagreeing tag doesn't fail a manual run" test "$rc" -eq 0
check "manual: no failure" lines "$out/failures.txt" 0

EVENT=pull_request run unchecked-pr "$(inv "$(entry example.com/pinned:2 "$both" "" '{"status": "digest", "tagCheckError": "registry said no"}')")"
check "a tag that couldn't be looked up fails a pull request run" test "$rc" -eq 1
check "unchecked tag: in failures.txt with the error" has "$out/failures.txt" "tag         example.com/pinned:2: registry said no"

EVENT=pull_request run agree-pr "$(inv "$(entry example.com/pinned:1 "$both" "" '{"status": "digest"}')")"
check "a pull request run with every tag agreeing exits 0" test "$rc" -eq 0
check "agreeing tags: no failure" lines "$out/failures.txt" 0
check "agreeing tags: no tag and digest section" lacks "$out/summary.md" "### Tag and digest disagree"
check "agreeing tags: predicate complete" test "$(jq .complete "$out/attestation/predicate.json")" = true

# --- failures and retries ---------------------------------------------------------

run unresolved "$(inv "$(entry example.com/vulns:1 "$both")" "$(unresolved example.com/gone:1 "registry said no")")"
check "an unresolved image exits 1" test "$rc" -eq 1
check "unresolved image: in failures.txt with the error" has "$out/failures.txt" "unresolved  example.com/gone:1: registry said no"
check "unresolved image: never pulled" lacks "$calls" "example.com/gone"
check "unresolved image: other images still scanned" has "$out/summary.md" "| ${bt}example.com/vulns:1${bt} | linux/amd64 |"
check "unresolved image: summary row" has "$out/summary.md" "| ${bt}example.com/gone:1${bt} | | chart | tag | | not resolved |"
check "unresolved image: counted in the summary" has "$out/summary.md" "1 image(s) not resolved, so not scanned"
check "unresolved image: predicate not complete" test "$(jq .complete "$out/attestation/predicate.json")" = false
check "unresolved image: not a subject" lacks "$out/attestation/subjects.txt" "example.com/gone"

run broken "$(inv "$(entry example.com/vulns:1 "$both")" "$(entry example.com/broken:1 "$both")")"
check "a pull that keeps failing exits 1" test "$rc" -eq 1
check "broken image: both platforms in failures.txt" test "$(grep -c 'example.com/broken:1' "$out/failures.txt")" -eq 2
check "broken image: 3 attempts per platform" test "$(grep -c 'cyclonedx.*example.com/broken@' "$calls")" -eq 6
check "broken image: 2 retries per platform recorded" test "$(grep -c 'example.com/broken@' "$out/retries.txt")" -eq 4
check "broken image: other images still scanned" has "$out/summary.md" "| ${bt}example.com/vulns:1${bt} | linux/amd64 | chart | tag | ${bt}$(short example.com/vulns:1 linux/amd64)${bt} | 1 |"
check "broken image: summary still written, with the failure" has "$out/summary.md" "| scan failed |"
check "broken image: not a subject" lacks "$out/attestation/subjects.txt" "example.com/broken"
check "broken image: predicate not complete" test "$(jq .complete "$out/attestation/predicate.json")" = false
check "broken image: the other scans are still in the predicate" test "$(jq '.images | length' "$out/attestation/predicate.json")" -eq 2

run flaky "$(inv "$(entry example.com/flaky:1 "$both")")"
check "a pull that recovers exits 0" test "$rc" -eq 0
check "flaky image: no failure" lines "$out/failures.txt" 0
check "flaky image: the retry is recorded" has "$out/retries.txt" "example.com/flaky@sha256:$(hex "example.com/flaky:1 linux/amd64") (linux/amd64) attempt 1 of 3"
check "flaky image: the summary reports retries" has "$out/summary.md" "failed attempt(s) were retried"
check "flaky image: complete" test "$(jq .complete "$out/attestation/predicate.json")" = true

echo
echo "$pass passed, $fail failed"
((fail == 0))
