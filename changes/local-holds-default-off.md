### Local mode

- Safe-action holds in local mode are off until you turn them on in `~/.openbase/local/safe-actions.json` (`{"mode": "hold"}`), as on a server, where a project turns them on. Before, a machine without the file held every form post, including posts to your own dev server on `localhost`, and rejected them after two minutes when no one was at the screen. Once the file holds, a session still cannot loosen it or approve its own requests.
