# V House

Software for V House, a UGC agency whose creators are **openly disclosed AI personas**. Each creator has its own niche (tech, apps, smart home, home goods). Brands send a brief with the claims they've approved. We write scripts, make short vertical videos with an AI video vendor, and deliver batches of ad versions for testing.

## Ground rules the code enforces

- **Disclosed, not disguised.** Creators are presented as AI. Scripts never use invented first-person testimonials ("I've used this for months").
- **Approved claims only.** A script may cite only claims on the brief's approved list. Every script is checked for unapproved claims, first-person experience phrases ("I've tried", "works for me") and length. Scripts that fail are kept for review but never get a video.
- **Spend caps.** Each brief has a dollar cap. A video that would go over the cap is skipped instead of being made.
- **Audit trail.** Approvals are append-only: the database refuses to edit or delete them.

## What's built

| Part | What it does |
|---|---|
| `ugc serve` | Local web tool. Manage creators and briefs, write scripts, queue videos, and see each brief's spend and activity. |
| Job runner | Background jobs (River on Postgres) for writing scripts and making videos. It has time limits, won't queue the same work twice, and marks stuck videos as failed. |
| Script writers | `template` (free, offline stand-in) or `claude` (Claude API). |
| Video vendors | `mock` and `mock2` (placeholder clips made with FFmpeg, free) and `infinitetalk` (open model on RunPod, with ElevenLabs voice and Cloudflare R2 storage). |
| `bakeoff` | Command-line tool that runs one brief through several vendors and compares cost and output. It has a dry run and a spend cap. |
| Research | [UGC usage and brand pain points](reports/UGC%20usage%20and%20brand%20pain%20points.md), with notes in `research_notes/`. |

## Requirements

- Go 1.27.5 or newer
- Docker (for local Postgres)
- FFmpeg on your `PATH` (the mock vendors and media steps use it)

## Quick start

```sh
# 1. Start Postgres (creates the ugc and ugc_test databases)
docker compose up -d

# 2. Point the app at it
export DATABASE_URL='postgres://ugc:ugc_local_dev@localhost:5432/ugc?sslmode=disable'

# 3. Create the tables
go run ./cmd/ugc migrate

# 4. Start the web tool, then open http://127.0.0.1:8080
go run ./cmd/ugc serve
```

On Windows PowerShell, set the variable with `$env:DATABASE_URL = '...'`.

The password in `docker-compose.yml` is for local development only. The web tool has no login, so it listens only on `127.0.0.1` and refuses requests addressed to any other host.

### `ugc serve` options

| Flag | Default | Meaning |
|---|---|---|
| `-addr` | `127.0.0.1:8080` | Address to listen on (must be a loopback address) |
| `-scripts` | `template` | Script writer: `template` or `claude` |
| `-model` | `claude-opus-5-6` | Claude model used with `-scripts claude` |
| `-vendors` | `mock,mock2,infinitetalk` | Vendors offered on the brief page |
| `-out` | `runs` | Folder for generated videos |
| `-workers` | `2` | Jobs to run at once |
| `-assets` | `assets` | Folder holding creators' face images. Only files in it can be sent to a vendor. |

Press Ctrl-C once to stop taking new work and let running jobs finish. Press it again to cancel them.

## Bake-off tool

```sh
# See what a run would make and cost, without calling any vendor
go run ./cmd/bakeoff -dry-run -vendors mock,mock2

# Run it, stopping before spend passes $5
go run ./cmd/bakeoff -vendors mock,infinitetalk -max-usd 5
```

It reads the brief from `briefs/example-smart-plug.json` and vendor choices (face image, voice, size) from `vendors.json`. `vendors.json` holds no keys. Run `go run ./cmd/bakeoff -h` for every option.

## API keys

Keys come from environment variables only. Never put them in a file in this repo. `.env` is gitignored.

| Variable | Needed for |
|---|---|
| `DATABASE_URL` | `ugc migrate` and `ugc serve` |
| `ANTHROPIC_API_KEY` | `-scripts claude` (or sign in with `ant auth login`) |
| `RUNPOD_API_KEY` | `infinitetalk` vendor |
| `ELEVENLABS_API_KEY` | `infinitetalk` vendor (voice), and `bakeoff -list elevenlabs` |
| `R2_ACCOUNT_ID`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY` | `infinitetalk` vendor (uploads the face image and audio) |

## Tests

```sh
go test ./...
```

Database tests skip unless `TEST_DATABASE_URL` is set. With Docker Postgres running:

```sh
export TEST_DATABASE_URL='postgres://ugc:ugc_local_dev@localhost:5432/ugc_test?sslmode=disable'
go test ./...
```

Each test package uses its own schema in `ugc_test`, so the tests don't touch your working data.

## Layout

```
cmd/ugc/          web tool and migrations
cmd/bakeoff/      vendor comparison tool
internal/core/    briefs, claims and script compliance checks
internal/db/      connection and migrations (goose for app tables, River for jobs)
internal/store/   database queries, spend cap and state guards
internal/jobs/    background jobs
internal/web/     HTTP handlers, templates and CSS
internal/vendor/  video vendors (mock, InfiniteTalk)
internal/voice/   ElevenLabs text-to-speech
internal/storage/ Cloudflare R2 uploads
internal/media/   FFmpeg helpers
internal/scriptgen/ script writers (template, Claude)
briefs/           example brief
db/init/          creates the test database on first Docker start
```

## Not built yet

- Paid vendor adapters: HeyGen, Creatify, Runway
- Review queue and script editing in the web tool
- Client portal for approvals
- Importing ad results (hook rate, CPA) to learn which versions win
- A first live run with real vendor keys

## License

MIT. See [LICENSE](LICENSE).
