### Kubernetes

- The control plane stays reachable while many sessions start at once. Its
  readiness check waited behind session work for the Kubernetes API, and three
  late answers made Kubernetes stop sending it traffic.
- Sessions that start together no longer wait on each other for the Kubernetes
  API: the client is allowed 50 requests a second, up from 5.
- A session that takes a browser from the warm pool restores a deleted session
  NetworkPolicy first, as a session with a new browser already did.
