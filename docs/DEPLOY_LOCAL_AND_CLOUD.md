# Deploying DJayJay SoundHub (Local, Docker, Kubernetes & Cloud Run)

This guide covers running **DJayJay SoundHub** locally from source, in Docker / Compose, on Kubernetes, and on Google Cloud Run (`europe-west1`).

---

## 1. Local Binary (Zero Dependencies)

Build and launch on loopback (`127.0.0.1:8888`) with zero environment variables required:

```bash
make build
./dist/djayjay --mode=local --listen=127.0.0.1:8888 --music-dirs=./music --data-dir=./data
```

Open `http://127.0.0.1:8888`. Even with an empty `./music` folder, you can mix immediately using the built-in 6-track **Demo Synth** crate or open any local audio folder directly in the browser.

---

## 2. Docker & Docker Compose

### Multi-Target Images

- **`cloud` target (`FROM scratch`):** Minimal ~30 MB image for Cloud Run / GCS / browser-native playback (`USER 65532:65532`, no shell, no FFmpeg).
- **`full` target (`FROM alpine:3.21`):** Includes static `ffmpeg` for WMA/OGG/AIFF transcoding and live PCM-to-MP3 relay to LAN speakers (`USER 65532:65532`).

```bash
# Build images
make docker-cloud
make docker-full

# Or run turnkey local stack with ./music mounted read-only
mkdir -p music
docker compose up --build
```

---

## 3. Google Cloud Run (`europe-west1`, `cloud` Target)

Cloud Run runs in single-port mode (`DJAYJAY_STREAM_PORT=0`) with Google OAuth 2.0 authentication and optional GCS media storage.

> **Note:** Cloud Run's external frontend reserves `/healthz`. `deploy/cloudrun/service.yaml` configures `startupProbe` and `livenessProbe` against `/api/status` on port `8888`.

### 3.1 Provision Secret Manager Secrets

Replace `<PROJECT_ID>` with your GCP project ID:

```bash
openssl rand -hex 32 | tr -d '\n' | gcloud secrets create djayjay-session-secret \
  --project=<PROJECT_ID> --replication-policy=automatic --data-file=-

openssl rand -hex 32 | tr -d '\n' | gcloud secrets create djayjay-stream-token-secret \
  --project=<PROJECT_ID> --replication-policy=automatic --data-file=-

printf '%s' '<YOUR_GOOGLE_OAUTH_CLIENT_ID>' | gcloud secrets create djayjay-google-client-id \
  --project=<PROJECT_ID> --replication-policy=automatic --data-file=-

printf '%s' '<YOUR_GOOGLE_OAUTH_CLIENT_SECRET>' | gcloud secrets create djayjay-google-client-secret \
  --project=<PROJECT_ID> --replication-policy=automatic --data-file=-
```

### 3.2 Build & Deploy

```bash
gcloud builds submit \
  --project=<PROJECT_ID> \
  --tag europe-west1-docker.pkg.dev/<PROJECT_ID>/djayjay/soundhub:latest .

# Substitute <PROJECT_ID>, __IMAGE_URL__, and <GCS_BUCKET> in deploy/cloudrun/service.yaml, or deploy via gcloud:
gcloud run deploy djayjay-soundhub \
  --project=<PROJECT_ID> \
  --region=europe-west1 \
  --image=europe-west1-docker.pkg.dev/<PROJECT_ID>/djayjay/soundhub:latest \
  --execution-environment=gen2 \
  --min-instances=0 \
  --max-instances=1 \
  --concurrency=100 \
  --timeout=3600 \
  --cpu-boost \
  --no-cpu-throttling \
  --memory=512Mi \
  --session-affinity \
  --set-env-vars="DJAYJAY_ENV=prod,DJAYJAY_MODE=cloud,DJAYJAY_STREAM_PORT=0,DJAYJAY_AUTH_MODE=google-oauth,DJAYJAY_REQUIRE_AUTH=true,DJAYJAY_MEDIA_SOURCE=gcs,DJAYJAY_GCS_BUCKET=<GCS_BUCKET>,DJAYJAY_PUBLIC_BASE_URL=https://soundhub.example.com,DJAYJAY_GOOGLE_REDIRECT_URL=https://soundhub.example.com/auth/callback,DJAYJAY_ALLOWED_USERS=alice@example.com,DJAYJAY_GCP_PROJECT=<PROJECT_ID>,DJAYJAY_GCP_REGION=europe-west1" \
  --set-secrets="DJAYJAY_SESSION_SECRET=djayjay-session-secret:latest,DJAYJAY_STREAM_TOKEN_SECRET=djayjay-stream-token-secret:latest,DJAYJAY_GOOGLE_CLIENT_ID=djayjay-google-client-id:latest,DJAYJAY_GOOGLE_CLIENT_SECRET=djayjay-google-client-secret:latest"
```

For a **read-only public demo** deployment without Google OAuth login, set `DJAYJAY_AUTH_MODE=none` and `DJAYJAY_ALLOW_PUBLIC_DEMO=true` (all mutation endpoints remain blocked with HTTP `403`).

---

## 4. Kubernetes (`k8s/`)

Hardened manifests are located under `k8s/`:

- `namespace.yaml` (`pod-security.kubernetes.io/enforce: restricted`)
- `deployment.yaml` (`runAsNonRoot: true`, `runAsUser: 65532`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, `capabilities.drop: ["ALL"]`)
- `service.yaml`, `networkpolicy.yaml`, `ingress.yaml`

Apply after customizing the image tag, Ingress host, and `djayjay-secrets` Secret:

```bash
kubectl apply -f k8s/namespace.yaml
kubectl -n djayjay-soundhub create secret generic djayjay-secrets \
  --from-literal=session-secret="$(openssl rand -hex 32)" \
  --from-literal=google-client-id='<YOUR_CLIENT_ID>' \
  --from-literal=google-client-secret='<YOUR_CLIENT_SECRET>'
kubectl apply -f k8s/
```
