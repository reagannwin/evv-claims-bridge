# Setup on Windows, from zero

You need three things: **Go**, **Node**, and **Docker Desktop**. This walks
through installing each and getting the project running. Budget 30–40 minutes,
most of which is downloads.

Every command below runs in **PowerShell** (press `Win`, type `powershell`,
press Enter). Where a command needs administrator rights it says so — for those,
right-click PowerShell and choose "Run as administrator".

---

## Step 0 — the fastest path: winget

Windows 10 and 11 ship with `winget`. Check:

```powershell
winget --version
```

If that prints a version, install all three in one go (**run as
administrator**):

```powershell
winget install --id GoLang.Go -e
winget install --id OpenJS.NodeJS.LTS -e
winget install --id Docker.DockerDesktop -e
```

Then **close and reopen PowerShell** so the new tools are on your `PATH`, and
skip to [Step 4](#step-4--verify-the-toolchain).

If `winget` is not available, do steps 1–3 manually.

---

## Step 1 — Go

1. Go to <https://go.dev/dl/>
2. Download the Windows **MSI installer** for the latest 1.24.x or newer
   (`goX.Y.Z.windows-amd64.msi`).
3. Run it and accept the defaults. It installs to `C:\Program Files\Go` and adds
   itself to `PATH`.
4. Close and reopen PowerShell.

```powershell
go version
# go version go1.24.x windows/amd64
```

If `go` is not recognized, the `PATH` change has not reached your shell — close
every PowerShell window and open a new one. If it still fails, sign out of
Windows and back in.

---

## Step 2 — Node.js

1. Go to <https://nodejs.org/>
2. Download the **LTS** Windows Installer (`.msi`), version 20 or 22.
3. Run it with the defaults. Leave "Automatically install the necessary tools"
   **unchecked** — this project needs no native build tools.
4. Close and reopen PowerShell.

```powershell
node --version   # v22.x.x  (or v20.x.x)
npm --version    # 10.x.x
```

---

## Step 3 — Docker Desktop

Docker runs PostgreSQL and Redis for you. It is optional — the
[no-Docker path](#appendix--running-without-docker) works too — but it is far
less setup than installing a database by hand.

1. Go to <https://www.docker.com/products/docker-desktop/>
2. Download **Docker Desktop for Windows** (AMD64, unless you have an ARM
   machine).
3. Run the installer. Leave **"Use WSL 2 instead of Hyper-V"** checked.
4. **Reboot** when it asks. It genuinely needs this.
5. Launch Docker Desktop from the Start menu and wait for the whale icon in the
   system tray to stop animating.

```powershell
docker --version
docker compose version
```

**If it complains that WSL 2 is out of date**, run as administrator:

```powershell
wsl --update
wsl --shutdown
```

then start Docker Desktop again.

**If virtualization is disabled**, Docker will say so. That is a BIOS/UEFI
setting (usually "Intel VT-x", "AMD-V", or "SVM Mode"). Reboot into your BIOS,
enable it, save, and boot back into Windows.

---

## Step 4 — Verify the toolchain

```powershell
go version
node --version
npm --version
docker compose version
```

All four should print a version. If any fails, fix that one before continuing —
nothing downstream will work around it.

---

## Step 5 — Get the code running

```powershell
cd $HOME\source\repos           # or wherever you keep projects; mkdir it if needed
git clone <your-repo-url> evv-claims-bridge
cd evv-claims-bridge

docker compose up --build -d
```

The first build pulls base images and compiles the Go binary; expect 2–4
minutes. Then:

```powershell
docker compose ps
```

You want four services — `postgres`, `redis`, `fixtures`, `api` — with
`postgres` and `redis` showing `(healthy)`.

Check the API is alive:

```powershell
curl.exe http://localhost:8080/readyz
# {"cache":"ok","database":"ok","status":"ready","version":"dev"}
```

> Use `curl.exe`, not `curl`. Bare `curl` in PowerShell is an alias for
> `Invoke-WebRequest`, which takes different arguments and will confuse you.

---

## Step 6 — Load data

```powershell
curl.exe -X POST http://localhost:8080/api/v1/ingest -H "Idempotency-Key: first-run" -d "{}"
```

You should get back a JSON summary with `resourcesUpserted` in the hundreds.
Then:

```powershell
curl.exe http://localhost:8080/api/v1/stats
```

Run the ingest again with the **same** key and you will get
`Idempotent-Replay: true` instead of a second run — that is the idempotency
layer doing its job.

---

## Step 7 — Start the front end

```powershell
cd web
npm install          # 1–2 minutes the first time
npm start
```

Open <http://localhost:4200>.

`npm start` proxies `/api` to `http://localhost:8080`, so both halves work
together with no CORS configuration on your side.

---

## Step 8 — Run the tests

**Go, unit only** (no database needed):

```powershell
cd api
go test ./...
```

**Go, including integration** — the database and Redis are already running from
compose:

```powershell
cd api
$env:TEST_DATABASE_URL = "postgres://evv:evv@localhost:5432/evv?sslmode=disable"
$env:TEST_REDIS_ADDR   = "localhost:6379"
go test ./... -count=1
```

> The integration tests **truncate every table** on the database they point at.
> Use a scratch database, never one whose contents you care about. Creating a
> separate one is one command:
> `docker compose exec postgres createdb -U evv evv_test`, then point
> `TEST_DATABASE_URL` at `.../evv_test`.

**Angular:**

```powershell
cd web
npm test          # opens Chrome, watches for changes
npm run test:ci   # headless, runs once, exits
```

---

## Common problems

**`docker compose up` fails with "port is already allocated"**
Something else owns 5432, 6379, 8080 or 8081. Find it:

```powershell
netstat -ano | findstr :5432
```

The last column is the process id; look it up in Task Manager's Details tab. A
local PostgreSQL install is the usual culprit. Either stop it, or change the
left-hand side of the port mapping in `docker-compose.yml`
(`"5433:5432"`) and update `TEST_DATABASE_URL` to match.

**`go test` hangs or fails with "connection refused"**
The database is not up. `docker compose ps` and confirm `postgres` says
`(healthy)`.

**`npm install` fails with EPERM or a locked file**
Antivirus is holding a file in `node_modules`. Close your editor, delete
`node_modules`, and retry. If it persists, add the project directory to your
antivirus exclusions.

**`ng` is not recognized**
You do not need a global Angular CLI. Use the npm scripts (`npm start`,
`npm run build`, `npm test`) — they use the local copy in `node_modules`.

**Everything worked yesterday and now nothing responds**
Docker Desktop is probably not running. Launch it and wait for the tray icon to
settle.

**Line endings look wrong in Git**
```powershell
git config --global core.autocrlf input
```

---

## Appendix — running without Docker

If Docker Desktop will not install (locked-down machine, no virtualization), you
can install PostgreSQL and Redis directly.

**PostgreSQL:** download the installer from
<https://www.postgresql.org/download/windows/>, run it, remember the password
you set for the `postgres` user, and let it install pgAdmin too. Then create the
database:

```powershell
& "C:\Program Files\PostgreSQL\16\bin\createdb.exe" -U postgres evv
```

**Redis:** there is no supported native Windows build. Two options:

- Install it inside WSL: `wsl --install`, then in the Ubuntu shell
  `sudo apt update && sudo apt install redis-server && sudo service redis-server start`.
  It will be reachable at `localhost:6379` from Windows.
- Or skip Redis entirely. Set `EVV_REDIS_ADDR=""` and the service runs with no
  cache and no idempotency replay — slower and less safe against double-clicks,
  but completely functional. That degradation is deliberate
  ([ADR 4](docs/adr/0004-redis-is-an-accelerator-not-a-dependency.md)).

Then, in three PowerShell windows:

```powershell
# 1 — synthetic FHIR server
cd api; go run ./cmd/fixtureserver -addr :8081 -patients 40

# 2 — API
cd api
$env:EVV_DATABASE_URL = "postgres://postgres:YOURPASSWORD@localhost:5432/evv?sslmode=disable"
$env:EVV_REDIS_ADDR   = "localhost:6379"     # or "" for no Redis
$env:EVV_FHIR_BASE_URL = "http://localhost:8081/baseR4"
go run ./cmd/server

# 3 — front end
cd web; npm install; npm start
```
