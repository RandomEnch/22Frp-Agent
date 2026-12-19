# Agent Windows/Linux amd64 CI build design

## Intent

Build downloadable Linux/amd64 and Windows/amd64 Agent executables automatically in GitHub Actions, and attach both files to versioned GitHub Releases.

## Goals

- Build both amd64 targets for pushes and pull requests using the existing Go version from `go.mod`.
- Upload built executables as Actions artifacts for push runs.
- Create a GitHub Release with both executables only when a `v*` tag is pushed.
- Preserve the existing verification, Go tests, and Linux package checks.

## Non-goals

- No app-code, dependency, release-note, signing, installer, or production deployment changes.
- No automatic release for ordinary branch pushes.

## Approaches considered

- **Extend `.github/workflows/agent.yml` (chosen):** reuse current checkout, Go setup, and verification workflow; add a two-target amd64 build and a tag-only release job. Avoids duplicated CI configuration.
- **Create a separate build workflow:** separates concerns but duplicates Go setup and creates another pipeline to maintain.
- **Release on every push:** rejected because ordinary commits are not versioned releases and would create a noisy, ambiguous release history.

## Design

- Build `linux/amd64` and `windows/amd64` with `CGO_ENABLED=0`; the Windows executable uses `.exe`.
- On ordinary push runs, upload both binaries as Actions artifacts named with the short commit SHA.
- For a push of a `v*` tag, create or update the same published GitHub Release, use GitHub-generated release notes, and attach version-tagged assets named `22frp-node_<tag>_linux_amd64` and `22frp-node_<tag>_windows_amd64.exe`.
- Re-running a `v*` tag workflow replaces same-named assets on that Release to support recovery after partial failure.
- Grant `contents: write` only to the release job; all other jobs retain read-only permissions. Pull requests build/verify only and must not create releases.

## Verification

- Validate workflow YAML and inspect event conditions and per-job permissions.
- Run `go test ./...` and cross-build the Agent for both target triples.
- Confirm build artifact names and tag-triggered Release asset paths match.
