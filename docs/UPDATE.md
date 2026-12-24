# Update Flow

`zero update --check` checks the latest GitHub release and compares it with the
local CLI version. `zero update --apply` (or its shorthand, `zero upgrade`)
downloads, verifies, and installs it.

```bash
zero update --check
zero update --check --json
zero update --check --repo Twigpine/zero
zero update --check --target windows-x64

zero upgrade
zero update --apply
```

`--check` and `--apply` are mutually exclusive. `zero update` requires one of
them explicitly; `zero upgrade` is `zero update` with `--apply` implied.

`--check` is check-only:

- It does not replace the running binary.
- It exits with code `0` when the check succeeds, even when an update is
  available.
- It exits with code `1` when the release check cannot be completed.
- `--json` prints the same result in a machine-readable format for scripts and
  CI.

`--apply` installs the update in place:

- npm installs run `npm install -g @twigpine/zero@<version>` with the exact
  version returned by the check. If that version is unavailable, the upgrade
  fails without falling back to `latest`. An install of the old `@gitlawb/zero`
  package refuses before the release check and prints the steps to switch to
  `@twigpine/zero` (see
  [INSTALL.md](INSTALL.md#moving-from-gitlawbzero)); `--check` prints them
  too.
- Standalone installs authenticate the versioned checksum using the Ed25519
  public key embedded in the running binary. Zero checks the archive name and
  SHA-256 digest before extraction and replacement of the executable or helpers.
  The archive, checksum and detached `.sha256.sig` require HTTPS on every hop.
  A mirror must serve assets signed by the same key. Missing keys or signatures
  stop the update. A source build without a key needs a rebuild to upgrade.
- Before replacing any binary or helper, Zero runs the signed candidate with
  `--version` in its private extraction directory. It must exit successfully
  within ten seconds and print `zero <checked-version>`. If the temporary
  directory disallows execution, the update stops. On Linux or macOS, set
  `TMPDIR` to a trusted, executable directory and retry.
- Linux and macOS keep the previous main binary for [manual rollback](#standalone-rollback).
- On Windows, the running executable is renamed aside and cleaned up on the
  next `zero update --apply` or `zero upgrade`, since it can't be overwritten
  while running.
- `--target` cannot be combined with `--apply`; it only applies to `--check`,
  since applying always installs onto the current machine.
- On npm installs, `--repo` and `--endpoint` select the release used to
  determine the version. npm still fetches `@twigpine/zero` from its configured
  registry.
- `--json` serializes Zero's final result. For npm-managed installs, npm may
  also write progress output to stdout, so neither
  `zero update --apply --json` nor `zero upgrade --json` is guaranteed to
  produce a single parseable JSON document. Use `--check --json` for
  machine-readable automation.

Useful flags:

| Flag | Purpose |
|---|---|
| `--repo <owner/repo>` | Use another GitHub repository for `--check` and `--apply`/`upgrade`. |
| `--endpoint <url\|owner/repo>` | Use a specific release API URL or repository slug for `--check` and `--apply`/`upgrade`. |
| `--timeout <duration>` | Override the default release check timeout. |
| `--target <platform-arch>` | Validate release metadata for another supported target (`--check` only). |

Supported targets are `linux-x64`, `linux-arm64`, `macos-x64`, `macos-arm64`,
`windows-x64`, and `windows-arm64`. Without `--target`, Zero checks the current
platform.

Endpoint resolution order:

1. `--endpoint`
2. `ZERO_UPDATE_RELEASE_URL`
3. `--repo`
4. `https://api.github.com/repos/Twigpine/zero/releases/latest`

Installer scripts download the matching release asset for the local platform and
verify its `.sha256` file. If Zero is already installed, run `zero upgrade`
instead of reinstalling.

## Standalone rollback

On Linux and macOS, Zero makes a hard link to the running binary in its install
directory before refreshing helpers and replacing the executable. If the
filesystem cannot create the link, the update stops. Each upgrade uses a fresh
name such as `zero.zero-update-<id>.old`. Zero leaves older copies in place.
The success message shows the previous binary's path, also available as
`rollbackPath` in the JSON result.

To roll back, verify the saved binary against a trusted copy of the previous
release, then move it over the installed binary in the same directory. This
restores only the main executable. Remove unneeded copies after confirming the
new release works. A failure after the link is created may also leave a copy.

## Release signing

`--check` reads metadata only. The JSON `verified` field means that the expected
archive and checksum names are present. Signature and content verification
happen during standalone `--apply`. Older binaries do not enforce this policy.
Use a trusted installation channel for the first build with a pinned key.

Before the first signed release, create a dedicated Ed25519 key pair on a
trusted machine. With OpenSSL 3, use `openssl genpkey -algorithm Ed25519 -out release.pem`
outside the checkout in a private directory. Restrict access to the key file.
Set the repository variable `ZERO_RELEASE_PUBLIC_KEY` to the single line from
`openssl pkey -in release.pem -pubout -outform DER | openssl base64 -A`.
Use the same value when building a standalone updater from source with
`go run ./cmd/zero-release build`.

Create the `release-signing` environment, restrict deployments to release tags,
require reviewer approval and store the PEM as its `ZERO_RELEASE_SIGNING_KEY`
secret. Review the tag, workflow and build artifacts before approval. The
signing job recomputes each checksum and signs its exact bytes, including the
archive name. A replacement key requires a trusted transition for installed
clients that still pin the previous key.

## Authentication

Unauthenticated GitHub API requests are subject to strict
[rate limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api).
If you see `403 Forbidden` during update checks, set a GitHub personal access token:

| Environment variable | Role |
|---|---|
| `ZERO_GITHUB_TOKEN` | Used for update checks (takes precedence) |
| `GITHUB_TOKEN` | Fallback when `ZERO_GITHUB_TOKEN` is empty after trimming |

Surrounding whitespace is removed from both token values before use.

Note: `GITHUB_TOKEN` is also used by the GitHub Models provider
(the `github` descriptor in `internal/providercatalog/catalog.go`); both
recipients are GitHub so no trust boundary is crossed, but a token set for
the provider will also be sent on update checks.

Tokens are only sent to HTTPS URLs with the hostname `api.github.com`, including
URLs selected through `--endpoint` or `ZERO_UPDATE_RELEASE_URL`. Other hosts
and plain HTTP URLs never receive credentials. Redirects that downgrade to
`http` after a token-eligible GitHub API request are refused, so the bearer
token is never sent in cleartext (Go's standard library would otherwise copy
`Authorization` on same-host redirects based on host alone).

## Windows recovery state (standalone installs)

This section describes Windows only. On Linux and macOS a standalone update
renames the staged file directly over the executable path through the
installation directory's file descriptor, so the replacement is atomic and no
aside copy, marker, or recovery record is ever created — a failed update leaves
the previous binary in place and nothing to resolve.

On Windows, a running executable cannot be replaced in place, so the previous
binary is moved aside to `<binary>.zero-update-<random>.old` first. The updater
records that exact file — bound to its filesystem identity, in per-user state
outside the installation directory — and deletes only that recorded copy after
the next update is verified in place. Backups it did not create are never
removed, so a file such as `zero.exe.before-manual-patch.old` is left alone. A
recorded copy that something else holds open (an on-access scanner, an editor)
stays recorded and is removed by a later update instead.

An update **refuses to run** while unresolved recovery state exists beside the
binary:

| State on disk | Meaning |
|---|---|
| `<binary>.old` (or `<binary>.<suffix>.old`) plus a `.keep` marker, or a per-user update-recovery record naming that copy | A previous update could not restore the original binary. The `.old` file may be the last binary the updater verified; the installed one may be unverified. The `.keep` marker is in the installation directory and can be deleted; the identity-bound record is not, so deleting the marker alone does not end the refusal. |
| `<binary>.…old.<suffix>.recovery` | A previous update could not even write the marker, so it moved the last verified binary to that name. |
| The binary is missing and one or more `*.old` files exist | The previous attempt was interrupted between moves. |

The refusal names the paths involved and the two moves that end the state:
either move the recovery binary back over the executable path, or — if the
installed binary is the one you want — delete the recovery copy itself (not
only the `.keep` marker) after verifying the installed binary, then update
again. Deleting the marker alone is not enough: a failed restore also records
that copy in per-user state outside the installation directory, and the next
update consults that record even if the marker is gone.

That trusted record lives under `%AppData%\zero\update-recovery` (per-user).
The recovery copy and its `.keep` marker sit in the installation directory
(per-machine). A second Windows account on the same machine does not see the
first account's unresolved record; the sibling marker is the machine-visible
signal for every account. There is no separate machine-wide store: writing one
would need a shared writable location and ACL rules the updater does not own.

This is deliberately fail-closed and differs from older releases, which deleted
`<binary>.old` and proceeded. The trade-off is that anyone who can write in the
installation directory can plant `<binary>.old` and `<binary>.old.keep` there
and make every subsequent update refuse until an operator clears them. That is
the safe direction: the alternative is an update that overwrites the only
verified copy of the previous binary. If updates start refusing, inspect those
files before removing them — an installation directory that a lower-privileged
account can write to is itself worth fixing.
