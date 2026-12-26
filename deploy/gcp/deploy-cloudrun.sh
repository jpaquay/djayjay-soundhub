#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# DJayJay SoundHub Cloud Run Deploy Script
# - Explicit --project / --region / --account flags (never mutates global gcloud config).
# - Supports --dry-run to preview all commands safely.
# ==============================================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

RUN_PROJECT="${RUN_PROJECT:-}"
CICD_PROJECT="${CICD_PROJECT:-${RUN_PROJECT}}"
REGION="${REGION:-europe-west1}"
SERVICE_NAME="${SERVICE_NAME:-djay-public}"
GAR_REPO="${GAR_REPO:-netdev-docker}"
SERVICE_ACCOUNT="${SERVICE_ACCOUNT:-}"
PUBLIC_BASE_URL="${PUBLIC_BASE_URL:-}"
ADMIN_EMAILS="${ADMIN_EMAILS:-}"
ALLOWED_EMAILS="${ALLOWED_EMAILS:-}"
ALLOWED_DOMAINS="${ALLOWED_DOMAINS:-}"
GCS_BUCKET="${GCS_BUCKET:-}"
AUTH_MODE="${AUTH_MODE:-iap-oauth}"
ALLOW_PUBLIC_DEMO="${ALLOW_PUBLIC_DEMO:-true}"
IAP_AUDIENCE="${IAP_AUDIENCE:-}"
PROFILE_BACKEND="${PROFILE_BACKEND:-firestore}"
FIRESTORE_PROJECT_ID="${FIRESTORE_PROJECT_ID:-${RUN_PROJECT}}"
FIRESTORE_DATABASE_ID="${FIRESTORE_DATABASE_ID:-(default)}"
FIRESTORE_COLLECTION="${FIRESTORE_COLLECTION:-djayjay_users}"
CONCURRENCY="${CONCURRENCY:-80}"
MAX_INSTANCES="${MAX_INSTANCES:-2}"
PORT="${PORT:-8888}"

SESSION_SECRET_NAME="${SESSION_SECRET_NAME:-djay-session-secret}"
OAUTH_CLIENT_ID_SECRET_NAME="${OAUTH_CLIENT_ID_SECRET_NAME:-djay-google-oauth-client-id}"
OAUTH_CLIENT_SECRET_NAME="${OAUTH_CLIENT_SECRET_NAME:-djay-google-oauth-client-secret}"

TAG="${TAG:-$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || date +%Y%m%d%H%M)}"

