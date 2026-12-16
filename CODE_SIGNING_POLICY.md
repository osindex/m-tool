# Code Signing Policy

Free code signing for official Windows release binaries of **MCore** (`osindex/m-tool`) is provided by [SignPath.io](https://signpath.io), with certificates issued by the [SignPath Foundation](https://signpath.org).

## Scope of Signed Artifacts

Only official Windows binaries produced by the public GitHub Actions workflow [`.github/workflows/release.yml`](./.github/workflows/release.yml) from clean commits/tags in `https://github.com/osindex/m-tool` are signed:

- `MCore.exe` — main desktop workbench binary (pure Go / MyGo).
- `plugins/mihomo/mcore-plugin-mihomo.exe` — bundled open-source standard-protocol proxy plugin (`cmd/mcore-plugin-mihomo`).

All signed binaries are verified with `Get-AuthenticodeSignature` before being packaged into `MCore-v<version>-windows-amd64-portable.zip`, and their final archive checksums are published in `SHA256SUMS.txt` on GitHub Releases.

Unsigned local builds, fork builds, and third-party user-supplied plugins placed in `plugins/` are **not** signed by this policy.

## Build Provenance & Security Controls

- **Public Open-Source Only**: Every line of code built into signed binaries is publicly auditable under the [MIT License](./LICENSE) in `osindex/m-tool`. No closed-source or proprietary binaries are bundled.
- **Automated CI Origin**: Signing requests are submitted exclusively from GitHub Actions (`windows-latest`) via `signpath/github-action-submit-signing-request@v3` using repository-scoped secrets and SignPath origin verification.
- **Pre-Sign Verification**: Every CI build runs `go tool mygo vet .` and `go test -count=1 ./...` before submitting artifacts for signing.

## Team Roles & Approval

- **Committers & Reviewers**: Core maintainers of `osindex/m-tool` (`@osindex`).
- **Release Approvers**: Designated project maintainers with Multi-Factor Authentication (MFA) enforced on both GitHub and SignPath (`@osindex`).
- **Release Policy**: Production tags (`v*`) use the `release-signing` policy; manual test builds (`workflow_dispatch`) use `test-signing`.

## Privacy

This project contains **no telemetry, analytics, or user tracking**. See [PRIVACY.md](./PRIVACY.md) for full details on local storage and user-initiated network connections.
