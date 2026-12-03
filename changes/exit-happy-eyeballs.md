### Home exit

- A home exit on a network with no IPv6 route no longer fails sites that list IPv6 addresses first (example.com, many large sites) with ERR_TUNNEL_CONNECTION_FAILED: it tries IPv6 and IPv4 addresses side by side, 250 ms apart, and uses the first that connects.
