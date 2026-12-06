### CLI npm wrapper

- `npx @afterfault/openbase` installs on Windows from Git Bash and MSYS2 shells too. It calls Windows' own `tar.exe` by full path, since GNU tar there cannot read the .zip, and its PowerShell fallback now receives the archive path.
