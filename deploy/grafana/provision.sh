#!/usr/bin/env bash
# provision.sh installs the cost-collector dashboards into a Grafana. Run it again after each change: it replaces them.
#
# It does these steps:
#   1. It checks the login and the Infinity plugin.
#   2. It creates or updates the Infinity data source "EKS Cost Collector" (uid eks-cost-collector-infinity).
#   3. It creates the folder "Cost Collector" (uid cost-collector) when it is missing.
#   4. It imports each dashboards/*.json into the folder with overwrite. The input DS_INFINITY is the data source.
# A dashboard keeps its uid, so each run replaces the same dashboard. Dashboards outside dashboards/ do not change.
#
# Settings (environment). When GRAFANA_PASSWORD is not set, the script reads .envrc in the repository root.
#   GRAFANA_URL              Grafana address, for example https://grafana.example.com (required)
#   GRAFANA_USER             Grafana admin user. Default: admin
#   GRAFANA_PASSWORD         Grafana admin password (required). It is used only in the curl calls.
#   GRAFANA_COLLECTOR_URL    Collector HTTP address that Grafana can reach (required).
#   GRAFANA_COLLECTOR_TOKEN  Cost-reader token of the analytics API (required). Grafana stores it encrypted.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
if [ -z "${GRAFANA_PASSWORD:-}" ] && [ -f "$root/.envrc" ]; then
  # Read only the GRAFANA_* variables of .envrc in a subshell; %q keeps special characters of the values.
  eval "$(
    cd "$root"
    # shellcheck disable=SC1091
    source .envrc >/dev/null 2>&1 || true
    for v in GRAFANA_URL GRAFANA_USER GRAFANA_PASSWORD GRAFANA_COLLECTOR_URL GRAFANA_COLLECTOR_TOKEN; do
      if [ -n "${!v:-}" ]; then printf 'export %s=%q\n' "$v" "${!v}"; fi
    done
  )"
fi

: "${GRAFANA_URL:?set GRAFANA_URL, for example https://grafana.example.com}"
GRAFANA_URL=${GRAFANA_URL%/}
GRAFANA_USER=${GRAFANA_USER:-admin}
: "${GRAFANA_PASSWORD:?set GRAFANA_PASSWORD (for example in .envrc)}"
: "${GRAFANA_COLLECTOR_URL:?set GRAFANA_COLLECTOR_URL (for example in .envrc)}"
: "${GRAFANA_COLLECTOR_TOKEN:?set GRAFANA_COLLECTOR_TOKEN (for example in .envrc)}"

DS_UID=eks-cost-collector-infinity
DS_NAME="EKS Cost Collector"
FOLDER_UID=cost-collector
FOLDER_TITLE="Cost Collector"
PLUGIN=yesoreyeram-infinity-datasource

body=$(mktemp)
trap 'rm -f "$body"' EXIT

# api METHOD PATH [DATA] calls the Grafana API. It writes the response to $body and prints the HTTP code.
api() {
  local args=(-s -o "$body" -w '%{http_code}' -u "$GRAFANA_USER:$GRAFANA_PASSWORD" -X "$1")
  if [ $# -ge 3 ]; then args+=(-H 'Content-Type: application/json' --data-binary "$3"); fi
  curl "${args[@]}" "$GRAFANA_URL$2"
}

# fail MESSAGE prints the message and the last response body, then stops the script.
fail() {
  echo "error: $1" >&2
  if [ -s "$body" ]; then cat "$body" >&2; echo >&2; fi
  exit 1
}

# 1. The login must work, and the Infinity plugin must be installed.
case $(api GET "/api/plugins/$PLUGIN/settings") in
  200) ;;
  401) fail "Grafana rejected the login of user $GRAFANA_USER (HTTP 401). Check GRAFANA_USER and GRAFANA_PASSWORD." ;;
  403) fail "user $GRAFANA_USER has no admin rights (HTTP 403)." ;;
  404) fail "the plugin $PLUGIN is not installed in $GRAFANA_URL. Add it to the Grafana plugins list (GitOps)." ;;
  *)   fail "plugin check failed at $GRAFANA_URL" ;;
esac

# 2. Create or update the data source. The token goes only into secureJsonData.
ds=$(python3 - "$GRAFANA_COLLECTOR_URL" "$DS_UID" "$DS_NAME" "$PLUGIN" <<'PY'
import json, os, sys
url, uid, name, plugin = sys.argv[1:]
print(json.dumps({
    "name": name, "uid": uid, "type": plugin, "access": "proxy", "url": url,
    "jsonData": {"auth_method": "none", "allowedHosts": [url], "httpHeaderName1": "Authorization"},
    "secureJsonData": {"httpHeaderValue1": "Bearer " + os.environ["GRAFANA_COLLECTOR_TOKEN"].strip()},
}))
PY
)
if [ "$(api GET "/api/datasources/uid/$DS_UID")" = 200 ]; then
  code=$(api PUT "/api/datasources/uid/$DS_UID" "$ds"); [ "$code" = 200 ] || fail "update data source $DS_UID (HTTP $code)"
  echo "data source updated: $DS_NAME ($DS_UID)"
else
  code=$(api POST /api/datasources "$ds"); [ "$code" = 200 ] || fail "create data source $DS_UID (HTTP $code)"
  echo "data source created: $DS_NAME ($DS_UID)"
fi
code=$(api GET "/api/datasources/uid/$DS_UID/health")
[ "$code" = 200 ] || fail "data source health check (HTTP $code)"
echo "data source health: $(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("message"))' "$body")"

# 3. Create the folder when it is missing.
if [ "$(api GET "/api/folders/$FOLDER_UID")" != 200 ]; then
  code=$(api POST /api/folders "{\"uid\":\"$FOLDER_UID\",\"title\":\"$FOLDER_TITLE\"}")
  [ "$code" = 200 ] || fail "create folder $FOLDER_UID (HTTP $code)"
  echo "folder created: $FOLDER_TITLE ($FOLDER_UID)"
fi

# 4. Import each dashboard with overwrite. The fixed uid makes the import replace the old version.
shopt -s nullglob
files=("$here"/dashboards/*.json)
[ ${#files[@]} -gt 0 ] || fail "no dashboards in $here/dashboards"
for f in "${files[@]}"; do
  import=$(python3 - "$f" "$DS_UID" "$PLUGIN" "$FOLDER_UID" <<'PY'
import json, sys
path, ds_uid, plugin, folder = sys.argv[1:]
d = json.load(open(path))
d.pop("id", None)
d.pop("version", None)
print(json.dumps({"dashboard": d, "overwrite": True, "folderUid": folder, "inputs": [
    {"name": "DS_INFINITY", "type": "datasource", "pluginId": plugin, "value": ds_uid}]}))
PY
)
  code=$(api POST /api/dashboards/import "$import"); [ "$code" = 200 ] || fail "import $(basename "$f") (HTTP $code)"
  echo "dashboard imported: $GRAFANA_URL$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["importedUrl"])' "$body")"
done
