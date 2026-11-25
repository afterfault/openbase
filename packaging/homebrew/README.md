# Homebrew

`openbase.rb` is a template. Each release (`.github/workflows/release.yml`, job
"CLI binaries") renders it with the release's version and SHA-256 checksums and
attaches the result to the GitHub release as `openbase.rb`.

Nothing is published to a tap automatically. To offer `brew install`, the
owner does this once:

1. Create a public repository `afterfault/homebrew-tap`.
2. Download `openbase.rb` from the release and commit it as `Formula/openbase.rb`.

Users then run `brew install afterfault/tap/openbase`. Repeat step 2 for each
release (or automate it later with a token that can push to the tap).

The release binaries live in a private repository until the repository is
public; until then neither Homebrew nor `scripts/install.sh` can download them
without credentials.
