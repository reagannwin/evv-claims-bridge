# Pushing this repo to GitHub

Everything below is pre-filled for **reagannwin**. Once Go/Node/Docker are
installed (see `SETUP-WINDOWS.md`) and git is available, this is copy-paste.

## 1. Create the empty repo

Go to <https://github.com/new> and set:

| Field | Value |
|---|---|
| Repository name | `evv-claims-bridge` |
| Description | `Denial worklist for HCBS claims — HL7 FHIR R4 ingest into Go/Postgres/Redis, Angular front end. Synthetic data only.` |
| Visibility | Public |
| Initialize with README | **Unchecked** |
| .gitignore | None |
| License | None |

Click **Create repository**. Leave the "Quick setup" page open — you don't
need any of the commands GitHub shows you there; use the ones below instead.

> Skip the README/.gitignore/license checkboxes specifically because this repo
> already has all three. Checking them creates a first commit on GitHub's side
> that doesn't share history with your local commit, which turns a one-line
> `git push` into a merge.

## 2. Push

Open PowerShell in the folder you unzipped this project into:

```powershell
cd evv-claims-bridge
git remote add origin https://github.com/reagannwin/evv-claims-bridge.git
git push -u origin main
```

That pushes the one existing commit
(`evv-claims-bridge: FHIR R4 ingest, denial worklist, Angular UI`) with full
history intact. Refresh the GitHub page and everything should be there — Go
backend, Angular front end, CI workflow, ADRs, both setup guides.

## 3. Verify

```powershell
git remote -v
git log --oneline -1
```

Confirm `origin` points at `https://github.com/reagannwin/evv-claims-bridge.git`
and the log shows the same commit hash as before the push
(`e777093` at the time this file was written — a plain push never rewrites
history, so this should still match).

## If `git push` is rejected

You'll only see this if you checked README/.gitignore/license above by
accident. Fix it without losing anything:

```powershell
git pull origin main --allow-unrelated-histories
# resolve any conflict markers if prompted, then:
git push -u origin main
```

Or simpler — delete the repo on GitHub and recreate it per step 1, this time
leaving all three boxes unchecked.
