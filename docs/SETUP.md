# Setup & Operations Guide (P0 -> P6)

## P0 — Infrastructure Provisioning

### 1. Google Cloud Project + Desktop OAuth2 (`drive.file` scope)
Both Google Colab and your local Windows Go server share **one** Desktop OAuth2 client using the non-sensitive `https://www.googleapis.com/auth/drive.file` scope. Because of this:
- Google app verification is **not** required.
- Every file uploaded by Colab is automatically readable/streamable by your local Go server.
- No files are ever shared publicly.

Steps:
1. Open [Google Cloud Console](https://console.cloud.google.com/) and create a project (e.g. `media-vault-private`).
2. Enable **Google Drive API** under *APIs & Services -> Library*.
3. Configure **OAuth consent screen**:
   - User Type: **External**.
   - Scopes: add `https://www.googleapis.com/auth/drive.file`.
   - **CRITICAL**: Under *Publishing status*, click **Publish App** (*In production*) so refresh tokens do **not** expire every 7 days! (Unverified `drive.file` apps work cleanly in production for your own account; click *Advanced -> Continue* once during initial login.)
4. Under *APIs & Services -> Credentials*, click **Create Credentials -> OAuth client ID -> Desktop app**.
5. Copy `Client ID` and `Client Secret` into `.env`:
   ```env
   GOOGLE_CLIENT_ID=...apps.googleusercontent.com
   GOOGLE_CLIENT_SECRET=...
   ```
6. Run the one-time OAuth login on your Windows machine:
   ```powershell
   .\vault-server.exe auth -export-colab colab_token.json
   ```
   - This saves the refresh token encrypted in **Windows Credential Manager** (`MediaVault/GoogleDriveOAuth`).
   - Copy the contents of `colab_token.json` into a Google Colab Secret named `GOOGLE_TOKEN_JSON`, then delete `colab_token.json` from local disk.

### 2. Neon Postgres + `pgvector` (Free Tier, Singapore — no credit card required)
1. Create a free account at [neon.tech](https://neon.tech) and create a project in **AWS Asia Pacific (Singapore)** (`ap-southeast-1`) for low latency (~40 ms from Vietnam).
2. In the Neon dashboard **Connection Details**, **uncheck "Connection pooling"** to copy the **Direct** connection string (`postgresql://user:pass@ep-xxxx.ap-southeast-1.aws.neon.tech/neondb?sslmode=require`).
3. Paste `DATABASE_URL` into your local `.env` AND into `/MyDrive/MediaVaultConfig/.env` on Google Drive for Colab.
4. Apply the schema migration from Windows:
   ```powershell
   .\vault-server.exe migrate -dir db/migrations
   ```
   This enables `vector` (`pgvector`), `pg_trgm`, `pgcrypto`, creates all tables, HNSW `halfvec` indexes, GIN `tsvector` indexes, and triggers.
5. **Automatic Scale-to-Zero on Neon Free:** When `DATABASE_URL` points to `*.neon.tech`, `vault-server.exe` automatically disables background `LISTEN/NOTIFY` and 60s polling (`DISABLE_PG_LISTEN=auto`, `CACHE_POLL_SEC=0`, `MinConns=0`) so Neon sleeps after 5 minutes of inactivity and stays comfortably within the 100 CU-hours/month free tier. After ingesting new collections on Colab, click the **Sync** button in the top bar to reload the RAM cache.
6. *(Optional future upgrade)* When your metadata + vectors exceed 512 MB, run `vault-server.exe backup` (or `pg_dump`) and restore straight into Heroku Postgres Essential-1, Azure Postgres, DigitalOcean Managed Postgres, or Neon Launch — zero code changes required.

### 3. Cloudflare R2 (Private Bucket)
1. Create a private R2 bucket (e.g. `media-vault-previews`) — do **not** attach a public domain or public access policy.
2. Create an R2 API Token with **Object Read & Write** scoped strictly to that bucket.
3. **CRITICAL (for sprite-sheet scrubbing)**: In your R2 bucket -> *Settings -> CORS Policy*, allow `GET`/`HEAD` from `http://127.0.0.1:8787` and `http://localhost:8787` so the browser can `fetch()` presigned `sprite.vtt` files:
   ```json
   [
     {
       "AllowedOrigins": ["http://127.0.0.1:8787", "http://localhost:8787"],
       "AllowedMethods": ["GET", "HEAD"],
       "AllowedHeaders": ["*"],
       "MaxAgeSeconds": 3600
     }
   ]
   ```
4. Add `R2_ACCOUNT_ID`, `R2_BUCKET`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY` to both `.env` and Google Colab Secrets.

### 4. Hugging Face Inference API (`bge-m3`)
1. Create a free read token at [huggingface.co/settings/tokens](https://huggingface.co/settings/tokens) and set `HF_API_TOKEN` in `.env`.
2. **Offline / rate-limit fallback**: If Hugging Face rate-limits query embeddings, you can point `HF_EMBED_URL` to a local ONNX `bge-m3` int8 HTTP microservice (e.g. `http://127.0.0.1:8088/embed` returning `{"embedding":[...]}`). If neither is configured, `/api/search` automatically falls back to PostgreSQL `tsvector` full-text search without breaking.

---

## P1 / P2 / P4 — Running the Google Colab Pipeline

1. Upload or push this repository to your private GitHub repository.
2. Open `colab/MediaVault_Colab_Pipeline.ipynb` in Google Colab (select a GPU runtime such as T4/L4 for P4 AI analysis).
3. Add the required secrets in Colab's left **Secrets** panel:
   - `DATABASE_URL`
   - `GOOGLE_TOKEN_JSON`
   - `R2_ACCOUNT_ID`, `R2_BUCKET`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`
   - `PIXELDRAIN_API_KEY` (optional, enables your Pixeldrain API credit)
4. Paste your collection links & passwords in **Cell 3** (YAML format) and run **Cell 4**:
   - **P1 verification run**: set `GENERATE_PREVIEWS = False` and `RUN_AI_ANALYSIS = False` to verify archive upload (`/Archives/<Collection>/`), folder structure (`/Library/<Collection>/<path>`), and original dates first.
   - **P2 run**: set `GENERATE_PREVIEWS = True`, `RUN_AI_ANALYSIS = False`.
   - **Full P4 run**: set both to `True` and choose `CAPTION_MODEL = 'qwen2.5-vl'` (faster AWQ) or `'joycaption'` (4-bit NF4).
5. Because every step writes deterministic job checkpoints to the Postgres `jobs` table, if Colab disconnects after 6 hours you simply re-run Cell 4 and it skips already-committed files.

### Disk Budget Notes (>150 GB Archives)
- Colab provides ~230 GB of ephemeral disk.
- Archives <= 150 GB (`COLAB_STAGING_THRESHOLD_GB=150`) stay on local Colab disk and extract **one file at a time** (non-solid) or **one solid block at a time** (solid 7z/RAR), deleting each extracted file immediately after uploading to Drive/R2 and committing to Postgres.
- Archives > 150 GB automatically switch extraction temp storage to `/content/drive/MyDrive/_staging` (mount Drive first if handling >150 GB archives).

---

## P3 / P5 — Running the Local Windows Server

### Interactive run
```powershell
.\vault-server.exe serve
# Open http://127.0.0.1:8787
```

### Demo Mode (try the web UI immediately before P0 credentials)
```powershell
.\vault-server.exe serve -demo
# Open http://127.0.0.1:8787
```

### Install as a Native Windows Service (auto-starts in background)
Run PowerShell **as Administrator**. Because Windows Credential Manager is per-user, pass `-user` and `-password` for your Windows account (otherwise `LocalSystem` cannot read your stored OAuth token unless `GOOGLE_TOKEN_FILE` is set in `.env`):
```powershell
.\vault-server.exe service install -env C:\path\to\media-vault\.env -user .\$env:USERNAME -password "<YourWindowsPassword>"
Start-Service MediaVaultLocal
```
To remove:
```powershell
.\vault-server.exe service uninstall
```

---

## P6 — Automated Postgres Backups & Drive Quota Monitoring

### Manual or Windows Task Scheduler Backup
Requires `pg_dump` on `PATH` (from PostgreSQL client tools):
```powershell
.\vault-server.exe backup -env .env
```
This runs `pg_dump` in memory (no local SQL file left on disk), gzips it, uploads `mediavault_YYYYMMDD_HHMMSS.sql.gz` to Google Drive `/Backups/`, and prints a warning if Google Drive storage reaches >= 85%.

You can also run **Cell 6** inside `MediaVault_Colab_Pipeline.ipynb` to perform the exact same backup & quota check directly from Colab.
