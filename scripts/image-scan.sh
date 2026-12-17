#!/usr/bin/env bash
# Scans every image in an imagepin inventory for known vulnerabilities, by
# digest, once per platform NIC can deploy on.
#
# imagepin inventory resolves each rendered reference in its registry and
# records the digest it resolved to (for a digest pin, the pinned digest) and,
# under it, each platform's own image digest (imagepin inventory -platforms,
# default linux/amd64,linux/arm64). Each platform's image is scanned by that
# digest, so the findings describe exactly the image a node of that
# architecture pulls for the digest recorded. A reference NIC doesn't pin by
# digest can still pull a different image later if its tag moves; the
# inventory's status column says which ones.
#
# For each image and platform: Trivy builds a CycloneDX SBOM from that
# platform's image, then scans that SBOM, so the findings describe exactly the
# SBOM kept. Outputs (under OUT, default dist/image-scan):
#   sbom/<image>__<platform>.cdx.json   SBOM per image and platform
#   findings/<image>__<platform>.json   Trivy findings per image and platform
#   findings.jsonl                      every finding, one line each, tagged with its image, platform and digests
#   platform-gaps.txt                   platforms a vendor doesn't publish an image for
#   failures.txt                        images that couldn't be resolved, pulled or scanned, and on pull
#                                       request and local runs, pins whose tag and digest disagree
#   retries.txt                         attempts that failed and were retried (e.g. registry 429s)
#   logs/<image>__<platform>.log        Trivy's errors for each attempt
#   summary.md                          counts per image and platform (CI appends it to the job summary)
#   attestation/subjects.txt            every digest scanned, index and per-platform (sha256sum format)
#   attestation/predicate.json          the report manifest CI signs: hashes of the report files,
#                                       per-image SBOM and findings hashes, counts, gaps and run identity
#
# Running this locally produces the same attestation inputs CI would sign, so
# a local run shows exactly what would be attested. Only completed scans are
# subjects: a signed statement must not name an image that wasn't scanned.
#
# The vulnerability and Java databases are downloaded once, before any image is
# scanned, with the same retries as a scan. If they can't be downloaded the
# script exits 1 straight away, naming that cause, instead of failing every
# image in turn. Every scan then runs with --skip-db-update.
#
# An image Trivy can't assess is marked in the summary rather than shown as
# clean: "no packages detected" when Trivy found nothing to match advisories
# against, and "end-of-life distro" when the OS no longer gets security
# updates, so advisories for it stop being published.
#
# Findings never fail this script: it reports, it doesn't gate. Neither does a
# platform a vendor doesn't publish (the inventory's missingPlatforms): that is
# recorded as a limitation for deployments on that platform. It exits 1 only on
# functional failures: the Trivy databases couldn't be downloaded, an image
# couldn't be resolved when the inventory was built, or an image couldn't be
# pulled or scanned.
#
# On pull requests and local runs (GITHUB_EVENT_NAME pull_request or unset) it
# also exits 1 on a pin whose tag no longer resolves to the pinned digest, or
# whose tag couldn't be looked up (the inventory's tagMismatch and
# tagCheckError): reviewers would read a version that isn't the image that
# runs. Every image is still scanned first. Any other event, such as the
# scheduled and manual runs, only lists those pins in the summary, so a tag
# re-pushed upstream doesn't make the nightly report incomplete and unsigned.
#
# RETRY_DELAY (default 20) is the back-off in seconds before the second attempt;
# the third waits twice that. scripts/test-image-scan.sh sets it to 0.
#
# Usage: scripts/image-scan.sh [inventory.json] [out-dir]
#   Produce the inventory first: go run ./cmd/imagepin inventory -o dist/image-scan/inventory.json
set -euo pipefail

inventory="${1:-dist/image-scan/inventory.json}"
out="${2:-dist/image-scan}"
scanned="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
retry_delay="${RETRY_DELAY:-20}"

for tool in trivy jq sha256sum; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "$tool not found in PATH" >&2
    exit 1
  fi
done
if [[ ! -f "$inventory" ]]; then
  echo "inventory not found: $inventory" >&2
  exit 1
fi
# jq 1.6 (Debian 12) exits 0 on an empty file even with -e, so check for one
# here rather than rely on the jq check below.
if [[ ! -s "$inventory" ]]; then
  echo "inventory is empty: $inventory" >&2
  exit 1
