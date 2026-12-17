#!/usr/bin/env bash
# Asks Shiplet what to build, builds and pushes it, then waits for the deploy.
set -euo pipefail

url="${SHIPLET_URL%/}"
work="$(mktemp -d)"
chmod 700 "$work"
trap 'rm -rf "$work"' EXIT

fail() { echo "::error::$*"; exit 1; }

# A fresh identity token per request: they only live for a few minutes.
token() {
  curl -fsS --retry 3 -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
    "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$(jq -rn --arg v "$url" '$v|@uri')" | jq -r .value
}

# api METHOD PATH OUT [BODY_FILE]
api() {
  local method="$1" path="$2" out="$3" code auth
  local args=(-sS -X "$method" -o "$out" -w '%{http_code}' --max-time 900 -H 'Content-Type: application/json')
  [[ $# -lt 4 ]] || args+=(--data-binary "@$4")
  auth="$(token)" || fail "Could not get an identity token. Does the workflow have 'id-token: write'?"
  # Header from a file, so the token is in no process list.
  printf 'Authorization: Bearer %s\n' "$auth" > "$work/auth"
  code="$(curl "${args[@]}" -H "@$work/auth" "$url$path")" || fail "Could not reach $url"
  rm -f "$work/auth"
  [[ "$code" == 200 ]] || fail "Shiplet: $(jq -r '.error // "unexpected answer"' "$out" 2>/dev/null || echo "status $code")"
}

[[ -n "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]] || fail "Add 'id-token: write' to the workflow's permissions."

api POST /ci/v1/plan "$work/plan.json"
# Hide build-time values in the log, line by line.
jq -r '.projects[].builds[] | (.secrets // {}), (.args // {}) | .[] | tostring | split("\n")[] | select(length >= 4)' "$work/plan.json" |
  while IFS= read -r line; do
    line="${line//'%'/%25}"
    echo "::add-mask::$line"
  done

platform="$(jq -r .platform "$work/plan.json")"
printf '%s' "$REGISTRY_TOKEN" | docker login "$(jq -r .registry "$work/plan.json")" -u "$REGISTRY_USER" --password-stdin >/dev/null

projects="$(jq '.projects | length' "$work/plan.json")"
for ((p = 0; p < projects; p++)); do
  jq ".projects[$p]" "$work/plan.json" > "$work/project.json"
  name="$(jq -r .project "$work/project.json")"
  prefix="$(jq -r .images "$work/project.json")"
  echo '{}' > "$work/images.json"

  builds="$(jq '.builds | length' "$work/project.json")"
  for ((b = 0; b < builds; b++)); do
    jq ".builds[$b]" "$work/project.json" > "$work/build.json"
    service="$(jq -r .service "$work/build.json")"
    if jq -e '.reuse' "$work/build.json" >/dev/null; then
      echo "$service: no changes, keeping the live image"
      jq --slurpfile b "$work/build.json" --arg s "$service" '.[$s] = {reuse: $b[0].reuse}' "$work/images.json" > "$work/next"
      mv "$work/next" "$work/images.json"
      continue
    fi
    tag="$(jq -r .tag "$work/build.json")"
    image="$prefix$service"
    context="$(jq -r .context "$work/build.json")"
    rm -f "$work/Dockerfile" "$work/Dockerfile.dockerignore"
    args=(buildx build --platform "$platform" --provenance=false --push -t "$image:$tag"
      --label "org.opencontainers.image.source=$REPO_URL"
      --cache-from "type=gha,scope=$image" --cache-to "type=gha,mode=max,scope=$image"
      --metadata-file "$work/meta.json")
    if jq -e '.dockerfileBody' "$work/build.json" >/dev/null; then
      jq -rj .dockerfileBody "$work/build.json" > "$work/Dockerfile"
      dockerfile="$work/Dockerfile"
      # BuildKit prefers this file over the repository's own, so only fill a gap.
      [[ -e "$context/.dockerignore" ]] || jq -rj .dockerignore "$work/plan.json" > "$dockerfile.dockerignore"
    else
      dockerfile="$(jq -r .dockerfile "$work/build.json")"
    fi
    args+=(-f "$dockerfile")
    target="$(jq -r '.target // empty' "$work/build.json")"
    [[ -z "$target" ]] || args+=(--target "$target")
    while IFS= read -r -d '' arg; do args+=(--build-arg "$arg"); done \
      < <(jq -j '(.args // {}) | to_entries[] | "\(.key)=\(.value)\u0000"' "$work/build.json")
    # KEY='value' lines, with ' written as '\''.
    jq -rj --arg q "'" '(.secrets // {}) | to_entries[] | .key + "=" + $q + (.value | split($q) | join($q + "\\" + $q + $q)) + $q + "\n"' "$work/build.json" > "$work/secrets"
    [[ ! -s "$work/secrets" ]] || args+=(--secret "id=shiplet_env,src=$work/secrets")

    echo "::group::Build $name/$service"
    docker "${args[@]}" "$context"
    echo "::endgroup::"
    digest="$(jq -r '."containerimage.digest"' "$work/meta.json")"
    jq --arg s "$service" --arg t "$tag" --arg d "$digest" '.[$s] = {tag: $t, digest: $d}' "$work/images.json" > "$work/next"
    mv "$work/next" "$work/images.json"
  done

  REGISTRY_USER="$REGISTRY_USER" REGISTRY_TOKEN="$REGISTRY_TOKEN" jq --slurpfile images "$work/images.json" \
    '{project, env, images: $images[0], registryUser: env.REGISTRY_USER, registryToken: env.REGISTRY_TOKEN}' \
    "$work/project.json" > "$work/request.json"
  api POST /ci/v1/deploy "$work/deploy.json" "$work/request.json"
  rm -f "$work/request.json"
  id="$(jq -r .id "$work/deploy.json")"
  link="$(jq -r .url "$work/deploy.json")"
  echo "Deploying $name: $link"
  last=""
  for ((i = 0; ; i++)); do
    ((i < 360)) || fail "Still not finished after 30 minutes: $link"
    api GET "/ci/v1/deployments/$id" "$work/status.json"
    status="$(jq -r .status "$work/status.json")"
    [[ "$status" == "$last" ]] || echo "  $status"
    last="$status"
    if jq -e .done "$work/status.json" >/dev/null; then break; fi
    sleep 5
  done
  case "$status" in
    live | replaced) echo "### $name is live: $link" >> "${GITHUB_STEP_SUMMARY:-/dev/null}" ;;
    superseded) echo "::notice::A newer commit is being deployed instead." ;;
    *) fail "$name: $(jq -r .error "$work/status.json"). Details: $link" ;;
  esac
done
