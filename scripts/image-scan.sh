#!/usr/bin/env bash
# Scans every image in an imagepin inventory for known vulnerabilities, once
# per platform NIC can deploy on (PLATFORMS, default "linux/amd64 linux/arm64").
#
# Images are scanned by the reference exactly as NIC renders it, usually
# repo:tag. A tag can move, so a later pull may return a different image than
# the one scanned here.
#
# For each image and platform: Trivy builds a CycloneDX SBOM from the image the
# registry serves for that platform, then scans that SBOM, so the findings
# describe exactly the SBOM kept. Outputs (under OUT, default dist/image-scan):
#   sbom/<image>__<platform>.cdx.json   SBOM per image and platform
#   findings/<image>__<platform>.json   Trivy findings per image and platform
#   findings.jsonl                      every finding, one line each, tagged with its image and platform
#   platform-gaps.txt                   platforms a vendor doesn't publish an image for
#   failures.txt                        images that couldn't be pulled or scanned
#   retries.txt                         attempts that failed and were retried (e.g. registry 429s)
#   logs/<image>__<platform>.log        Trivy's errors for each attempt
#   summary.md                          counts per image and platform (CI appends it to the job summary)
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
# platform a vendor doesn't publish: that is recorded as a limitation for
# deployments on that platform. It exits 1 only on functional failures: the
# Trivy databases couldn't be downloaded, or an image couldn't be pulled or
# scanned.
#
# Platform gaps are detected two ways, because Trivy reports them two ways:
#   - a multi-platform image (an index) without the platform: Trivy fails with
#     "no child with platform <platform> in index". Any other error is a failure.
#   - a single-platform image (no index): Trivy ignores --platform and scans
#     the one image there is, whatever its architecture, and exits 0. Such an
#     image has the same image ID on every platform requested, so for those
#     the script reads the image's own os/architecture and treats every
#     platform it doesn't match as a gap, discarding that platform's results.
#
# RETRY_DELAY (default 20) is the back-off in seconds before the second attempt;
# the third waits twice that. scripts/test-image-scan.sh sets it to 0.
#
# Usage: scripts/image-scan.sh [inventory.json] [out-dir]
#   Produce the inventory first: go run ./cmd/imagepin inventory -o dist/image-scan/inventory.json
set -euo pipefail

inventory="${1:-dist/image-scan/inventory.json}"
out="${2:-dist/image-scan}"
read -r -a platforms <<<"${PLATFORMS:-linux/amd64 linux/arm64}"
scanned="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
retry_delay="${RETRY_DELAY:-20}"

for tool in trivy jq; do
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
if ((${#platforms[@]} == 0)); then
  echo "PLATFORMS is empty" >&2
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

# One scan target per image and platform, with what the summary and findings
# need about it.
targets() {
  jq -c --arg platforms "${platforms[*]}" '.images[] | . as $i | ($platforms | split(" "))[] | {
    image: $i.ref, status: $i.status, setBy: $i.setBy, sources: $i.sources, platform: .
  }' "$inventory"
}

# File name for an image and platform:
# registry/repo:tag + linux/arm64 -> registry_repo_tag__linux_arm64
fname() { printf '%s__%s' "$1" "$2" | tr '/:@' '___'; }

# The exact message Trivy 0.76 gives when an index has no image for the
# platform. Matched specifically so other errors stay failures.
gap_message() { printf 'no child with platform %s in index' "$1"; }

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

# image_arch prints the os/architecture of the image Trivy pulls for a
# platform, retrying like a scan does so one registry 429 isn't a failure.
image_arch() {
  local ref="$1" platform="$2" log="$3" attempt actual
  for attempt in 1 2 3; do
    if actual="$(trivy -q image --skip-db-update --skip-java-db-update --image-src remote \
        --platform "$platform" --format json --scanners license "$ref" 2>>"$log" |
        jq -er '.Metadata.ImageConfig | "\(.os)/\(.architecture)"')"; then
      echo "$actual"
      return 0
    fi
    if ((attempt < 3)); then
      echo "retry arch  $platform  $ref (attempt $attempt of 3 failed): $(last_error "$log")" >&2
      echo "$ref ($platform) os/architecture attempt $attempt of 3: $(last_error "$log")" >>"$retries"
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

# image_id prints the image ID Trivy recorded in an SBOM.
image_id() {
  jq -r '.metadata.component.properties[]? | select(.name == "aquasecurity:trivy:ImageID") | .value' "$1"
}

# last_error prints the last error Trivy logged, shortened to one line.
last_error() {
  grep -E 'FATAL|ERROR' "$1" | tail -n1 | cut -c1-300 || true
}

# scan_target pulls one image for one platform, writes its SBOM and findings,
# and prints its outcome: ok, gap or failed. Every error except a platform gap
# is retried (meant for registry rate limits and timeouts; a permanent error
# such as a missing tag fails after 3 attempts). Every attempt's errors
# are kept in the log, and each retry is reported on stderr and in retries.txt,
# so a run that recovered from a 429 still shows it.
scan_target() {
  local ref="$1" platform="$2" f="$3" log="$out/logs/$3.log" attempt err
  : >"$log"
  for attempt in 1 2 3; do
    echo "--- attempt $attempt of 3" >>"$log"
    if trivy -q image --skip-db-update --skip-java-db-update --image-src remote --platform "$platform" \
        --format cyclonedx --output "$out/sbom/$f.cdx.json" "$ref" 2>>"$log"; then
      if trivy -q sbom --skip-db-update --skip-java-db-update --format json --output "$out/findings/$f.json" "$out/sbom/$f.cdx.json" 2>>"$log"; then
        echo ok
        return
      fi
    elif grep -qF "$(gap_message "$platform")" "$log"; then
      rm -f "$out/sbom/$f.cdx.json"
      echo gap
      return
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
  printf '## Image vulnerability scan\n\n**No image was scanned:** the Trivy databases could not be downloaded. See `logs/trivy-db.log` in the artifact.\n' >"$out/summary.md"
  exit 1
fi

while IFS= read -r t; do
  ref="$(jq -r .image <<<"$t")"
  platform="$(jq -r .platform <<<"$t")"
  f="$(fname "$ref" "$platform")"
  outcome="$(scan_target "$ref" "$platform" "$f")"
  case "$outcome" in
    ok) echo "ok    $platform  $ref" ;;
    gap)
      echo "gap   $platform  $ref"
      echo "$ref  not published for $platform" >>"$gaps"
      ;;
    *)
      echo "FAIL  $platform  $ref (see $out/logs/$f.log)"
      echo "scan  $ref ($platform): $(last_error "$out/logs/$f.log")" >>"$failures"
      ;;
  esac
  jq -c --arg o "$outcome" '. + {outcome: $o}' <<<"$t" >>"$results"