fi
if ! jq -e '(.images | length) > 0' "$inventory" >/dev/null; then
  echo "inventory has no images or is not valid JSON: $inventory" >&2
  exit 1
fi
# An inventory from before digest resolution lists references only; scanning
# it would scan nothing by digest and could look clean.
if ! jq -e 'all(.images[]; has("error") or (has("scanRef") and (has("platforms") or has("missingPlatforms"))))' \
  "$inventory" >/dev/null; then
  echo "inventory has no digest or platform data; regenerate it with the current imagepin (imagepin inventory)" >&2
  exit 1
fi

mkdir -p "$out/sbom" "$out/findings" "$out/logs"
failures="$out/failures.txt"
gaps="$out/platform-gaps.txt"
retries="$out/retries.txt"
results="$out/logs/results.jsonl" # one line per target: its outcome
: >"$failures"
: >"$gaps"
: >"$retries"
: >"$results"

# Images the inventory couldn't resolve are functional failures; they can't
# be scanned because there is no digest to scan.
jq -r '.images[] | select(.error) | "unresolved  \(.ref): \(.error)"' "$inventory" >>"$failures"
jq -c '.images[] | select(.error) | {image: .ref, status, setBy, sources, platform: "", outcome: "unresolved"}' \
  "$inventory" >>"$results"

# Pins whose tag and digest disagree fail pull request and local runs (see the
# header). The summary lists them on every run.
if [[ "${GITHUB_EVENT_NAME:-pull_request}" == "pull_request" ]]; then
  jq -r '.images[] | select(.tagMismatch or .tagCheckError) | "tag         \(.ref): \(.tagMismatch // .tagCheckError)"' \
    "$inventory" >>"$failures"
fi

# Platforms a vendor doesn't publish: a limitation for deployments there.
jq -r '.images[] | select(.scanRef) | .ref as $r | (.missingPlatforms // [])[] | "\($r)  not published for \(.)"' \
  "$inventory" >>"$gaps"
jq -c '.images[] | select(.scanRef) | . as $i | (.missingPlatforms // [])[] | {
  image: $i.ref, status: $i.status, setBy: $i.setBy, sources: $i.sources, platform: ., outcome: "gap"
}' "$inventory" >>"$results"

# One scan target per image and platform: the image's name with that
# platform's own digest, plus what the summary and findings need about it.
targets() {
  jq -c '.images[] | select(.scanRef) | . as $i | ($i.platforms // [])[] | {
    image: $i.ref, status: $i.status, setBy: $i.setBy, sources: $i.sources,
    platform: .platform, digest: .digest, indexDigest: $i.digest,
    scanRef: (($i.scanRef | sub("@sha256:[a-f0-9]+$"; "")) + "@" + .digest)
  }' "$inventory"
}

# File name for an image and platform:
# registry/repo:tag + linux/arm64 -> registry_repo_tag__linux_arm64
fname() { printf '%s__%s' "$1" "$2" | tr '/:@' '___'; }

# download_dbs fetches the vulnerability and Java databases once, so a
# database outage is one clear error rather than a failure per image. A cached
# copy that is still current is reused; a stale one is refreshed.
download_dbs() {
  local log="$out/logs/trivy-db.log" attempt
  : >"$log"
  for attempt in 1 2 3; do
    echo "--- attempt $attempt of 3" >>"$log"
    if trivy -q image --download-db-only 2>>"$log" &&
      trivy -q image --download-java-db-only 2>>"$log"; then
      return 0
    fi
    if ((attempt < 3)); then
      echo "retry Trivy databases (attempt $attempt of 3 failed): $(last_error "$log")" >&2
      echo "Trivy databases attempt $attempt of 3: $(last_error "$log")" >>"$retries"
      sleep $((attempt * retry_delay))
    fi
  done
  return 1
}

# assessment prints why a scan that completed can't be read as clean, if it
# can't: Trivy found no packages, or the OS is past end of life.
assessment() {
  jq -r 'if ((.Results // []) | length) == 0 then "no packages detected"
    elif .Metadata.OS.EOSL == true then "end-of-life distro (\(.Metadata.OS.Family) \(.Metadata.OS.Name))"
    else "" end' "$1"
}

# last_error prints the last error Trivy logged, shortened to one line.
last_error() {
  grep -E 'FATAL|ERROR' "$1" | tail -n1 | cut -c1-300 || true
}

