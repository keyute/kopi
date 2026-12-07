# Development

## Build

- Needs Go (version in `go.mod`) and [Task](https://taskfile.dev/) to build; the built binary needs nothing else at runtime.
- Builds for macOS, Linux and Windows; releases and CI cover macOS and Linux.

```sh
task build    # writes bin/kopi
```

## Test

```sh
task test   # with -race
task lint   # needs golangci-lint
task fmt
```

Tests use PiG's faux provider and a local HTTP mock server, never a live provider.

Before a release, check by hand what they cannot reach:

- [ ] `kopi login <provider>` signs in through the browser, and the consent screen names Kopi for `openai`
- [ ] A turn runs in the fullscreen interface and with `kopi -p`
- [ ] `/copy` pastes into another program
- [ ] A background command's end wakes the model

## Releasing

Pushing a tag `vX.Y.Z` runs `.github/workflows/release.yml`: it builds four archives (macOS and Linux, arm64 and amd64), tests the formula, creates the GitHub release and pushes the formula to `keyute/homebrew-tap`. Push one tag at a time.

- Edit the formula in `.github/homebrew/kopi.rb`; every release overwrites the tap's copy.
- A run uses its tag's workflow and formula, so re-running an old tag leaves a newer formula in the tap untouched.
- `gh attestation verify <file> -R keyute/kopi` checks a downloaded archive.

The formula is pushed with a write deploy key of `keyute/homebrew-tap`, held in the secret `HOMEBREW_TAP_DEPLOY_KEY` of this repository's `homebrew-release` environment. If the tap's ruleset requires the `ci` check, deploy keys must be able to bypass it.