done < <(targets)

# Single-platform images. When every platform that scanned returned the same
# image ID, the reference may be one image rather than an index, and Trivy
# would have scanned it whatever --platform said. Read the os/architecture of
# what each such platform actually got, and turn a mismatch into a gap. An
# image with an index gap above is an index, so Trivy honoured --platform.
while IFS= read -r ref; do
  jq -e --arg r "$ref" 'select(.image == $r and .outcome == "gap")' "$results" >/dev/null && continue
  ids="$(for p in "${platforms[@]}"; do
    s="$out/sbom/$(fname "$ref" "$p").cdx.json"
    if [[ -f "$s" ]]; then image_id "$s"; fi
  done | sort -u)"
  # Several distinct IDs: an index, and Trivy chose per platform.
  [[ -n "$ids" && "$(wc -l <<<"$ids")" -eq 1 ]] || continue
  for p in "${platforms[@]}"; do
    f="$(fname "$ref" "$p")"
    [[ -f "$out/sbom/$f.cdx.json" ]] || continue
    if ! actual="$(image_arch "$ref" "$p" "$out/logs/$f.log")"; then
      echo "platform  $ref ($p): could not read the os/architecture of the image scanned" >>"$failures"
      jq -c --arg r "$ref" --arg p "$p" 'if .image == $r and .platform == $p then .outcome = "failed" else . end' \
        "$results" >"$results.tmp" && mv "$results.tmp" "$results"
      continue
    fi
    [[ "$actual" == "$p" ]] && continue
    echo "gap   $p  $ref (single-platform image: $actual)"
    rm -f "$out/sbom/$f.cdx.json" "$out/findings/$f.json"
    echo "$ref  not published for $p (single-platform image: $actual)" >>"$gaps"
    jq -c --arg r "$ref" --arg p "$p" 'if .image == $r and .platform == $p then .outcome = "gap" else . end' \
      "$results" >"$results.tmp" && mv "$results.tmp" "$results"
  done
done < <(jq -r '.images[].ref' "$inventory")

# Mark completed scans Trivy couldn't assess, so the summary doesn't show
# them as clean.
while IFS= read -r t; do
  f="$out/findings/$(fname "$(jq -r .image <<<"$t")" "$(jq -r .platform <<<"$t")").json"
  jq -c --arg a "$(assessment "$f")" '. + {assessment: $a}' <<<"$t"
done < <(jq -c 'select(.outcome == "ok")' "$results") >"$results.ok"
jq -c 'select(.outcome != "ok")' "$results" >"$results.rest"
cat "$results.ok" "$results.rest" >"$results"
rm -f "$results.ok" "$results.rest"

