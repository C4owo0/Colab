# Media Vault — Private Personal Media Library (Colab -> Drive -> Localhost Web)

A private, single-user 4K media vault designed around zero local media storage:
- **Originals & Archives (private)**: Google Drive (`/Archives/<Collection>/` and `/Library/<Collection>/<original path>`), streamed directly with HTTP `Range` (`206 Partial Content`) proxying — zero local disk cache.
- **Thumbnails, Hover Clips & Sprites (private)**: Cloudflare R2 accessed via short-lived SigV4 presigned URLs.
- **Metadata, Tags & Vector Search**: Heroku Postgres + `pgvector` (`halfvec(1024)` for `bge-m3` EN/VI semantic search, `halfvec(1152)` for `SigLIP-so400m` visual similarity).
- **Local Runtime**: Single-binary Go backend (`vault-server.exe`, native Windows Service, Windows Credential Manager, in-memory RAM metadata & facet cache synced via `LISTEN/NOTIFY`) embedding a static SvelteKit 5 web UI.
- **Ingestion & GPU AI Pipeline**: Idempotent Python package + ready-to-run Google Colab notebook (`PySceneDetect`, `WD EVA02-large v3`, `Qwen2.5-VL-7B-AWQ` / `JoyCaption 4-bit`, `bge-m3`, `SigLIP`).

## Repository Layout

| Path | Purpose |
|---|---|
| `db/migrations/001_init.sql` | PostgreSQL + `pgvector` schema, HNSW/GIN indexes, `LISTEN/NOTIFY` triggers |
| `backend/` | Go backend (`vault-server.exe`), Drive Range proxy, R2 SigV4 presigner, RAM facet cache, Windows Credential Manager & Windows Service |
| `web/` | SvelteKit 2 + Svelte 5 + TypeScript SPA (virtualized grid, video hover + sprite scrub, player with scene sync, tag approval/merge/alias, playlists, groups, history) |
| `colab/` | Python ingestion & AI pipeline (`media_vault_pipeline`) + `MediaVault_Colab_Pipeline.ipynb` |
| `scripts/build.ps1` | Builds SvelteKit static bundle into Go `//go:embed` and compiles `vault-server.exe` |
| `docs/SETUP.md` | Full P0–P6 infrastructure, OAuth, Colab, Windows Service & backup guide |

## Quick Start

### 1. Build single binary (Go + embedded SvelteKit UI)
```powershell
.\scripts\build.ps1
```

### 2. Try immediately in Demo Mode (no external accounts needed)
```powershell
.\vault-server.exe serve -demo
```
Open `http://127.0.0.1:8787` in Chrome/Edge.

### 3. Production Setup
Follow [docs/SETUP.md](docs/SETUP.md) for P0 credentials, DB migration (`vault-server.exe migrate`), Google OAuth (`vault-server.exe auth -export-colab token.json`), Colab ingestion, and Windows Service installation.
