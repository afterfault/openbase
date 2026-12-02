### MCP

- navigate remembers the pages a project's agents reach on each site (host and path, no query string). When an agent lands on a missing page, an error page or a bot check, the result lists up to five pages on that site that worked, closest to the requested URL first. Nothing is kept for strict-privacy or stealth sessions; pages expire with `OPENBASE_RETENTION_DAYS` and are deleted with the project.