# One line per finding, tagged with the image it came from: the reference as
# NIC renders it, the platform scanned, and where in NIC the image is defined.
# This is the file later reporting, notification and tracking work builds on.
jq -c 'select(.outcome == "ok")' "$results" | while IFS= read -r t; do
  f="$out/findings/$(fname "$(jq -r .image <<<"$t")" "$(jq -r .platform <<<"$t")").json"
  jq -c --argjson t "$t" --arg scanned "$scanned" --arg out "$out/" '
    .Results[]? as $r | $r.Vulnerabilities[]? | {
      image: $t.image, platform: $t.platform,
      scanned: $scanned, sources: $t.sources,
      id: .VulnerabilityID, severity: .Severity,
      pkg: .PkgName, purl: (.PkgIdentifier.PURL // ""), path: (.PkgPath // ""),
      installed: .InstalledVersion, fixed: (.FixedVersion // ""),
      status: (.Status // "unknown"),
      where: ($r.Target | ltrimstr($out)), title: (.Title // ""), url: (.PrimaryURL // "")
    }' "$f"
done >"$out/findings.jsonl"

# Counts per image and platform; every target listed (including ones with no
# findings), then the platform gaps and any functional failures. The
# inventory's notes name what rendering can't see; they come before the table
# so a clean table isn't read as "everything is clean".
jq -rs --slurpfile inv "$inventory" --slurpfile f "$out/findings.jsonl" --rawfile fail "$failures" --rawfile gaps "$gaps" --rawfile retries "$retries" '
  def count($xs; $s): $xs | map(select(. == $s)) | length;
  . as $targets
  | ($f | map(.severity)) as $all
  | ($targets | map(. as $t | ($f | map(select(.image == $t.image and .platform == $t.platform)) | map(.severity)) as $s | {
      name: $t.image, platform: $t.platform, setBy: $t.setBy, status: $t.status, outcome: $t.outcome,
      c: count($s; "CRITICAL"), h: count($s; "HIGH"), m: count($s; "MEDIUM"), l: count($s; "LOW"),
      u: count($s; "UNKNOWN"), note: ($t.assessment // "")
    }) | sort_by({failed: 0, ok: 1, gap: 2}[.outcome], -.c, -.h, -.m, .name, .platform)) as $rows
  | "## Image vulnerability scan",
    "",
    "\($rows | map(select(.outcome == "ok")) | length) of \($rows | map(select(.outcome != "gap")) | length) image/platform scans completed (\($rows | map(select(.outcome == "gap")) | length) not published for that platform). Findings: **\(count($all; "CRITICAL")) critical**, \(count($all; "HIGH")) high, \(count($all; "MEDIUM")) medium, \(count($all; "LOW")) low, \(count($all; "UNKNOWN")) unknown.",
    "Details for every finding are in the `findings.jsonl` artifact.",
    (($rows | map(select(.note == "no packages detected")) | length) as $np
     | ($rows | map(select(.note | startswith("end-of-life"))) | length) as $eol
     | if $np + $eol > 0 then "Not assessable: \($np) scan(s) with no packages detected, \($eol) on an end-of-life distro (see the Note column); their counts are not a clean result." else empty end),
    (($retries | split("\n") | map(select(length > 0)) | length) as $n
     | if $n > 0 then "\($n) failed attempt(s) were retried (registry rate limits and other errors); see `retries.txt` in the artifact." else empty end),
    "",
    "_These are unassessed scanner matches: a finding means an installed package version matches a published advisory, not that NIC is confirmed affected._",
    "",
    "_Images are scanned by tag; a tag can move between this scan and a deployment._",
    "",
    (($inv[0].notes // []) as $notes
     | if ($notes | length) > 0 then
         "### Not covered by this scan", "",
         "What the table below doesn'\''t show, or shows differently from a deployment:", "",
         ($notes[] | "- \(.)"), ""
       else empty end),
    "| Image | Platform | Set by | Status | Critical | High | Medium | Low | Unknown | Note |",
    "|---|---|---|---|--:|--:|--:|--:|--:|---|",
    ($rows[] |
      if .outcome == "failed" then "| `\(.name)` | \(.platform) | \(.setBy) | \(.status) | scan failed | | | | | |"
      elif .outcome == "gap" then "| `\(.name)` | \(.platform) | \(.setBy) | \(.status) | not published | | | | | |"
      else "| `\(.name)` | \(.platform) | \(.setBy) | \(.status) | \(.c) | \(.h) | \(.m) | \(.l) | \(.u) | \(.note) |" end),
    (if ($gaps | length) > 0 then
      "", "### Platform gaps", "",
      "Images the vendor doesn'\''t publish for a platform NIC supports. Deployments on that platform can'\''t run them.",
      "", "```", ($gaps | rtrimstr("\n")), "```"
     else empty end),
    (if ($fail | length) > 0 then
      "", "### Functional failures", "", "```", ($fail | rtrimstr("\n")), "```"
     else empty end)
' "$results" >"$out/summary.md"

cat "$out/summary.md"

if [[ -s "$failures" ]]; then
  echo "" >&2
  echo "FAIL: $(wc -l <"$failures") image scan(s) could not be completed; see $failures" >&2
  exit 1
fi
