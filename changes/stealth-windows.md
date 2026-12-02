### Stealth

- Stealth sessions present as Google Chrome on Windows: the User-Agent header, `navigator.userAgent`, `navigator.platform`, and the platform in `navigator.userAgentData` and `Sec-CH-UA-Platform`, in pages, frames and workers, across navigations. Some sites refuse Chrome on Linux from a server's address and let the same browser in as Windows. Sessions without stealth keep Chromium's Linux identity.
- The stealth bench takes `BENCH_EXIT` to load its sites through a home exit.
