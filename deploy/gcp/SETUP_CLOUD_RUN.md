# Deploying DJayJay SoundHub on Google Cloud Run

DJayJay SoundHub compiles to a static single-binary Go server (`CGO_ENABLED=0`, `--target=cloud` scratch image ~30 MB) designed for Google Cloud Run Gen2 with scale-to-zero (`minScale: 0`, `maxScale: 2`).

## 1. Google OAuth 2.0 Web Client Setup

In Google Cloud Console -> **APIs & Services -> Credentials -> Create Credentials -> OAuth client ID** (`Web application`):

- **Name:** `DJayJay SoundHub`
- **Authorized JavaScript origins:**
  - `https://djay.netdev.be` (replace with your custom domain if self-hosting)
- **Authorized redirect URIs:**
  - `https://djay.netdev.be/auth/callback`
- **OAuth Consent Screen scopes:** `openid`, `email`, `profile`

## 2. Secret Manager Setup

Store runtime credentials in Secret Manager on your runtime GCP project (`YOUR_GCP_PROJECT_ID`):

```bash
# 1. Persistent AES-256-GCM / HMAC session secret (survives container scale-to-zero)
openssl rand -hex 32 | tr -d '\n' | gcloud secrets create djay-session-secret \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-

# 2. Google OAuth 2.0 Web Client credentials
printf '%s' 'YOUR_GOOGLE_OAUTH_CLIENT_ID' | gcloud secrets create djay-google-oauth-client-id \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-

printf '%s' 'YOUR_GOOGLE_OAUTH_CLIENT_SECRET' | gcloud secrets create djay-google-oauth-client-secret \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-
```

`deploy-cloudrun.sh` automatically binds per-secret `roles/secretmanager.secretAccessor` for the Cloud Run runtime `SERVICE_ACCOUNT`.

## 3. Build & Deploy

Ensure an Artifact Registry Docker repository (`GAR_REPO`) exists in `CICD_PROJECT` (`RUN_PROJECT` by default), then preview and deploy:

```bash
# Preview commands safely
RUN_PROJECT=YOUR_GCP_PROJECT_ID \
CICD_PROJECT=YOUR_CICD_PROJECT_ID \
GAR_REPO=netdev-docker \
SERVICE_NAME=djay-public \
SERVICE_ACCOUNT=sa-djay-public@YOUR_GCP_PROJECT_ID.iam.gserviceaccount.com \
PUBLIC_BASE_URL=https://djay.netdev.be \
ADMIN_EMAILS=admin@example.com \
bash deploy/gcp/deploy-cloudrun.sh --dry-run

# Build, deploy, and optionally create custom domain mapping
RUN_PROJECT=YOUR_GCP_PROJECT_ID \
CICD_PROJECT=YOUR_CICD_PROJECT_ID \
GAR_REPO=netdev-docker \
SERVICE_NAME=djay-public \
SERVICE_ACCOUNT=sa-djay-public@YOUR_GCP_PROJECT_ID.iam.gserviceaccount.com \
PUBLIC_BASE_URL=https://djay.netdev.be \
ADMIN_EMAILS=admin@example.com \
bash deploy/gcp/deploy-cloudrun.sh --map-domain
```

## 4. DNS CNAME & Live Verification

After `--map-domain`, create the CNAME record at your DNS provider for your subdomain:

| Record | Name | Target |
| :--- | :--- | :--- |
| `CNAME` | `djay` | `ghs.googlehosted.com.` |

Once TLS provisioning completes, run the zero-dependency live security smoke check:

```bash
node scripts/audit_live_site.mjs --base-url https://djay.netdev.be
```