DRY_RUN=false
SKIP_BUILD=false
SKIP_APIS=false
MAP_DOMAIN=false
ACCOUNT=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) DRY_RUN=true ;;
    --skip-build) SKIP_BUILD=true ;;
    --skip-apis) SKIP_APIS=true ;;
    --map-domain) MAP_DOMAIN=true ;;
    --account=*) ACCOUNT="${1#--account=}" ;;
    --account)
      shift
      if [[ $# -eq 0 ]]; then
        echo "ERROR: --account requires an email value." >&2
        exit 1
      fi
      ACCOUNT="$1"
      ;;
    -h|--help)
      cat <<EOF
Usage: RUN_PROJECT=<gcp-project-id> $0 [options]

Options:
  --dry-run            Print commands without executing them
  --skip-build         Skip Cloud Build image build & push
  --skip-apis          Skip enabling GCP APIs
  --map-domain         Create Cloud Run domain mapping from PUBLIC_BASE_URL host
  --account=<email>    Explicit gcloud account (does not mutate gcloud config)

Environment variables:
  RUN_PROJECT                  Target GCP project ID for Cloud Run (required)
  CICD_PROJECT                 GCP project hosting Cloud Build & Artifact Registry (default: RUN_PROJECT)
  REGION                       GCP region (default: europe-west1)
  SERVICE_NAME                 Cloud Run service name (default: djay-public)
  GAR_REPO                     Artifact Registry Docker repository (default: netdev-docker)
  SERVICE_ACCOUNT              Runtime service account email
  PUBLIC_BASE_URL              Public HTTPS URL (e.g. https://djay.example.com)
  ADMIN_EMAILS                 Comma-separated admin email allowlist
  ALLOWED_EMAILS               Optional comma-separated allowed user email list
  ALLOWED_DOMAINS              Optional comma-separated allowed Google domain list
  GCS_BUCKET                   Optional GCS media bucket name
  AUTH_MODE                    DJAYJAY_AUTH_MODE (default: iap-oauth)
  ALLOW_PUBLIC_DEMO            DJAYJAY_ALLOW_PUBLIC_DEMO (default: true)
  IAP_AUDIENCE                 Optional Cloud IAP JWT audience (/projects/<num>/locations/<region>/services/<svc>)
  PROFILE_BACKEND              DJAYJAY_PROFILE_BACKEND (sqlite|firestore, default: firestore)
  FIRESTORE_PROJECT_ID         DJAYJAY_FIRESTORE_PROJECT (default: RUN_PROJECT)
  FIRESTORE_DATABASE_ID        DJAYJAY_FIRESTORE_DATABASE (default: (default))
  FIRESTORE_COLLECTION         DJAYJAY_FIRESTORE_COLLECTION (default: djayjay_users)
  CONCURRENCY                  Max concurrent requests per container (default: 80)
  MAX_INSTANCES                Cloud Run max instances (default: 2)
  SESSION_SECRET_NAME          Secret Manager name for DJAYJAY_SESSION_SECRET (default: djay-session-secret)
  OAUTH_CLIENT_ID_SECRET_NAME  Secret Manager name for DJAYJAY_GOOGLE_CLIENT_ID (default: djay-google-oauth-client-id)
  OAUTH_CLIENT_SECRET_NAME     Secret Manager name for DJAYJAY_GOOGLE_CLIENT_SECRET (default: djay-google-oauth-client-secret)
  TAG                          Image tag (default: git short SHA)
EOF
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 1
      ;;
  esac
  shift
done

if [[ -z "${RUN_PROJECT}" ]]; then
  echo "ERROR: RUN_PROJECT is required (e.g. RUN_PROJECT=my-gcp-project $0 --dry-run)." >&2
  exit 1
fi

if ! [[ "${CONCURRENCY}" =~ ^[1-9][0-9]*$ ]]; then
  echo "ERROR: CONCURRENCY must be a positive integer (got ${CONCURRENCY})." >&2
  exit 1
fi

if ! [[ "${MAX_INSTANCES}" =~ ^[1-9][0-9]*$ ]]; then
  echo "ERROR: MAX_INSTANCES must be a positive integer (got ${MAX_INSTANCES})." >&2
  exit 1
fi

CICD_PROJECT="${CICD_PROJECT:-${RUN_PROJECT}}"
IMAGE_URI="${REGION}-docker.pkg.dev/${CICD_PROJECT}/${GAR_REPO}/${SERVICE_NAME}:${TAG}"

GCLOUD_BASE=(gcloud)
if [[ -n "${ACCOUNT}" ]]; then
  GCLOUD_BASE+=(--account="${ACCOUNT}")
fi

run_cmd() {
  if [[ "${DRY_RUN}" == "true" ]]; then
    printf '[dry-run]'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

echo "==> Target: project=${RUN_PROJECT} cicd=${CICD_PROJECT} region=${REGION} service=${SERVICE_NAME} image=${IMAGE_URI}"

if [[ "${DRY_RUN}" == "false" && -z "${ACCOUNT}" ]]; then
  ACTIVE_ACCOUNT="$(gcloud auth list --filter=status:ACTIVE --format='value(account)' | head -n1 || true)"
  if [[ -z "${ACTIVE_ACCOUNT}" ]]; then
    echo "ERROR: No active gcloud account. Run 'gcloud auth login' or pass --account=<email>." >&2
    exit 1
  fi
  echo "==> Authenticated as: ${ACTIVE_ACCOUNT}"
fi

if [[ "${SKIP_APIS}" == "false" ]]; then
  echo "==> Ensuring required runtime APIs on ${RUN_PROJECT}"
  RUNTIME_APIS=(run.googleapis.com secretmanager.googleapis.com)
  if [[ "${PROFILE_BACKEND}" == "firestore" ]]; then
    RUNTIME_APIS+=(firestore.googleapis.com)
  fi
  run_cmd "${GCLOUD_BASE[@]}" services enable \
    "${RUNTIME_APIS[@]}" \
    --project="${RUN_PROJECT}"

  if [[ "${SKIP_BUILD}" == "false" ]]; then
    echo "==> Ensuring required build APIs on ${CICD_PROJECT}"
    run_cmd "${GCLOUD_BASE[@]}" services enable \
      cloudbuild.googleapis.com \
      artifactregistry.googleapis.com \
      --project="${CICD_PROJECT}"
  fi
fi

if [[ "${SKIP_BUILD}" == "false" ]]; then
  echo "==> Building and pushing image via Cloud Build (${CICD_PROJECT})"
  run_cmd "${GCLOUD_BASE[@]}" builds submit "${REPO_ROOT}" \
    --project="${CICD_PROJECT}" \
    --region="${REGION}" \
    --default-buckets-behavior=regional-user-owned-bucket \
    --config="${SCRIPT_DIR}/cloudbuild.yaml" \
    --substitutions="_TAG=${TAG},_REGION=${REGION},_GAR_REPO=${GAR_REPO},_IMAGE_NAME=${SERVICE_NAME}"
fi

check_secret() {
  local secret_name="$1"
  if [[ -z "${secret_name}" ]]; then
    return 1
  fi
  if [[ "${DRY_RUN}" == "true" ]]; then
    return 0
  fi
  "${GCLOUD_BASE[@]}" secrets describe "${secret_name}" --project="${RUN_PROJECT}" >/dev/null 2>&1
}

bind_secret_accessor() {
  local secret_name="$1"
  if [[ -z "${SERVICE_ACCOUNT}" ]]; then
    return 0
  fi
  run_cmd "${GCLOUD_BASE[@]}" secrets add-iam-policy-binding "${secret_name}" \
    --project="${RUN_PROJECT}" \
    --member="serviceAccount:${SERVICE_ACCOUNT}" \
    --role="roles/secretmanager.secretAccessor" \
    --quiet
}

SECRETS_ARG=""
if check_secret "${SESSION_SECRET_NAME}"; then
  bind_secret_accessor "${SESSION_SECRET_NAME}"
  SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}DJAYJAY_SESSION_SECRET=${SESSION_SECRET_NAME}:latest"
else
  echo "WARN: Secret '${SESSION_SECRET_NAME}' not found in ${RUN_PROJECT} (ephemeral signing key will be used per instance)."
fi

if check_secret "${OAUTH_CLIENT_ID_SECRET_NAME}" && check_secret "${OAUTH_CLIENT_SECRET_NAME}"; then
  bind_secret_accessor "${OAUTH_CLIENT_ID_SECRET_NAME}"
  bind_secret_accessor "${OAUTH_CLIENT_SECRET_NAME}"
  SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}DJAYJAY_GOOGLE_CLIENT_ID=${OAUTH_CLIENT_ID_SECRET_NAME}:latest,DJAYJAY_GOOGLE_CLIENT_SECRET=${OAUTH_CLIENT_SECRET_NAME}:latest"
else
  echo "WARN: Google OAuth secrets ('${OAUTH_CLIENT_ID_SECRET_NAME}', '${OAUTH_CLIENT_SECRET_NAME}') not found in ${RUN_PROJECT}."
fi

if [[ "${PROFILE_BACKEND}" == "firestore" && -n "${SERVICE_ACCOUNT}" ]]; then
  echo "==> Ensuring roles/datastore.user on ${RUN_PROJECT} for ${SERVICE_ACCOUNT}"
  run_cmd "${GCLOUD_BASE[@]}" projects add-iam-policy-binding "${RUN_PROJECT}" \
    --member="serviceAccount:${SERVICE_ACCOUNT}" \
    --role="roles/datastore.user" \
    --condition=None \
    --quiet >/dev/null
fi

ENV_ITEMS=(
  "DJAYJAY_ENV=prod"
  "DJAYJAY_MODE=cloud"
  "DJAYJAY_STREAM_PORT=0"
  "DJAYJAY_AUTH_MODE=${AUTH_MODE}"
  "DJAYJAY_ALLOW_PUBLIC_DEMO=${ALLOW_PUBLIC_DEMO}"
  "DJAYJAY_PROFILE_BACKEND=${PROFILE_BACKEND}"
  "DJAYJAY_FIRESTORE_PROJECT=${FIRESTORE_PROJECT_ID:-${RUN_PROJECT}}"
  "DJAYJAY_FIRESTORE_DATABASE=${FIRESTORE_DATABASE_ID}"
  "DJAYJAY_FIRESTORE_COLLECTION=${FIRESTORE_COLLECTION}"
  "DJAYJAY_DATA_DIR=/tmp/djayjay-data"
  "DJAYJAY_CACHE_DIR=/tmp/djayjay-cache"
  "DJAYJAY_GCP_PROJECT=${RUN_PROJECT}"
  "DJAYJAY_GCP_REGION=${REGION}"
)
if [[ -n "${IAP_AUDIENCE}" ]]; then
  ENV_ITEMS+=("DJAYJAY_IAP_AUDIENCE=${IAP_AUDIENCE}")
fi
if [[ -n "${PUBLIC_BASE_URL}" ]]; then
  ENV_ITEMS+=("DJAYJAY_PUBLIC_BASE_URL=${PUBLIC_BASE_URL}")
fi
if [[ -n "${ADMIN_EMAILS}" ]]; then
  ENV_ITEMS+=("DJAYJAY_ADMIN_EMAILS=${ADMIN_EMAILS}")
fi
if [[ -n "${ALLOWED_EMAILS}" ]]; then
  ENV_ITEMS+=("DJAYJAY_ALLOWED_EMAILS=${ALLOWED_EMAILS}")
fi
if [[ -n "${ALLOWED_DOMAINS}" ]]; then
  ENV_ITEMS+=("DJAYJAY_ALLOWED_DOMAINS=${ALLOWED_DOMAINS}")
fi
if [[ -n "${GCS_BUCKET}" ]]; then
  ENV_ITEMS+=("DJAYJAY_MEDIA_SOURCE=gcs" "DJAYJAY_GCS_BUCKET=${GCS_BUCKET}")
fi

# Use '|' delimiter so comma-separated email/domain lists are preserved intact.
ENV_VARS=""
for item in "${ENV_ITEMS[@]}"; do
  if [[ "${item}" == *"|"* ]]; then
    echo "ERROR: Environment entry contains unsupported '|' delimiter: ${item%%=*}" >&2
    exit 1
  fi
  ENV_VARS="${ENV_VARS:+${ENV_VARS}|}${item}"
done

DEPLOY_ARGS=(
  "${GCLOUD_BASE[@]}" run deploy "${SERVICE_NAME}"
  --project="${RUN_PROJECT}"
  --region="${REGION}"
  --image="${IMAGE_URI}"
  --port="${PORT}"
  --execution-environment=gen2
  --min-instances=0
  --max-instances="${MAX_INSTANCES}"
  --concurrency="${CONCURRENCY}"
  --timeout=300
  --cpu=1
  --memory=512Mi
  --cpu-boost
  --allow-unauthenticated
  --set-env-vars="^|^${ENV_VARS}"
)

if [[ -n "${SERVICE_ACCOUNT}" ]]; then
  DEPLOY_ARGS+=(--service-account="${SERVICE_ACCOUNT}")
fi
if [[ -n "${SECRETS_ARG}" ]]; then
  DEPLOY_ARGS+=(--set-secrets="${SECRETS_ARG}")
fi

echo "==> Deploying ${SERVICE_NAME} to Cloud Run (${RUN_PROJECT}/${REGION})"
run_cmd "${DEPLOY_ARGS[@]}"

if [[ "${MAP_DOMAIN}" == "true" ]]; then
  if [[ -z "${PUBLIC_BASE_URL}" ]]; then
    echo "ERROR: --map-domain requires PUBLIC_BASE_URL (e.g. https://djay.example.com)." >&2
    exit 1
  fi
  DOMAIN_HOST="${PUBLIC_BASE_URL#https://}"
  DOMAIN_HOST="${DOMAIN_HOST#http://}"
  DOMAIN_HOST="${DOMAIN_HOST%%/*}"
  echo "==> Mapping custom domain ${DOMAIN_HOST} to ${SERVICE_NAME}"
  run_cmd "${GCLOUD_BASE[@]}" beta run domain-mappings create \
    --project="${RUN_PROJECT}" \
    --region="${REGION}" \
    --service="${SERVICE_NAME}" \
    --domain="${DOMAIN_HOST}"
fi

if [[ "${DRY_RUN}" == "false" ]]; then
  SERVICE_URL="$("${GCLOUD_BASE[@]}" run services describe "${SERVICE_NAME}" --project="${RUN_PROJECT}" --region="${REGION}" --format='value(status.url)')"
  AUDIT_URL="${PUBLIC_BASE_URL:-${SERVICE_URL}}"
  echo "==> Deployed URL: ${SERVICE_URL}"
  echo "==> Verify live security & health:"
  echo "    node scripts/audit_live_site.mjs --base-url \"${AUDIT_URL}\""
fi
