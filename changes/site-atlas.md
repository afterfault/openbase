### MCP

- Site atlas: each run on a site teaches OpenBase its affordances (search box, login form, pagination, filters, with durable locators), the endpoints its pages call (method, path template, auth kind, response shape hash), the rate limits and blocks it showed and the pace to keep, and compiled skills registered for it. navigate to a known origin adds a note of at most five lines saying what the site offers; the new `site_atlas` tool lists everything with provenance, confidence and expiry. Structure only: no page text, values, header values, cookies or anything that looks like a secret or personal data. Per project; admins can put projects in a share group. Nothing is learned in strict-privacy or stealth sessions. See [site-atlas.md](docs/site-atlas.md).

### API

- `GET`/`DELETE /v1/x/site-atlas`, `GET /v1/x/site-atlas/origins`, `GET /v1/x/site-atlas/sharing`, `PUT /v1/x/site-atlas/skills`, `POST /v1/x/site-atlas/skills/verify`, `DELETE /v1/x/site-atlas/skills`, and `GET`/`PUT /v1/x/admin/projects/{id}/site-atlas` for share groups.
