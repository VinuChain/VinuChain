# AGENTS.md

Guidance for AI agents working in this repository. `CLAUDE.md` imports this file, so edit only
this one.

## Branches

- `elemont` is the default and development branch. Branch from `origin/elemont`, and open every
  PR against `elemont`.
- `main` is an old ancestor of `elemont`, hundreds of commits behind. Never open a PR against
  `main`, and never open a PR from `elemont` into `main`. Moving `main` is the owner's decision.
- Agents never push straight to `elemont` or `main`. Every change goes through a PR.

## Checks

- Use the Go version pinned in `go.mod`. The build needs a C compiler (see README). If this machine
  has none, use the PR's CI run as the evidence and say so in the PR.
- Before a PR: `go build ./...`, `go vet ./...` and `go test` on the packages you touched.
- CI (`.github/workflows/ci.yml`) also runs the race detector, golangci-lint, govulncheck, a
  coverage floor and a short fuzz run. Merge only when every job on the PR head is green.
- A red job is never "unrelated". If it fails the same way on `elemont`, show that, track it in an
  issue, and fix it first.

## Public repo

This repository is public. Keep credentials, production hosts, instance IDs, local paths and
private-repo details out of code, commits, PRs and comments.
