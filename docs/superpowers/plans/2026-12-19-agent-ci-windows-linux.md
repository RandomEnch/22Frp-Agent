# Agent Windows/Linux amd64 CI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build both amd64 executables in GitHub Actions and publish them on version-tag pushes, starting with `v0.1.0`.

**Architecture:** Retain the existing verification job. Build a two-entry Go matrix, upload push artifacts, and gate a tag-only release job on both the builds and verification.

**Tech Stack:** GitHub Actions, Go, Bash, GitHub CLI.

**Spec:** `docs/superpowers/specs/2026-12-19-agent-ci-windows-linux-design.md`

## Global Constraints

- Build `linux/amd64` and `windows/amd64` with `CGO_ENABLED=0` and the Go version from `go.mod`.
- Branch push names include the short commit SHA; tag assets use `22frp-node_<tag>_linux_amd64` and `22frp-node_<tag>_windows_amd64.exe`.
- Only a `v*` tag push may publish an immediate stable Release with generated notes; reruns update that Release and replace same-name assets.
- Only the release job gets `contents: write`. Do not modify application code or unrelated local files; never force-push or move an existing version tag.

## Review Focus

- PR and branch push must not publish; `v0.1.0` must publish only after verification and both builds pass.
- Both files must be present and nonempty before updating GitHub Releases; a rerun must not create a duplicate Release.
- Invalid path-like names must not be interpreted as shell code or alter asset paths.
- Release binary version output must match the tag and not the source default.
- Existing remote refs and version collisions must be checked before publishing.

### Task 1: Build and publish workflow

**Files:** Modify `.github/workflows/agent.yml` only for CI behavior.

- [x] Check that the existing workflow does not satisfy the build matrix, artifact, and release invariants.
- [x] Add the Go matrix for Linux and Windows amd64, inject version and commit with existing `internal/version` linker variables, and upload both push artifacts with explicit missing-file failure.
- [x] Add the release job with dependencies on `verify` and `build`, a `v*` push condition, and explicit checks for both expected assets. For existing Releases use `gh release upload --clobber`; otherwise use `gh release create --verify-tag --generate-notes`.
- [x] Validate with `go test -count=1 ./...`, `go vet ./...`, and both `go build` target triples. Check filename, executable format, version output, and initial/rerun GitHub CLI calls with a local stub. YAML parsed and workflow contract passed; `actionlint` could not be downloaded because network access to proxy.golang.org and the GitHub release asset timed out.
- [ ] Commit the workflow and these task-specific design/plan documents only; verify the staged diff and leave unrelated untracked files alone.

**Review-driven safeguards:** GitHub expression string comparisons are case-insensitive, so the release job must independently require a lowercase `v` tag before artifact download. Preserve the existing standalone Linux build check in `verify`. Treat only a confirmed missing Release as a create case; propagate authentication/API failures without masking them.

### Task 2: Release v0.1.0

- [ ] Check that local `main` can fast-forward the remote and that local/remote tag and GitHub Release are absent.
- [ ] Push only `main`, then push the new `v0.1.0` tag at the same reviewed commit.
- [ ] Verify GitHub Actions results and check the public Release by tag, including asset names, nonzero sizes and a non-draft, non-prerelease state. If verification is still pending, report what is pending instead of claiming release completion.
