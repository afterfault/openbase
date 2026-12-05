### Install ergonomics and onboarding

- Added the zero-dependency `@afterfault/openbase` npm/`npx` wrapper (`packages/cli`): downloads the platform's official `openbase` release archive over HTTPS (refusing TLS downgrade redirects), verifies SHA-256 against `SHA256SUMS`, and caches the verified binary in a persistent user cache path so `npx @afterfault/openbase connect <client> --local` works permanently.
- Surfaced Homebrew (`brew install afterfault/tap/openbase`), `npx`/`npm`, shell, and PowerShell install options up front and updated `install.sh` and Homebrew caveats to highlight zero-Docker `--local` mode before Docker `openbase up`.
- Reordered `README.md` and `docs/quickstart.md` so developers start in 15 seconds with zero Docker (`--local`) and scale up cleanly to Docker / Kubernetes infrastructure (`openbase up`), with a 3-way comparison of OpenBase vs local browser drivers vs hosted browser APIs.
- Scoped the embed SDK package as `@afterfault/openbase-embed` (`packages/embed`, Apache-2.0) to match the `afterfault` npm organization alongside `@afterfault/openbase`.