# scan_target pulls one platform's image by its digest, writes its SBOM and
# findings, and prints its outcome: ok or failed. Every error is retried
# (meant for registry rate limits and timeouts; a permanent error such as a
# deleted digest fails after 3 attempts). Every attempt's errors are kept in
# the log, and each retry is reported on stderr and in retries.txt, so a run
# that recovered from a 429 still shows it.
scan_target() {
  local ref="$1" platform="$2" f="$3" log="$out/logs/$3.log" attempt err
  : >"$log"
  for attempt in 1 2 3; do
    echo "--- attempt $attempt of 3" >>"$log"
    if trivy -q image --skip-db-update --skip-java-db-update --image-src remote \
        --format cyclonedx --output "$out/sbom/$f.cdx.json" "$ref" 2>>"$log"; then
      if trivy -q sbom --skip-db-update --skip-java-db-update --format json --output "$out/findings/$f.json" "$out/sbom/$f.cdx.json" 2>>"$log"; then
        echo ok
        return
      fi
    fi
    if ((attempt < 3)); then
      err="$(last_error "$log")"
      echo "retry $platform  $ref (attempt $attempt of 3 failed): $err" >&2
      echo "$ref ($platform) attempt $attempt of 3: $err" >>"$retries"
      sleep $((attempt * retry_delay))
    fi
  done
  rm -f "$out/sbom/$f.cdx.json" "$out/findings/$f.json"
  echo failed
}

if ! download_dbs; then
  echo "FAIL: could not download the Trivy databases; no image was scanned. Trivy's errors: $out/logs/trivy-db.log" >&2
  echo "trivy databases: $(last_error "$out/logs/trivy-db.log")" >>"$failures"
  # shellcheck disable=SC2016 # a Markdown code span, not a shell expansion
  printf '## Image vulnerability scan\n\n**No image was scanned:** the Trivy databases could not be downloaded. See `logs/trivy-db.log` in the artifact.\n' >"$out/summary.md"
  exit 1
fi

while IFS= read -r t; do
  image="$(jq -r .image <<<"$t")"
  ref="$(jq -r .scanRef <<<"$t")"
  platform="$(jq -r .platform <<<"$t")"
  f="$(fname "$image" "$platform")"
  outcome="$(scan_target "$ref" "$platform" "$f")"
  case "$outcome" in
    ok) echo "ok    $platform  $ref" ;;
    *)
      echo "FAIL  $platform  $ref (see $out/logs/$f.log)"
      echo "scan  $image ($platform, $ref): $(last_error "$out/logs/$f.log")" >>"$failures"
      ;;
  esac
  if [[ "$outcome" == ok ]]; then
    jq -c --arg a "$(assessment "$out/findings/$f.json")" '. + {outcome: "ok", assessment: $a}' <<<"$t"
  else
    jq -c '. + {outcome: "failed"}' <<<"$t"
  fi >>"$results"
done < <(targets)

# One line per finding, tagged with the image it came from: the reference as
# NIC renders it, the platform and its exact digest scanned, the digest the
# reference resolved to (the index NIC deploys, for a multi-platform image),
# and where in NIC the image is defined. This is the file later reporting,
# notification and tracking work builds on.
jq -c 'select(.outcome == "ok")' "$results" | while IFS= read -r t; do
  f="$out/findings/$(fname "$(jq -r .image <<<"$t")" "$(jq -r .platform <<<"$t")").json"
  jq -c --argjson t "$t" --arg scanned "$scanned" --arg out "$out/" '
    .Results[]? as $r | $r.Vulnerabilities[]? | {
      image: $t.image,
      short: ($t.image | sub("@sha256:(?<d>[a-f0-9]{12})[a-f0-9]+$"; "@\(.d)")),
      platform: $t.platform, scanRef: $t.scanRef,
      digest: $t.digest, indexDigest: $t.indexDigest,
      scanned: $scanned, sources: $t.sources,
      id: .VulnerabilityID, severity: .Severity,
      pkg: .PkgName, purl: (.PkgIdentifier.PURL // ""), path: (.PkgPath // ""),
      installed: .InstalledVersion, fixed: (.FixedVersion // ""),
      status: (.Status // "unknown"),
      where: ($r.Target | ltrimstr($out)), title: (.Title // ""), url: (.PrimaryURL // "")
    }' "$f"
done >"$out/findings.jsonl"

# Counts per image and platform; every target listed (including ones with no
# findings), then the platform gaps, pins whose tag no longer matches their
# digest, and any failures. The inventory's notes name what
# rendering can't see; they come before the table so a clean table isn't read
# as "everything is clean".
jq -rs --slurpfile inv "$inventory" --slurpfile f "$out/findings.jsonl" --rawfile fail "$failures" --rawfile gaps "$gaps" --rawfile retries "$retries" '
  def count($xs; $s): $xs | map(select(. == $s)) | length;
  def short: sub("@sha256:(?<d>[a-f0-9]{12})[a-f0-9]+$"; "@\(.d)");
  . as $targets
  | ($f | map(.severity)) as $all
  | ($targets | map(. as $t | ($f | map(select(.image == $t.image and .platform == $t.platform)) | map(.severity)) as $s | {
      name: ($t.image | short), platform: $t.platform, setBy: $t.setBy, status: $t.status, outcome: $t.outcome,
      digest: (($t.digest // "") | .[0:19]),
      c: count($s; "CRITICAL"), h: count($s; "HIGH"), m: count($s; "MEDIUM"), l: count($s; "LOW"),
      u: count($s; "UNKNOWN"), note: ($t.assessment // "")
    }) | sort_by({unresolved: 0, failed: 0, ok: 1, gap: 2}[.outcome], -.c, -.h, -.m, .name, .platform)) as $rows
  | ($inv[0].images | map(select(.tagMismatch or .tagCheckError))) as $tags
  | "## Image vulnerability scan",
    "",
    "\($rows | map(select(.outcome == "ok")) | length) of \($rows | map(select(.outcome == "ok" or .outcome == "failed")) | length) image/platform scans completed (\($rows | map(select(.outcome == "gap")) | length) not published for that platform; \($rows | map(select(.outcome == "unresolved")) | length) image(s) not resolved, so not scanned). Findings: **\(count($all; "CRITICAL")) critical**, \(count($all; "HIGH")) high, \(count($all; "MEDIUM")) medium, \(count($all; "LOW")) low, \(count($all; "UNKNOWN")) unknown.",
    "Details for every finding are in the `findings.jsonl` artifact.",
    (($rows | map(select(.note == "no packages detected")) | length) as $np
     | ($rows | map(select(.note | startswith("end-of-life"))) | length) as $eol
     | if $np + $eol > 0 then "Not assessable: \($np) scan(s) with no packages detected, \($eol) on an end-of-life distro (see the Note column); their counts are not a clean result." else empty end),
    (($retries | split("\n") | map(select(length > 0)) | length) as $n
     | if $n > 0 then "\($n) failed attempt(s) were retried (registry rate limits and other errors); see `retries.txt` in the artifact." else empty end),
    "",
    "_These are unassessed scanner matches: a finding means an installed package version matches a published advisory, not that NIC is confirmed affected._",
    "",
    "_Images are scanned by digest: each platform'\''s own image under the digest the reference resolved to when the inventory was generated (\($inv[0].generated)). A reference not pinned by digest (Status tag, latest or untagged) can pull a different image later if its tag moves._",
    "",
    (($inv[0].notes // []) as $notes
     | if ($notes | length) > 0 then
         "### Not covered by this scan", "",
         "What the table below doesn'\''t show, or shows differently from a deployment:", "",
         ($notes[] | "- \(.)"), ""
       else empty end),
    "| Image | Platform | Set by | Status | Digest scanned | Critical | High | Medium | Low | Unknown | Note |",
    "|---|---|---|---|---|--:|--:|--:|--:|--:|---|",
    ($rows[] |
      if .outcome == "unresolved" then "| `\(.name)` | | \(.setBy) | \(.status) | | not resolved | | | | | |"
      elif .outcome == "failed" then "| `\(.name)` | \(.platform) | \(.setBy) | \(.status) | `\(.digest)` | scan failed | | | | | |"
      elif .outcome == "gap" then "| `\(.name)` | \(.platform) | \(.setBy) | \(.status) | | not published | | | | | |"
      else "| `\(.name)` | \(.platform) | \(.setBy) | \(.status) | `\(.digest)` | \(.c) | \(.h) | \(.m) | \(.l) | \(.u) | \(.note) |" end),
    (if ($gaps | length) > 0 then
      "", "### Platform gaps", "",
      "Images the vendor doesn'\''t publish for a platform NIC supports. Deployments on that platform can'\''t run them.",
      "", "```", ($gaps | rtrimstr("\n")), "```"
     else empty end),
    (if ($tags | length) > 0 then
      "", "### Tag and digest disagree", "",
      "These pins record a tag beside a digest, but the tag now resolves to a different digest (or could not be looked up). The pinned digest is what was scanned and what gets deployed.",
      "", "```", ($tags[] | "\(.ref): \(.tagMismatch // .tagCheckError)"), "```"
     else empty end),
    (if ($fail | length) > 0 then
      "", "### Failures", "", "```", ($fail | rtrimstr("\n")), "```"
     else empty end)
' "$results" >"$out/summary.md"

# Attestation inputs. Subjects: every digest scanned, both the digest the
# reference resolved to (the index NIC deploys, for a multi-platform image)
# and each platform's image, so a lookup by either finds this run. Predicate:
# a manifest of the run, binding every report file by its hash. Only
# completed scans are subjects: a signed statement must not name an image
# that wasn't scanned.
mkdir -p "$out/attestation"
jq -r 'select(.outcome == "ok") | (.scanRef | sub("@sha256:[a-f0-9]+$"; "")) as $name
  | "\(.indexDigest)  \($name)", "\(.digest)  \($name)"' "$results" |
  sed 's/^sha256://' | sort -u >"$out/attestation/subjects.txt"
if (($(wc -l <"$out/attestation/subjects.txt") > 1024)); then
  echo "more than 1024 attestation subjects; split the attestation" >&2
  exit 1
fi

sha() { sha256sum "$1" | cut -d' ' -f1; }
reports="$(for f in inventory.json findings.jsonl summary.md platform-gaps.txt failures.txt; do
  if [[ "$f" == inventory.json ]]; then p="$inventory"; else p="$out/$f"; fi
  [[ -f "$p" ]] && jq -n --arg f "$f" --arg h "$(sha "$p")" '{($f): ("sha256:" + $h)}'
done | jq -s 'add')"
images="$(jq -c 'select(.outcome == "ok")' "$results" | while IFS= read -r t; do
  f="$(fname "$(jq -r .image <<<"$t")" "$(jq -r .platform <<<"$t")")"
  jq -c --argjson t "$t" --arg sbom "$(sha "$out/sbom/$f.cdx.json")" --arg fnd "$(sha "$out/findings/$f.json")" '
    [.Results[]?.Vulnerabilities[]?.Severity] as $s
    | def count($l): $s | map(select(. == $l)) | length;
    {image: $t.image, platform: $t.platform, digest: $t.digest, indexDigest: $t.indexDigest,
     sbom: ("sha256:" + $sbom), findings: ("sha256:" + $fnd),
     counts: {critical: count("CRITICAL"), high: count("HIGH"), medium: count("MEDIUM"), low: count("LOW"), unknown: count("UNKNOWN")}}
  ' "$out/findings/$f.json"
done | jq -s .)"
jq -n --argjson reports "$reports" --argjson images "$images" \
  --argjson trivy "$(trivy version --format json)" --arg scanned "$scanned" \
  --rawfile gaps "$gaps" --rawfile fail "$failures" '{
    assessment: "unassessed: scanner matches of installed package versions to published advisories; not confirmed impact on NIC",
    scanned: $scanned,
    scanner: {name: "trivy", version: $trivy.Version, vulnerabilityDB: ($trivy.VulnerabilityDB // null)},
    source: {
      repository: (env.GITHUB_REPOSITORY // "local"),
      commit: (env.GITHUB_SHA // null), ref: (env.GITHUB_REF // null),
      run: (if env.GITHUB_RUN_ID then "\(env.GITHUB_SERVER_URL)/\(env.GITHUB_REPOSITORY)/actions/runs/\(env.GITHUB_RUN_ID)" else null end)
    },
    complete: (($fail | length) == 0),
    reports: $reports,
    images: $images,
    platformGaps: ($gaps | split("\n") | map(select(length > 0)))
  }' >"$out/attestation/predicate.json"

cat "$out/summary.md"

if [[ -s "$failures" ]]; then
  echo "" >&2
  echo "FAIL: $(wc -l <"$failures") failure(s): images or image scans that could not be resolved or completed, or pins whose tag and digest disagree; see $failures" >&2
  exit 1
fi
